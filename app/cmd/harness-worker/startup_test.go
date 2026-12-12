package main

import (
	"context"
	"slices"
	"testing"

	"github.com/7ar-chat/harness/adapters/store/memstore"
	"github.com/7ar-chat/harness/config"
	"github.com/7ar-chat/harness/engine/tools"
	harness "github.com/7ar-chat/harness/sdk"
)

func TestTheWorkerStartsWithTheProductsTools(t *testing.T) {
	// Arrange
	wkEnv(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SANDBOX_BACKEND", "local")
	t.Setenv("LOCAL_WORKSPACE", t.TempDir())
	t.Setenv("LOCAL_STATE_DIR", t.TempDir())
	ctx := context.Background()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	st := memstore.New()
	features, release, err := workerFeatures(wkGetenv(nil), true)(ctx, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)

	// Act
	h, err := harness.New(harness.Options{Config: cfg, Store: st, Features: features})
	if err != nil {
		t.Fatal(err)
	}
	thread, err := h.NewThread(ctx, "alice", "")
	if err != nil {
		t.Fatal(err)
	}
	list, cleanup, err := h.Agent.Tools.Tools(ctx, tools.RunContext{ThreadID: thread.ID, RunID: "run-1", Login: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	var names []string
	for _, tl := range list {
		info, err := tl.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, info.Name)
	}

	// Assert
	for _, want := range []string{"execute_command", "read_file", "edit_file", "ask_user", "publish_artifact", "memory_search"} {
		if !slices.Contains(names, want) {
			t.Errorf("%s is not offered: %v", want, names)
		}
	}
}
