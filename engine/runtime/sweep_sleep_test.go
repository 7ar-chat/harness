package runtime

import (
	"context"
	"testing"

	"github.com/7ar-chat/harness/core/store"
)

func TestTheSweeperSparesRunsThisProcessIsExecuting(t *testing.T) {
	// Arrange: no Redis, one run in flight here and one that belongs to nobody.
	r := &Runtime{inflight: map[string]context.CancelCauseFunc{"mine": func(error) {}}}
	alive := r.aliveInRedis(context.Background())

	// Act
	mine, other := alive(&store.Run{ID: "mine"}), alive(&store.Run{ID: "other"})

	// Assert
	if !mine || other {
		t.Fatalf("mine %v, other %v", mine, other)
	}
}
