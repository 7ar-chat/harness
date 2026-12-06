package worklock_test

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/7ar-chat/harness/adapters/store/worklock"
)

// Two lockers on two pools (two replicas) never hold the same key together; another key is not blocked; a cancelled
// wait gives up.
func TestPGLockExcludesAcrossPools(t *testing.T) {
	dsn := os.Getenv("HARNESS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("HARNESS_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	var lockers []*worklock.PG
	for i := 0; i < 2; i++ {
		pool, err := pgxpool.New(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		lockers = append(lockers, worklock.NewPG(pool))
	}
	var mu sync.Mutex
	inside, maxInside := 0, 0
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock, err := lockers[i%2].Lock(ctx, "work-create:p1")
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			inside++
			maxInside = max(maxInside, inside)
			mu.Unlock()
			time.Sleep(5 * time.Millisecond)
			mu.Lock()
			inside--
			mu.Unlock()
			unlock()
		}()
	}
	wg.Wait()
	if maxInside != 1 {
		t.Fatalf("%d holders at once", maxInside)
	}

	held, err := lockers[0].Lock(ctx, "work-create:p2")
	if err != nil {
		t.Fatal(err)
	}
	other, err := lockers[1].Lock(ctx, "work-create:p3")
	if err != nil {
		t.Fatalf("another key blocked: %v", err)
	}
	other()
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := lockers[1].Lock(short, "work-create:p2"); err == nil {
		t.Fatal("took a held lock")
	}
	held()
	again, err := lockers[1].Lock(ctx, "work-create:p2")
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	again()
}
