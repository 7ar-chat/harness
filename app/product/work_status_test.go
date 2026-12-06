package product

import (
	"testing"

	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/work"
)

// A thread whose short run reference is already final (the run finished, the reference is not cleared yet) is idle, for the
// dashboard (statusOf) and for the work layer (sessionState) alike: neither may call it running.
func TestAThreadWhoseRunIsFinalIsIdleEverywhere(t *testing.T) {
	for _, st := range []string{store.StatusCompleted, store.StatusCancelled} {
		th := &store.Thread{ActiveRun: &store.ActiveRun{ID: "r1", Status: st}}
		if got := statusOf(th); got != "idle" {
			t.Errorf("statusOf with a %s run = %q, want idle", st, got)
		}
		if s, n := sessionState(th); s != work.StateIdle || n != nil {
			t.Errorf("sessionState with a %s run = %q %v, want idle", st, s, n)
		}
	}
	// an interrupted or failed run waits for a person, like a failed last run
	for _, st := range []string{store.StatusFailed, store.StatusInterrupted} {
		th := &store.Thread{ActiveRun: &store.ActiveRun{ID: "r1", Status: st}}
		if s, n := sessionState(th); s != work.StateNeedsYou || n == nil {
			t.Errorf("sessionState with a %s run = %q %v, want needs_you", st, s, n)
		}
	}
	for _, st := range []string{store.StatusRunning, store.StatusQueued} {
		th := &store.Thread{ActiveRun: &store.ActiveRun{ID: "r1", Status: st}}
		if statusOf(th) != st {
			t.Errorf("a %s run changed status to %q", st, statusOf(th))
		}
	}
}
