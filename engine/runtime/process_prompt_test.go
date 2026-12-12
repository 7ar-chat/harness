package runtime_test

import (
	"context"
	"strings"
	"testing"

	"github.com/7ar-chat/harness/ai/llm/llmtest"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/engine/agent"
	"github.com/7ar-chat/harness/features/memory"
)

func TestSystemPromptIsByteStableAcrossTheStepsOfARun(t *testing.T) {
	// Every model call of a run sends the same system prompt (static part first, dynamic context last), so the provider's prefix cache keeps hitting.
	// Arrange
	r := newScriptedRig(t, false,
		llmtest.Turn{Chunks: streamedCall("c1", "list_files", `{}`)},
		llmtest.Turn{Chunks: streamedCall("c2", "list_files", `{"depth":1}`)},
		llmtest.Turn{Chunks: llmtest.Text("Done")},
	)
	h := &r.agent.Harness
	h.Sections = []agent.PromptSection{memory.PromptSection(r.mem)}
	h.Context = []agent.PromptSection{func(context.Context, agent.Input) string { return "CONTEXT-ENTRY" }}
	th, _ := r.st.CreateThread(context.Background(), "alice", "t")
	run, _, err := r.st.CreateRun(context.Background(), store.NewRun{ThreadID: th.ID, UserLogin: "alice", Model: "gpt-test", Message: store.Message{Role: store.RoleUser, Content: "list the files"}})
	if err != nil {
		t.Fatal(err)
	}

	// Act
	r.process(run)

	// Assert
	calls := r.model.Calls()
	if len(calls) < 3 {
		t.Fatalf("calls %d", len(calls))
	}
	first := calls[0].Messages[0].Content
	for i, c := range calls[1:3] {
		if c.Messages[0].Content != first {
			t.Fatalf("system prompt of call %d differs", i+2)
		}
	}
	if !strings.HasSuffix(first, "</context>") || strings.Index(first, "Date (UTC)") < strings.Index(first, "<memory>") {
		t.Fatalf("dynamic context not last: %q", first)
	}
}
