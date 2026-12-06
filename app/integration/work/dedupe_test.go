package work_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/7ar-chat/harness/core/factory"
)

func (e *env) draft(title, body string) string {
	return fmt.Sprintf(`{"projectId":%q,"kind":"task","title":%q,"body":%q}`, e.project, title, body)
}

func related(t *testing.T, m map[string]any) (string, []map[string]any) {
	t.Helper()
	res := m
	if r, ok := m["related"].(map[string]any); ok {
		res = r
	}
	var out []map[string]any
	for _, x := range res["related"].([]any) {
		out = append(out, x.(map[string]any))
	}
	return res["verdict"].(string), out
}

func TestWebCheckAndTheConflictFlow(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.task("bob", "Add dark mode to the settings page", "Users want a dark theme for the settings page.", 201)

	// check: a duplicate names who is on it; unrelated work is clear and needs no token.
	v, rel := related(t, e.must("alice", "POST", "/api/work/check", e.draft("Add dark mode to settings page", "A dark theme for settings."), 200))
	if v != "duplicate" || rel[0]["relation"] != "in_progress" || !strings.HasPrefix(rel[0]["why"].(string), "Bob's task, ") {
		t.Fatalf("check: %s %v", v, rel)
	}
	res := e.must("alice", "POST", "/api/work/check", e.draft("Rotate the TLS certificates of the gateway", "They expire in May."), 200)
	if res["verdict"] != "clear" || res["token"] != nil {
		t.Fatalf("clear check: %v", res)
	}
	e.must("dave", "POST", "/api/work/check", e.draft("x y", "z"), 404)

	// The web's new task: 409 with what was found, then created with the token — and only for that draft.
	conflict := e.task("alice", "Add dark mode to settings page", "A dark theme for settings.", 409)
	if conflict["error"].(map[string]any)["code"] != "related_work" {
		t.Fatalf("conflict: %v", conflict)
	}
	token := conflict["related"].(map[string]any)["token"].(string)
	other := fmt.Sprintf(`{"title":"Add dark mode to the settings page now","spec":"Dark theme for the settings page.","acknowledged":%q}`, token)
	e.must("alice", "POST", "/api/projects/"+e.project+"/tasks", other, 409)
	forged := `{"title":"Add dark mode to settings page","spec":"A dark theme for settings.","acknowledged":"forged"}`
	e.must("alice", "POST", "/api/projects/"+e.project+"/tasks", forged, 409)
	same := fmt.Sprintf(`{"title":"Add dark mode to settings page","spec":"A dark theme for settings.","acknowledged":%q}`, token)
	e.must("alice", "POST", "/api/projects/"+e.project+"/tasks", same, 201)

	// POST /api/work goes through the same check; the token is deterministic for the same draft and verdict.
	d := e.draft("Add dark mode to settings page", "A dark theme for settings.")
	c := e.must("bob", "POST", "/api/work", d, 409)
	// bob's own task is now one of the matches, so the token may differ: take the one it gives.
	tok := c["related"].(map[string]any)["token"].(string)
	it := e.must("bob", "POST", "/api/work", strings.TrimSuffix(d, "}")+`,"acknowledged":`+q(tok)+"}", 201)
	if it["kind"] != "task" || it["owner"] != "bob" || it["via"] != "web" {
		t.Fatalf("created: %v", it)
	}
	e.must("carol", "POST", "/api/work", e.draft("Write the changelog", "For 2.0."), 403)

	// A new session and a new requirement go through the check as well.
	e.must("bob", "POST", "/api/threads", `{"projectId":"`+e.project+`","title":"Add dark mode to settings page"}`, 409)
	e.must("bob", "POST", "/api/projects/"+e.project+"/requirements", `{"title":"Add dark mode to settings page","body":"theme"}`, 409)
	e.must("bob", "POST", "/api/projects/"+e.project+"/requirements", `{"title":"Export invoices as CSV","body":"monthly"}`, 201)
}

func TestCheckFindsWorkAlreadyDoneByAMergedPullRequest(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tid := e.task("bob", "Cache the search results in Redis", "Add a Redis cache in front of search.", 201)["id"].(string)
	if _, err := e.factory.Store.UpdateTask(context.Background(), tid, factory.Patch{State: ptr(factory.StateDone),
		PR: &factory.PullRequest{Number: 112, URL: "https://github.com/acme/api/pull/112"}}); err != nil {
		t.Fatal(err)
	}
	v, rel := related(t, e.must("alice", "POST", "/api/work/check", e.draft("Cache search results in Redis", "Put Redis in front of search."), 200))
	if v != "already_done" || rel[0]["relation"] != "done" || !strings.HasPrefix(rel[0]["why"].(string), "merged in #112 ") {
		t.Fatalf("check: %s %v", v, rel)
	}
	if pr := rel[0]["item"].(map[string]any)["pr"].(map[string]any); pr["state"] != "merged" {
		t.Fatalf("pr: %v", pr)
	}
	// The same through the API's creation route: refused until acknowledged.
	e.task("alice", "Cache search results in Redis", "Put Redis in front of search.", 409)
}

func TestCheckAsksAModelWhetherADecisionRulesWorkOut(t *testing.T) {
	t.Parallel()
	var asked int
	judge := func(_ context.Context, _, prompt string) (string, error) {
		asked++
		if !strings.Contains(prompt, "Internet Explorer 11") {
			return `{"against": []}`, nil
		}
		return "```json\n{\"against\": [1]}\n```", nil
	}
	e := newEnvWith(t, envOpts{judge: judge})
	body := `{"title":"No IE11","content":"We decided not to support Internet Explorer 11: no polyfills for IE11 in the web app.","path":"memories/semantic/decisions/2026-03-03-ie11.md"}`
	e.must("alice", "POST", "/api/memory?project="+e.project, body, 201)
	v, rel := related(t, e.must("bob", "POST", "/api/work/check", e.draft("Support Internet Explorer 11 in the web app", "Add the polyfills IE11 needs."), 200))
	if v != "decided_against" || rel[0]["relation"] != "decided_against" || rel[0]["memory"] == nil {
		t.Fatalf("check: %s %v", v, rel)
	}
	// From MCP too, with the decision quoted; and acknowledged creation still works.
	got := e.mcp("bob").ok("check_work", map[string]any{"project_id": e.project, "title": "Support Internet Explorer 11 in the web app", "body": "Add the polyfills IE11 needs."})
	if !strings.HasPrefix(got, "Verdict: decided_against") || !strings.Contains(got, "decision:") {
		t.Fatalf("mcp check: %s", got)
	}
	before := asked
	e.must("bob", "POST", "/api/work/check", e.draft("Rotate the TLS certificates of the gateway", "They expire in May."), 200)
	if asked != before {
		t.Fatal("the model was asked about unrelated work")
	}
}

func TestTriggersDoNotStartWorkThatIsAlreadyInProgress(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	dup := e.task("bob", "Upgrade the Postgres driver to v5", "Move to pgx v5.", 201)["id"].(string)

	tr, err := e.factory.Triggers.Register(ctx, factory.Trigger{ProjectID: e.project, Owner: "alice", Name: "pg", Kind: factory.TriggerCron, Schedule: "@every 1s", Enabled: true,
		Template: factory.Template{Title: "Upgrade the Postgres driver to v5", Spec: "Move to pgx v5."}})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(tr.NextFireAt) + 50*time.Millisecond)
	created, err := e.factory.Triggers.Tick(ctx)
	if err != nil || len(created) != 0 {
		t.Fatalf("a trigger started duplicate work: %v (%v)", created, err)
	}
	if ts, _ := e.factory.Tasks.List(ctx, factory.Filter{ProjectID: e.project, Limit: 50}); len(ts) != 1 {
		t.Fatalf("%d tasks", len(ts))
	}
	// The skip is recorded on the task that is already on it.
	e.eventually("the skip to be recorded", func() bool {
		evs, _ := e.factory.Store.ListEvents(ctx, dup, 50)
		for _, ev := range evs {
			if ev.Kind == factory.EventNote && strings.Contains(ev.Text, "not created") {
				return true
			}
		}
		return false
	})

	// A trigger with unrelated work is not stopped.
	tr2, err := e.factory.Triggers.Register(ctx, factory.Trigger{ProjectID: e.project, Owner: "alice", Name: "tls", Kind: factory.TriggerCron, Schedule: "@every 1s", Enabled: true,
		Template: factory.Template{Title: "Rotate the TLS certificates of the gateway", Spec: "They expire in May."}})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(tr2.NextFireAt) + 50*time.Millisecond)
	if created, err := e.factory.Triggers.Tick(ctx); err != nil || len(created) != 1 {
		t.Fatalf("an unrelated trigger: %v (%v)", created, err)
	}
	// A cron trigger's own earlier ticks do not block its next one.
	time.Sleep(1100 * time.Millisecond)
	if created, err := e.factory.Triggers.Tick(ctx); err != nil || len(created) != 1 {
		t.Fatalf("the next tick of a cron trigger: %v (%v)", created, err)
	}
}

func TestIntakeInvestigationIsCheckedLikeAnyWork(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := `{"kind":"linear_issue","repo":"acme","id":"ENG-9","title":"Search times out on long queries","body":"p99 is 9s","url":"https://linear.app/acme/issue/ENG-9"}`
	inv := e.must("bob", "POST", "/api/projects/"+e.project+"/intake/investigate", body, 201)
	tid, _ := inv["taskId"].(string)
	if tid == "" {
		t.Fatalf("investigate: %v", inv)
	}
	if it := e.must("carol", "GET", "/api/work/task/"+tid, "", 200); it["via"] != "intake" || it["owner"] != "bob" {
		t.Fatalf("item: %v", it)
	}
	// Someone else investigating the same issue is told bob is on it.
	c := e.must("alice", "POST", "/api/projects/"+e.project+"/intake/investigate", body, 409)
	if v, rel := related(t, c); v != "duplicate" || rel[0]["item"].(map[string]any)["id"] != tid {
		t.Fatalf("again: %s %v", v, rel)
	}
	e.must("carol", "POST", "/api/projects/"+e.project+"/intake/investigate", body, 403)
}
