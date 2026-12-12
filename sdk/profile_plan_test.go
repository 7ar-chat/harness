package harness

import (
	"context"
	"slices"
	"testing"

	"github.com/7ar-chat/harness/adapters/store/memstore"
	"github.com/7ar-chat/harness/config"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/engine/tools"
)

func TestAReadOnlyRunCanSearchAndListSinceItCannotRunCommands(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := memstore.New()
	offered := func(mode string) []string {
		th, err := st.CreateThread(ctx, "alice", "t")
		if err != nil {
			t.Fatal(err)
		}
		run, _, err := st.CreateRun(ctx, store.NewRun{ThreadID: th.ID, UserLogin: "alice", Model: "m", Mode: mode, Message: store.Message{Role: store.RoleUser, Content: "hi"}})
		if err != nil {
			t.Fatal(err)
		}
		p := newProfile(&config.Config{}, st)
		var out []string
		for _, n := range sandboxToolNames {
			if p.allowTool(ctx, tools.RunContext{ThreadID: th.ID, RunID: run.ID, Login: "alice"}, n) {
				out = append(out, n)
			}
		}
		return out
	}

	// Act
	build, plan := offered(""), offered(store.ModePlan)

	// Assert
	if !slices.Equal(build, defaultTools) {
		t.Fatalf("build run %v, want %v", build, defaultTools)
	}
	for _, n := range readOnlyRunTools {
		if !slices.Contains(plan, n) {
			t.Errorf("a read-only run lacks %s: %v", n, plan)
		}
	}
}
