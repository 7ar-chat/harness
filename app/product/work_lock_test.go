package product

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/7ar-chat/harness/core/factory"
)

// recordingLocker is a CreationLocker shared by "replicas": it records the keys and excludes like a database lock.
type recordingLocker struct {
	mu    sync.Mutex
	keys  []string
	held  map[string]chan struct{}
	waits int
}

func (l *recordingLocker) Lock(ctx context.Context, key string) (func(), error) {
	l.mu.Lock()
	if l.held == nil {
		l.held = map[string]chan struct{}{}
	}
	ch := l.held[key]
	if ch == nil {
		ch = make(chan struct{}, 1)
		l.held[key] = ch
	}
	l.keys = append(l.keys, key)
	l.mu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Every creation takes the project's lock of the other replicas too (after this process's own).
func TestCreationTakesTheCrossReplicaLock(t *testing.T) {
	e := newWorkEnv(t, nil, nil)
	e.task("bob", "Add rate limiting to the public API", "Limit each key.", 201)
	e.locker.mu.Lock()
	keys := strings.Join(e.locker.keys, ",")
	e.locker.mu.Unlock()
	if keys != "work-create:"+e.project {
		t.Fatalf("keys = %q", keys)
	}
	// released: another creation is not blocked
	e.task("bob", "Translate the onboarding emails", "To French.", 201)
}

// A trigger's check-and-create and the web's creations of the same work race: exactly one task exists afterwards.
func TestTriggerAndWebCreationsDoNotDuplicate(t *testing.T) {
	e := newWorkEnv(t, nil, nil)
	const title = "Upgrade the Postgres driver to v5"
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			resp := e.do("POST", "/api/projects/"+e.project+"/tasks", "bob", `{"title":"`+title+`","spec":"Move to pgx v5."}`)
			code := resp.StatusCode
			_ = resp.Body.Close()
			if code != http.StatusCreated && code != http.StatusConflict {
				t.Errorf("web create: %d", code)
			}
		}()
		go func() {
			defer wg.Done()
			// what the trigger guard does: lock, ask the host, create
			unlock, err := e.hooks.LockCreations(e.ctx, e.project)
			if err != nil {
				t.Error(err)
				return
			}
			defer unlock()
			task := factory.Task{ProjectID: e.project, Owner: "alice", Title: title, Spec: "Move to pgx v5.",
				Source: factory.Source{Kind: factory.SourceGitHub, Key: "github:issue:acme/api#5:" + time.Now().Format(time.RFC3339Nano)}}
			if e.hooks.BeforeTriggerTask(e.ctx, task) {
				if _, _, err := e.f.Tasks.Create(e.ctx, task); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	all, err := e.f.Store.ListTasks(e.ctx, factory.Filter{ProjectID: e.project, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Fatalf("%d tasks created, want 1", len(all))
	}
}
