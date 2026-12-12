package agent

import (
	"testing"
	"time"

	"github.com/7ar-chat/harness/core/store"
)

func userRow(id, text string, at time.Time) *store.Message {
	return &store.Message{ID: id, Role: store.RoleUser, Content: text, CreatedAt: at}
}

func assistantCalling(id, callID, tool, args string) *store.Message {
	return &store.Message{ID: id, Role: store.RoleAssistant, ToolCalls: []store.ToolCall{{ID: callID, Type: "function", Function: store.ToolCallFunction{Name: tool, Arguments: args}}}}
}

func toolRow(callID, content string, md map[string]any) *store.Message {
	return &store.Message{ID: "t-" + callID, Role: store.RoleTool, ToolCallID: callID, Content: content, Metadata: md}
}

func artifactMD(path, change string) map[string]any {
	return map[string]any{"artifacts": []any{map[string]any{"path": path, "change": change}}}
}

func TestTurnMessagesStartAtTheLastUserMessageThatIsNotASteer(t *testing.T) {
	// Arrange
	steer := &store.Message{ID: "s", Role: store.RoleUser, Content: "also B", Metadata: map[string]any{"steer": true}}
	msgs := []*store.Message{userRow("u1", "first", time.Time{}), assistantCalling("a1", "c1", "t", "{}"), userRow("u2", "second", time.Time{}), assistantCalling("a2", "c2", "t", "{}"), steer}

	// Act
	turn := turnMessages(msgs)

	// Assert
	if len(turn) != 3 || turn[0].ID != "u2" {
		t.Fatalf("turn starts at %v (%d messages)", turn[0].ID, len(turn))
	}
	if all := turnMessages(msgs[1:2]); len(all) != 1 {
		t.Fatalf("no user message: %d", len(all))
	}
}

func TestSeedGuardsRestoresTheStreakErrorsAndFileIntentOfTheTurn(t *testing.T) {
	// Arrange
	st := newState(10)
	failed := toolRow("c2", "Error: boom 1", nil)
	failed.Error = "boom"
	turn := []*store.Message{
		userRow("u", "go", time.Time{}),
		{ID: "a1", Role: store.RoleAssistant, Content: "I will write /workspace/outputs/x.md", ToolCalls: []store.ToolCall{
			{ID: "c1", Function: store.ToolCallFunction{Name: "t", Arguments: `{"a":1}`}},
			{ID: "c2", Function: store.ToolCallFunction{Name: "t", Arguments: `{"a":2}`}},
			{ID: "c3", Function: store.ToolCallFunction{Name: "t", Arguments: `{"a":3}`}},
		}},
		toolRow("c1", "fine", artifactMD("/workspace/data/in.xlsx", store.ChangeUpdated)),
		failed,
	}
	st.g.forceAnswer = true

	// Act
	st.seedGuards(turn)

	// Assert
	g := &st.g
	if len(g.turn) != 2 || g.turn[1].Failed != true || g.turn[0].Name != "t" {
		t.Errorf("turn calls %+v", g.turn)
	}
	if g.failedInRow != 1 || g.errors[errorKey("Error: boom 1")] != 1 {
		t.Errorf("failures %d %v", g.failedInRow, g.errors)
	}
	if !g.asksFile || !g.inPlace {
		t.Errorf("asksFile %v inPlace %v", g.asksFile, g.inPlace)
	}
	if g.forceAnswer {
		t.Error("a new run did not get its tools back")
	}
	if len(g.recent) != 2 {
		t.Errorf("recent %d: the call without a result must not count", len(g.recent))
	}
}
