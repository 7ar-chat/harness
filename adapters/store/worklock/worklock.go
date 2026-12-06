// Package worklock is the lock that serializes the check-then-create of a project's work across replicas of the web
// server: a Postgres advisory lock on a key, held on one connection until it is released.
package worklock

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PG locks with pg_advisory_lock on pool: two replicas on the same database exclude each other for the same key.
type PG struct{ pool *pgxpool.Pool }

// NewPG returns a locker on pool.
func NewPG(pool *pgxpool.Pool) *PG { return &PG{pool: pool} }

// Lock waits for the lock of key (a cancelled ctx stops the wait) and returns the function that releases it. The lock
// belongs to a connection that is taken from the pool until then; if releasing fails the connection is closed, which
// drops the lock with it.
func (l *PG) Lock(ctx context.Context, key string) (func(), error) {
	conn, err := l.pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, key); err != nil {
		conn.Release()
		return nil, err
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, key); err != nil {
			_ = conn.Conn().Close(ctx)
		}
		conn.Release()
	}, nil
}
