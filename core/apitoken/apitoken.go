// Package apitoken is the personal access tokens a person creates to let an external client (an MCP client such as
// Claude Desktop, Claude Code or Cursor) act as them. A token is random, shown once when it is created, and only its
// SHA-256 hash is stored: a leaked store does not leak usable tokens. A token has a name, an optional expiry and can be
// revoked; a revoked or expired token authenticates nobody.
package apitoken

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// Prefix starts every token, so secret scanners and people recognise one ("7ar personal access token").
const Prefix = "7ar_pat_"

// Token is one personal access token, without its secret.
type Token struct {
	ID    string `json:"id"`
	Login string `json:"login"`
	Name  string `json:"name"`
	// Hash is the hex SHA-256 of the secret (see Hash).
	Hash string `json:"hash"`
	// Hint is the start of the secret (the prefix and four characters), to recognise a token in a list.
	Hint       string     `json:"hint"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
	ExpiresAt  *time.Time `json:"expiresAt,omitempty"`
	RevokedAt  *time.Time `json:"revokedAt,omitempty"`
}

// Active reports whether t authenticates at now: not revoked and not expired.
func (t Token) Active(now time.Time) bool {
	return t.RevokedAt == nil && (t.ExpiresAt == nil || now.Before(*t.ExpiresAt))
}

// ErrNotFound is returned for an unknown token (or one of another person).
var ErrNotFound = errors.New("apitoken: no such token")

// ErrLimit is returned by CreateCapped when the person already holds the most active tokens allowed.
var ErrLimit = errors.New("apitoken: too many active tokens")

// Store keeps tokens. Implementations: adapters/store/tokenstore (memory, JSON file, Postgres).
type Store interface {
	// Create stores t (t.ID and t.Hash set by the caller; the hash is unique).
	Create(ctx context.Context, t Token) error
	// CreateCapped is Create that refuses with ErrLimit when t.Login already has max active tokens at now. The count and
	// the insert are one atomic step: any number of concurrent calls (also from several replicas) leave at most max.
	CreateCapped(ctx context.Context, t Token, max int, now time.Time) error
	// List returns login's tokens, newest first, revoked ones included.
	List(ctx context.Context, login string) ([]Token, error)
	// ByHash returns the token whose secret hashes to hash, ErrNotFound when none.
	ByHash(ctx context.Context, hash string) (Token, error)
	// Revoke marks login's token id revoked at at (ErrNotFound when login has no such token; revoking twice keeps the
	// first time).
	Revoke(ctx context.Context, login, id string, at time.Time) error
	// Touch records that token id was used at at.
	Touch(ctx context.Context, id string, at time.Time) error
}

// New returns a fresh secret and the Token to store for it (ID, Hash and Hint set; the caller fills the rest).
func New() (secret string, t Token, err error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", Token{}, err
	}
	var id [12]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", Token{}, err
	}
	secret = Prefix + base64.RawURLEncoding.EncodeToString(b[:])
	return secret, Token{ID: "tok_" + hex.EncodeToString(id[:]), Hash: Hash(secret), Hint: secret[:len(Prefix)+4]}, nil
}

// Hash is the stored form of a secret: the hex SHA-256. The secret has 256 random bits, so a fast hash is enough (no
// password-style stretching is needed against guessing).
func Hash(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}

// LooksLike reports whether s has the shape of a token (to refuse garbage before a store lookup).
func LooksLike(s string) bool {
	return strings.HasPrefix(s, Prefix) && len(s) == len(Prefix)+43
}
