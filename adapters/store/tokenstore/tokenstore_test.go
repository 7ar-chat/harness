package tokenstore_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/7ar-chat/harness/adapters/store/pgstore/migrate"
	"github.com/7ar-chat/harness/adapters/store/teamstore"
	"github.com/7ar-chat/harness/adapters/store/tokenstore"
	"github.com/7ar-chat/harness/core/apitoken"
	"github.com/7ar-chat/harness/core/store"
)

// exercise runs the store contract and returns the secret of the token it left active.
func exercise(t *testing.T, s apitoken.Store) string {
	t.Helper()
	ctx := context.Background()
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	mk := func(login, name string, at time.Time) (string, apitoken.Token) {
		secret, tok, err := apitoken.New()
		if err != nil {
			t.Fatal(err)
		}
		tok.Login, tok.Name, tok.CreatedAt = login, name, at
		if err := s.Create(ctx, tok); err != nil {
			t.Fatal(err)
		}
		return secret, tok
	}
	secretA, a := mk("alice", "laptop", t0)
	_, b := mk("alice", "ci", t0.Add(time.Hour))
	mk("bob", "bob's", t0)

	if err := s.Create(ctx, apitoken.Token{ID: "other", Login: "alice", Name: "dup", Hash: a.Hash, CreatedAt: t0}); err == nil {
		t.Fatal("a duplicate hash was accepted")
	}
	list, err := s.List(ctx, "alice")
	if err != nil || len(list) != 2 || list[0].ID != b.ID || list[1].ID != a.ID {
		t.Fatalf("list = %+v, %v", list, err)
	}
	got, err := s.ByHash(ctx, apitoken.Hash(secretA))
	if err != nil || got.ID != a.ID || got.Login != "alice" || got.Name != "laptop" || got.Hint != a.Hint {
		t.Fatalf("by hash = %+v, %v", got, err)
	}
	if _, err := s.ByHash(ctx, apitoken.Hash("7ar_pat_nope")); !errors.Is(err, apitoken.ErrNotFound) {
		t.Fatalf("unknown hash: %v", err)
	}
	if err := s.Touch(ctx, a.ID, t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ByHash(ctx, a.Hash); got.LastUsedAt == nil || !got.LastUsedAt.Equal(t0.Add(2*time.Hour)) {
		t.Fatalf("last used = %v", got.LastUsedAt)
	}
	if err := s.Revoke(ctx, "bob", b.ID, t0); !errors.Is(err, apitoken.ErrNotFound) {
		t.Fatalf("bob revoked alice's token: %v", err)
	}
	if err := s.Revoke(ctx, "alice", b.ID, t0.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.Revoke(ctx, "alice", b.ID, t0.Add(4*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, _ = s.ByHash(ctx, b.Hash)
	if got.RevokedAt == nil || !got.RevokedAt.Equal(t0.Add(3*time.Hour)) || got.Active(t0.Add(5*time.Hour)) {
		t.Fatalf("revoked = %+v", got)
	}
	return secretA
}

func TestMem(t *testing.T) {
	exercise(t, tokenstore.NewMem())
	exerciseCap(t, tokenstore.NewMem(), "carol")
}

func TestFileCap(t *testing.T) {
	f, err := tokenstore.Open(filepath.Join(t.TempDir(), "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	exerciseCap(t, f, "carol")
}

// exerciseCap: CreateCapped never lets a person hold more than the cap of active tokens, however many are created at once;
// revoked and expired tokens do not count, other people's do not either.
func exerciseCap(t *testing.T, s apitoken.Store, login string) {
	t.Helper()
	ctx := context.Background()
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	const cap, tries = 5, 40
	mk := func(who string, exp *time.Time) apitoken.Token {
		_, tok, err := apitoken.New()
		if err != nil {
			t.Fatal(err)
		}
		tok.Login, tok.Name, tok.CreatedAt, tok.ExpiresAt = who, "t", now, exp
		return tok
	}
	var wg sync.WaitGroup
	var ok, limited atomic.Int32
	for i := 0; i < tries; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch err := s.CreateCapped(ctx, mk(login, nil), cap, now); {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, apitoken.ErrLimit):
				limited.Add(1)
			default:
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != cap || limited.Load() != tries-cap {
		t.Fatalf("created %d, refused %d; want %d and %d", ok.Load(), limited.Load(), cap, tries-cap)
	}
	list, _ := s.List(ctx, login)
	if len(list) != cap {
		t.Fatalf("%d tokens stored, want %d", len(list), cap)
	}
	if err := s.CreateCapped(ctx, mk(login, nil), cap, now); !errors.Is(err, apitoken.ErrLimit) {
		t.Fatalf("over the cap: %v", err)
	}
	if err := s.Revoke(ctx, login, list[0].ID, now); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateCapped(ctx, mk(login, nil), cap, now); err != nil {
		t.Fatalf("after a revoke: %v", err)
	}
}

func TestFilePersistsOnlyTheHash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.json")
	f, err := tokenstore.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	secret := exercise(t, f)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) || strings.Contains(string(raw), secret[len(apitoken.Prefix)+4:]) {
		t.Fatal("the file holds the secret")
	}
	if !strings.Contains(string(raw), apitoken.Hash(secret)) {
		t.Fatal("the file does not hold the hash")
	}
	again, err := tokenstore.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := again.ByHash(context.Background(), apitoken.Hash(secret)); err != nil || got.Name != "laptop" {
		t.Fatalf("reloaded = %+v, %v", got, err)
	}
}

func TestActive(t *testing.T) {
	now := time.Now()
	past, future := now.Add(-time.Minute), now.Add(time.Minute)
	for _, c := range []struct {
		tok  apitoken.Token
		want bool
	}{
		{apitoken.Token{}, true},
		{apitoken.Token{ExpiresAt: &future}, true},
		{apitoken.Token{ExpiresAt: &past}, false},
		{apitoken.Token{RevokedAt: &past}, false},
	} {
		if got := c.tok.Active(now); got != c.want {
			t.Errorf("%+v: active = %v", c.tok, got)
		}
	}
}

func TestNewTokensAreRandomAndWellFormed(t *testing.T) {
	s1, t1, _ := apitoken.New()
	s2, t2, _ := apitoken.New()
	if s1 == s2 || t1.ID == t2.ID || t1.Hash == t2.Hash {
		t.Fatal("two tokens are the same")
	}
	if !apitoken.LooksLike(s1) || apitoken.LooksLike("Bearer x") || t1.Hash != apitoken.Hash(s1) || !strings.HasPrefix(s1, t1.Hint) {
		t.Fatalf("token %q %+v", s1, t1)
	}
}

func TestPG(t *testing.T) {
	dsn := os.Getenv("HARNESS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("HARNESS_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	schema := fmt.Sprintf("work_test_tokens_%d", time.Now().UnixNano())
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		pool.Close()
	})
	if err := migrate.Run(ctx, pool, schema); err != nil {
		t.Fatal(err)
	}
	team := teamstore.NewPG(pool)
	for _, l := range []string{"alice", "bob"} {
		if _, err := team.UpsertUser(ctx, store.User{Login: l}); err != nil {
			t.Fatal(err)
		}
	}
	exercise(t, tokenstore.NewPG(pool))
	if _, err := team.UpsertUser(ctx, store.User{Login: "carol"}); err != nil {
		t.Fatal(err)
	}
	exerciseCap(t, tokenstore.NewPG(pool), "carol")
}
