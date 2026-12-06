package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/7ar-chat/harness/core/work"
)

var me = work.Actor{Login: "alice", Channel: work.ChannelMCP}

func call(t *testing.T, f *fakeWork, name, args string) Result {
	t.Helper()
	d := Deps{Work: f, Projects: ProjectsFunc(func(_ context.Context, login string) ([]Project, error) {
		return []Project{{ID: "p1", Name: "api", Role: "owner", URL: "https://7ar.test/#/p/p1"}, {ID: "p2", Name: "web", Role: "viewer"}}, nil
	})}
	return Call(context.Background(), d, me, name, json.RawMessage(args))
}

func wantText(t *testing.T, r Result, isError bool, parts ...string) {
	t.Helper()
	if r.IsError != isError {
		t.Fatalf("isError = %v, want %v: %s", r.IsError, isError, r.Text)
	}
	for _, p := range parts {
		if !strings.Contains(r.Text, p) {
			t.Fatalf("result lacks %q:\n%s", p, r.Text)
		}
	}
}

func TestListWorkPutsNeedsYouFirstWithOwnerAndURL(t *testing.T) {
	f := newFakeWork()
	r := call(t, f, "list_work", `{}`)
	wantText(t, r, false, "3 item(s), 2 waiting for a person")
	lines := strings.Split(r.Text, "\n")[1:]
	if !strings.Contains(lines[0], "[needs_you: approval]") || !strings.Contains(lines[1], "[needs_you: merge]") || !strings.Contains(lines[2], "[running]") {
		t.Fatalf("order:\n%s", r.Text)
	}
	if !strings.Contains(lines[0], "on it: bob (via mcp)") || !strings.Contains(lines[0], "https://7ar.test/#/t/s1") || !strings.Contains(lines[0], "wants to run bash npm test") {
		t.Fatalf("line: %s", lines[0])
	}
	if !strings.Contains(lines[1], "(web only)") || !strings.Contains(lines[1], "PR #12 open") {
		t.Fatalf("line: %s", lines[1])
	}
	if f.calls[0] != "List alice mcp" {
		t.Fatalf("calls = %v", f.calls)
	}
}

func TestListWorkPassesTheFilter(t *testing.T) {
	f := newFakeWork()
	call(t, f, "list_work", `{"project_id":"p1","kinds":["task"],"states":["done"],"owner":"bob","query":"cache","limit":5}`)
	got := f.filters[0]
	if got.ProjectID != "p1" || len(got.Kinds) != 1 || got.Kinds[0] != work.KindTask || got.Owner != "bob" || got.Query != "cache" ||
		got.Limit != 5 || !got.IncludeClosed {
		t.Fatalf("filter = %+v (a closed state includes closed items)", got)
	}
}

func TestInvalidArgumentsAreToolErrors(t *testing.T) {
	f := newFakeWork()
	for _, c := range []struct{ tool, args string }{
		{"list_work", `{"kinds":["bug"]}`},
		{"list_work", `{"limit":0}`},
		{"list_work", `{"unknown":1}`},
		{"get_work", `{"kind":"task"}`},
		{"create_work", `{"project_id":"p1","title":"","body":"x"}`},
		{"act_on_work", `{"kind":"task","id":"t1","action":"explode"}`},
		{"act_on_work", `{"kind":"task","id":"t1","action":"answer"}`},
		{"act_on_work", `{"kind":"task","id":"t1","action":"raise_budget"}`},
		{"act_on_work", `{"kind":"task","id":"t1","action":"deny","always":true}`},
		{"list_work", `[1]`},
		{"nope", `{}`},
	} {
		r := call(t, f, c.tool, c.args)
		if !r.IsError {
			t.Errorf("%s %s: accepted: %s", c.tool, c.args, r.Text)
		}
	}
	if len(f.acts) != 0 || len(f.drafts) != 0 {
		t.Fatalf("an invalid call reached the service: %v %v", f.acts, f.drafts)
	}
}

func TestGetWorkShowsTheDetail(t *testing.T) {
	r := call(t, newFakeWork(), "get_work", `{"kind":"task","id":"t2"}`)
	wantText(t, r, false, "task t2: Merge the cache PR", "On it: alice", "Pull request: #12 (open)", "Waiting for: merge",
		"Must be answered in the web app (merges are web-only): https://7ar.test/#/tasks/t2", "Asked:\nCache the user lookups.",
		"- agent: opened #12", "Actions available from here: cancel")
}

func TestServiceErrorsBecomeWordsForTheModel(t *testing.T) {
	f := newFakeWork()
	wantText(t, call(t, f, "get_work", `{"kind":"task","id":"missing"}`), true, "Not found")
	wantText(t, call(t, f, "get_work", `{"kind":"task","id":"secret"}`), true, "Not allowed")
	wantText(t, call(t, f, "check_work", `{"project_id":"nope","title":"x","body":"y"}`), true, "Invalid request", "unknown project")
	f.actErr = errors.New("database on fire")
	r := call(t, f, "act_on_work", `{"kind":"task","id":"t1","action":"cancel"}`)
	wantText(t, r, true, "internal error")
	if strings.Contains(r.Text, "fire") {
		t.Fatal("an internal error leaked")
	}
}

func TestCheckWorkShowsVerdictAndRelated(t *testing.T) {
	f := newFakeWork()
	f.check = work.CheckResult{Verdict: work.VerdictRelated, Related: []work.Related{
		{Relation: work.RelationSimilar, Score: 0.6, Why: "Alice's task, running for 2h", Item: &f.items[0]},
		{Relation: work.RelationDecidedAgainst, Score: 0.8, Why: "decided on 3 March", Memory: &work.MemoryRef{ID: "m1", Text: "No Redis."}},
	}}
	r := call(t, f, "check_work", `{"project_id":"p1","title":"Rate limits","body":"Add rate limits"}`)
	wantText(t, r, false, "Verdict: related", "[similar 60%] Alice's task", `task t1 "Add rate limits" (running, on it: alice)`, "decision: No Redis.")
	if f.drafts[0].Kind != work.KindTask {
		t.Fatalf("default kind = %q", f.drafts[0].Kind)
	}
}

func TestCreateWorkBlocksThenCreatesOnceAcknowledged(t *testing.T) {
	f := newFakeWork()
	f.check = work.CheckResult{Verdict: work.VerdictDuplicate, Token: "ack-123", Related: []work.Related{
		{Relation: work.RelationInProgress, Score: 0.9, Why: "Alice's task, running for 2h", Item: &f.items[0]},
	}}
	args := `{"project_id":"p1","title":"Rate limits","body":"Add rate limits to the API"}`
	r := call(t, f, "create_work", args)
	wantText(t, r, false, "NOT CREATED", "verdict: duplicate", "Alice's task", "https://7ar.test/#/tasks/t1", "Show this related work to the person", "ack-123")

	r = call(t, f, "create_work", strings.TrimSuffix(args, "}")+`,"acknowledged":"ack-123"}`)
	wantText(t, r, false, "Created task new1: Rate limits", "https://7ar.test/#/tasks/new1")
	if f.drafts[1].Acknowledged != "ack-123" || f.calls[1] != "Create alice mcp" {
		t.Fatalf("drafts = %+v calls = %v", f.drafts, f.calls)
	}
}

func TestActOnWork(t *testing.T) {
	f := newFakeWork()
	r := call(t, f, "act_on_work", `{"kind":"session","id":"s1","action":"approve"}`)
	wantText(t, r, false, "Done: approve on session s1", "[running]")
	if a := f.acts[0]; a.Kind != work.ActApprove || a.Always {
		t.Fatalf("act = %+v", a)
	}
	call(t, f, "act_on_work", `{"kind":"task","id":"t1","action":"raise_budget","budget_usd":25}`)
	if a := f.acts[1]; a.Budget == nil || a.Budget.MaxUSD != 25 {
		t.Fatalf("act = %+v", a)
	}
	call(t, f, "act_on_work", `{"kind":"task","id":"t1","action":"steer","text":"use the token bucket"}`)
	if a := f.acts[2]; a.Text != "use the token bucket" || a.Budget != nil {
		t.Fatalf("act = %+v", a)
	}
}

func TestNoToolOffersAnAlwaysApproval(t *testing.T) {
	// "Always" approvals are web-only in every project setting, and every channel these tools serve is remote: the
	// tools do not offer them at all (an MCP client or the assistant cannot grant itself autonomy for a run).
	for _, tl := range Tools() {
		if _, ok := tl.Input.Properties["always"]; ok {
			t.Fatalf("%s takes always", tl.Name)
		}
	}
	f := newFakeWork()
	wantText(t, call(t, f, "act_on_work", `{"kind":"session","id":"s1","action":"approve","always":true}`), true, "Invalid arguments")
	if len(f.acts) != 0 {
		t.Fatalf("acts = %+v", f.acts)
	}
}

func TestLinesSayHowLongWorkHasBeenGoing(t *testing.T) {
	defer func(n func() time.Time) { now = n }(now)
	now = func() time.Time { return t0.Add(2 * time.Hour) }
	f := newFakeWork()
	f.items[0].CreatedAt = t0
	f.items[0].UpdatedAt = t0.Add(110 * time.Minute)
	f.items = append(f.items, work.Item{Kind: work.KindTask, ID: "t3", Title: "Old cache", Owner: "carol", State: work.StateDone,
		UpdatedAt: t0.Add(-72 * time.Hour)})
	r := call(t, f, "list_work", `{"include_closed":true}`)
	wantText(t, r, false, "Add rate limits · api · on it: alice (via web) · started 2h ago", "on it: carol · done 3d ago")
	f.details["task/t1"] = work.Detail{Item: f.items[0]}
	wantText(t, call(t, f, "get_work", `{"kind":"task","id":"t1"}`), false, "When: started 2h ago, last activity 10m ago")
	if age(time.Time{}) != "" || age(t0.Add(2*time.Hour-time.Second)) != "just now" {
		t.Fatal("age of a zero or a recent time")
	}
}

func TestWebOnlyActionsGiveTheLink(t *testing.T) {
	f := newFakeWork()
	f.actErr = fmt.Errorf("%w: merges stay in the web app", work.ErrWebOnly)
	r := call(t, f, "act_on_work", `{"kind":"task","id":"t2","action":"merge"}`)
	wantText(t, r, false, "NOT DONE: merge on task t2 must be taken in the web app (merges stay in the web app)", "https://7ar.test/#/tasks/t2")
	// The gatekeeper's form: the reason first, then ErrWebOnly.
	f.actErr = fmt.Errorf("this command pushes to a branch: %w", work.ErrWebOnly)
	r = call(t, f, "act_on_work", `{"kind":"task","id":"t2","action":"approve"}`)
	wantText(t, r, false, "must be taken in the web app (this command pushes to a branch). Send the person this link")
}

func TestListProjects(t *testing.T) {
	r := call(t, newFakeWork(), "list_projects", `{}`)
	wantText(t, r, false, "2 project(s)", "- api (id p1) · role: owner · https://7ar.test/#/p/p1", "- web (id p2) · role: viewer")
	r = Call(context.Background(), Deps{Work: newFakeWork()}, me, "list_projects", nil)
	wantText(t, r, true, "cannot be listed")
}

func TestWhatsWaitingGroupsByProject(t *testing.T) {
	f := newFakeWork()
	r := call(t, f, "whats_waiting", `{}`)
	wantText(t, r, false, "2 item(s) waiting, in 2 project(s).", "api (1):\n- task t2", "web (1):\n- session s1")
	if st := f.filters[0].States; len(st) != 1 || st[0] != work.StateNeedsYou {
		t.Fatalf("filter = %+v", f.filters[0])
	}
	r = call(t, f, "whats_waiting", `{"mine_only":true}`)
	wantText(t, r, false, "1 item(s) waiting, in 1 project(s).", "task t2")
	if f.filters[1].Owner != "alice" {
		t.Fatalf("filter = %+v", f.filters[1])
	}
}

func TestEveryToolIsDescribedForAModel(t *testing.T) {
	want := []string{"list_work", "get_work", "check_work", "create_work", "act_on_work", "list_projects", "whats_waiting"}
	var got []string
	for _, tl := range Tools() {
		got = append(got, tl.Name)
		if len(tl.Description) < 80 || tl.Input == nil || tl.Input.Type != "object" || tl.Input.AdditionalProperties == nil {
			t.Errorf("%s: description or schema too loose", tl.Name)
		}
		for name, p := range tl.Input.Properties {
			if p.Description == "" {
				t.Errorf("%s.%s has no description", tl.Name, name)
			}
		}
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("tools = %v", got)
	}
	if d := byName["create_work"].Description; !strings.Contains(d, "only after the person explicitly confirms") {
		t.Fatal("create_work does not tell the model to ask the person")
	}
}

// A refusal always carries a link: the item's, and when the item has none, its project's.
func TestWebOnlyRefusalFallsBackToTheProjectLink(t *testing.T) {
	f := newFakeWork()
	f.actErr = fmt.Errorf("this call touches the protected path .env: %w", work.ErrWebOnly)
	f.details["task/t9"] = work.Detail{Item: work.Item{Kind: work.KindTask, ID: "t9", ProjectID: "p1", Title: "No url"}}
	r := call(t, f, "act_on_work", `{"kind":"task","id":"t9","action":"approve"}`)
	wantText(t, r, false, "NOT DONE", "https://7ar.test/#/p/p1")
}

// A person's request for approvals (policy supervised) reaches the server, and the tool says what the default does.
func TestCreateWorkCarriesThePolicyAndDescribesTheDefault(t *testing.T) {
	f := newFakeWork()
	call(t, f, "create_work", `{"project_id":"p1","kind":"task","title":"Echo","body":"Run echo hi","policy":"supervised"}`)
	if len(f.drafts) == 0 || f.drafts[len(f.drafts)-1].Policy != "supervised" {
		t.Fatalf("drafts = %+v", f.drafts)
	}
	for _, d := range definitions() {
		if d.Name == "create_work" && (!strings.Contains(d.Description, "without asking") || !strings.Contains(d.Description, "supervised")) {
			t.Fatalf("create_work does not say what a task does about approvals: %s", d.Description)
		}
	}
}
