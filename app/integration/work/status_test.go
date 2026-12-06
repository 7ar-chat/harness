package work_test

import (
	"strings"
	"testing"
)

// The assistant and the dashboard read the same sessions: a session with no live run is idle for both, so "what's
// waiting?" and "what is running?" never say sessions run that the dashboard shows as quiet.
func TestIdleSessionsAreIdleForTheDashboardAndTheAssistantAlike(t *testing.T) {
	e := newEnv(t)
	for _, title := range []string{"alpha", "beta", "gamma", "delta"} {
		e.thread("alice", title)
	}
	c := e.mcp("alice")

	list := c.ok("list_work", map[string]any{"project_id": e.project})
	if strings.Contains(list, "running") {
		t.Fatalf("nothing is running, yet list_work says so:\n%s", list)
	}
	if !strings.Contains(list, "4 idle") {
		t.Fatalf("the header should count the 4 idle sessions:\n%s", list)
	}
	if got := c.ok("whats_waiting", map[string]any{"project_id": e.project}); !strings.Contains(got, "Nothing is waiting") {
		t.Fatalf("whats_waiting = %q", got)
	}

	// a session that waits for an approval is counted as waiting, not as running or idle
	e.waiting("alice", "epsilon", "echo hi")
	list = c.ok("list_work", map[string]any{"project_id": e.project})
	if !strings.Contains(list, "1 waiting for a person") || strings.Contains(list, "running") {
		t.Fatalf("one session waits, none runs:\n%s", list)
	}
}
