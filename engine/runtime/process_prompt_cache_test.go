package runtime_test

import (
	"context"

	"github.com/7ar-chat/harness/core/store"
)

// mustRun loads a run.
func (r *rig) mustRun(id string) *store.Run {
	r.t.Helper()
	run, err := r.st.GetRun(context.Background(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return run
}
