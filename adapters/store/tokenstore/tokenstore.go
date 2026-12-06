// Package tokenstore stores personal access tokens (apitoken.Store): in memory, in a JSON file, and in Postgres
// (migration 1610). Only the hash of a token's secret is ever stored.
package tokenstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/7ar-chat/harness/core/apitoken"
)

// Mem is a Store in memory. With a save function (File sets one) every change is written before it is applied.
type Mem struct {
	mu   sync.Mutex
	m    map[string]apitoken.Token // by id
	save func(map[string]apitoken.Token) error
}

var _ apitoken.Store = (*Mem)(nil)

// NewMem returns an empty store.
func NewMem() *Mem { return &Mem{m: map[string]apitoken.Token{}} }

// Create implements apitoken.Store.
func (s *Mem) Create(_ context.Context, t apitoken.Token) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.create(t)
}

// CreateCapped implements apitoken.Store.
func (s *Mem) CreateCapped(_ context.Context, t apitoken.Token, max int, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	active := 0
	for _, o := range s.m {
		if o.Login == t.Login && o.Active(now) {
			active++
		}
	}
	if active >= max {
		return apitoken.ErrLimit
	}
	return s.create(t)
}

func (s *Mem) create(t apitoken.Token) error {
	if t.ID == "" || t.Hash == "" || t.Login == "" {
		return errors.New("tokenstore: a token needs an id, a hash and a login")
	}
	for _, o := range s.m {
		if o.ID == t.ID || o.Hash == t.Hash {
			return errors.New("tokenstore: duplicate token")
		}
	}
	return s.apply(func(m map[string]apitoken.Token) { m[t.ID] = t })
}

// List implements apitoken.Store.
func (s *Mem) List(_ context.Context, login string) ([]apitoken.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []apitoken.Token{}
	for _, t := range s.m {
		if t.Login == login {
			out = append(out, t)
		}
	}
	sortNewest(out)
	return out, nil
}

// ByHash implements apitoken.Store.
func (s *Mem) ByHash(_ context.Context, hash string) (apitoken.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.m {
		if t.Hash == hash {
			return t, nil
		}
	}
	return apitoken.Token{}, apitoken.ErrNotFound
}

// Revoke implements apitoken.Store.
func (s *Mem) Revoke(_ context.Context, login, id string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.m[id]
	if !ok || t.Login != login {
		return apitoken.ErrNotFound
	}
	if t.RevokedAt != nil {
		return nil
	}
	at = at.UTC()
	t.RevokedAt = &at
	return s.apply(func(m map[string]apitoken.Token) { m[id] = t })
}

// Touch implements apitoken.Store.
func (s *Mem) Touch(_ context.Context, id string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.m[id]
	if !ok {
		return apitoken.ErrNotFound
	}
	at = at.UTC()
	t.LastUsedAt = &at
	return s.apply(func(m map[string]apitoken.Token) { m[id] = t })
}

// apply runs f on a copy, persists the copy, and only then swaps it in.
func (s *Mem) apply(f func(map[string]apitoken.Token)) error {
	next := make(map[string]apitoken.Token, len(s.m)+1)
	for k, v := range s.m {
		next[k] = v
	}
	f(next)
	if s.save != nil {
		if err := s.save(next); err != nil {
			return err
		}
	}
	s.m = next
	return nil
}

func sortNewest(ts []apitoken.Token) {
	sort.Slice(ts, func(a, b int) bool {
		if !ts[a].CreatedAt.Equal(ts[b].CreatedAt) {
			return ts[a].CreatedAt.After(ts[b].CreatedAt)
		}
		return ts[a].ID < ts[b].ID
	})
}

// File is a Mem persisted to a JSON file (0600, replaced atomically). One process per file.
type File struct {
	*Mem
	path string
}

var _ apitoken.Store = (*File)(nil)

type fileData struct {
	Version int              `json:"version"`
	Tokens  []apitoken.Token `json:"tokens"`
}

// Open loads path (a missing file is an empty store).
func Open(path string) (*File, error) {
	f := &File{Mem: NewMem(), path: path}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("tokenstore: create directory of %s: %w", path, err)
	}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("tokenstore: read %s: %w", path, err)
	default:
		var d fileData
		if err := json.Unmarshal(b, &d); err != nil || d.Version != 1 {
			return nil, fmt.Errorf("tokenstore: %s is not a version 1 token store", path)
		}
		for _, t := range d.Tokens {
			f.m[t.ID] = t
		}
	}
	f.Mem.save = f.write
	return f, nil
}

func (f *File) write(m map[string]apitoken.Token) error {
	d := fileData{Version: 1, Tokens: make([]apitoken.Token, 0, len(m))}
	for _, t := range m {
		d.Tokens = append(d.Tokens, t)
	}
	sortNewest(d.Tokens)
	b, err := json.Marshal(&d)
	if err != nil {
		return err
	}
	tmp := f.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("tokenstore: write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, f.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("tokenstore: replace %s: %w", f.path, err)
	}
	return nil
}

// PG is a Store on Postgres (table of migration 1610, applied by pgstore).
type PG struct{ pool *pgxpool.Pool }

var _ apitoken.Store = (*PG)(nil)

// NewPG returns a store on pool, whose search_path names the schema the migrations ran in.
func NewPG(pool *pgxpool.Pool) *PG { return &PG{pool: pool} }

const cols = `id, login, name, hash, hint, created_at, last_used_at, expires_at, revoked_at`

func scan(row pgx.Row) (apitoken.Token, error) {
	var t apitoken.Token
	err := row.Scan(&t.ID, &t.Login, &t.Name, &t.Hash, &t.Hint, &t.CreatedAt, &t.LastUsedAt, &t.ExpiresAt, &t.RevokedAt)
	return t, err
}

// Create implements apitoken.Store.
func (p *PG) Create(ctx context.Context, t apitoken.Token) error {
	_, err := p.pool.Exec(ctx, `INSERT INTO work_api_tokens (`+cols+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		t.ID, t.Login, t.Name, t.Hash, t.Hint, t.CreatedAt, t.LastUsedAt, t.ExpiresAt, t.RevokedAt)
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return errors.New("tokenstore: duplicate token")
	}
	return err
}

// CreateCapped implements apitoken.Store: the person's tokens are counted and the new one inserted in one transaction
// that holds an advisory lock on the login, so concurrent creations (on any replica) cannot pass the cap together.
func (p *PG) CreateCapped(ctx context.Context, t apitoken.Token, max int, now time.Time) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('api-tokens:' || $1, 0))`, t.Login); err != nil {
		return err
	}
	var active int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM work_api_tokens WHERE login = $1 AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > $2)`, t.Login, now).Scan(&active); err != nil {
		return err
	}
	if active >= max {
		return apitoken.ErrLimit
	}
	_, err = tx.Exec(ctx, `INSERT INTO work_api_tokens (`+cols+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		t.ID, t.Login, t.Name, t.Hash, t.Hint, t.CreatedAt, t.LastUsedAt, t.ExpiresAt, t.RevokedAt)
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return errors.New("tokenstore: duplicate token")
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// List implements apitoken.Store.
func (p *PG) List(ctx context.Context, login string) ([]apitoken.Token, error) {
	rows, err := p.pool.Query(ctx, `SELECT `+cols+` FROM work_api_tokens WHERE login = $1 ORDER BY created_at DESC, id`, login)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []apitoken.Token{}
	for rows.Next() {
		t, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ByHash implements apitoken.Store.
func (p *PG) ByHash(ctx context.Context, hash string) (apitoken.Token, error) {
	t, err := scan(p.pool.QueryRow(ctx, `SELECT `+cols+` FROM work_api_tokens WHERE hash = $1`, hash))
	if errors.Is(err, pgx.ErrNoRows) {
		return apitoken.Token{}, apitoken.ErrNotFound
	}
	return t, err
}

// Revoke implements apitoken.Store.
func (p *PG) Revoke(ctx context.Context, login, id string, at time.Time) error {
	tag, err := p.pool.Exec(ctx, `UPDATE work_api_tokens SET revoked_at = COALESCE(revoked_at, $3) WHERE id = $1 AND login = $2`, id, login, at)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return apitoken.ErrNotFound
	}
	return nil
}

// Touch implements apitoken.Store.
func (p *PG) Touch(ctx context.Context, id string, at time.Time) error {
	_, err := p.pool.Exec(ctx, `UPDATE work_api_tokens SET last_used_at = $2 WHERE id = $1`, id, at)
	return err
}
