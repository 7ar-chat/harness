package main

import (
	"context"
	"slices"
	"testing"

	"github.com/7ar-chat/harness/engine/tools"
	harness "github.com/7ar-chat/harness/sdk"
)

// productTools are what the model of the product must get: the coding core and what the product adds to it.
var productTools = []string{"execute_command", "read_file", "edit_file", "update_plan", "ask_user", "publish_artifact",
	"memory_search", "memory_create"}

func toolNames(t *testing.T, h *harness.Harness) []string {
	t.Helper()
	ctx := context.Background()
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
	return names
}

func TestTheProductCompositionStartsWithTheToolsItsFeaturesNeed(t *testing.T) {
	for name, team := range map[string]bool{"solo": false, "team": true} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			wbEnv(t)
			t.Setenv("SANDBOX_BACKEND", "local")

			// Act
			b, err := buildWith(context.Background(), wbConfig(t), false, team)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = b.closer.Close() })
			names := toolNames(t, b.h)

			// Assert
			for _, want := range productTools {
				if !slices.Contains(names, want) {
					t.Errorf("%s is not offered: %v", want, names)
				}
			}
			if slices.Contains(names, "write_file") {
				t.Errorf("the coding core does not offer write_file: %v", names)
			}
		})
	}
}
