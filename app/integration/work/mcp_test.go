package work_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/7ar-chat/harness/core/factory"
)

func ptr[T any](v T) *T { return &v }

func TestMCPServesTheWorkTools(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.mcp("alice")
	res, err := c.cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range res.Tools {
		names = append(names, tl.Name)
		readOnly := slices.Contains([]string{"list_work", "get_work", "check_work", "list_projects", "whats_waiting"}, tl.Name)
		if tl.Annotations == nil || tl.Annotations.ReadOnlyHint != readOnly {
			t.Errorf("%s: read-only hint %+v, want %v", tl.Name, tl.Annotations, readOnly)
		}
	}
	slices.Sort(names)
	want := []string{"act_on_work", "check_work", "create_work", "get_work", "list_projects", "list_work", "whats_waiting"}
	if !slices.Equal(names, want) {
		t.Fatalf("tools = %v, want %v", names, want)
	}
	// Bad arguments are an error result the model can read, not a transport failure.
	if s, isErr := c.call("get_work", map[string]any{"kind": "spaceship", "id": "x"}); !isErr || !strings.Contains(s, "Invalid arguments") {
		t.Fatalf("bad kind: %v %s", isErr, s)
	}
}

func TestMCPListsWorkWithWhoIsOnIt(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tid := e.task("bob", "Add rate limiting to the public API", "Limit each key to 100 requests a minute.", 201)["id"].(string)
	waiting := e.waiting("bob", "Deploy script", "echo hi")
	personal := e.personal("alice", "alice private notes")

	alice, bob, dave := e.mcp("alice"), e.mcp("bob"), e.mcp("dave")

	if p := alice.ok("list_projects", nil); !strings.Contains(p, e.project) || !strings.Contains(p, "owner") {
		t.Fatalf("alice's projects: %s", p)
	}
	if p := e.mcp("carol").ok("list_projects", nil); !strings.Contains(p, "viewer") {
		t.Fatalf("carol's role: %s", p)
	}
	if p := dave.ok("list_projects", nil); strings.Contains(p, e.project) {
		t.Fatalf("dave sees the project: %s", p)
	}

	// A teammate sees what bob is doing, who is on it, and what waits for a person (first).
	list := alice.ok("list_work", map[string]any{"project_id": e.project})
	if !strings.Contains(list, "task "+tid) || !strings.Contains(list, "Add rate limiting") || !strings.Contains(list, "on it: bob") {
		t.Fatalf("alice's list: %s", list)
	}
	if !strings.Contains(list, "session "+waiting+" [needs_you: approval]") || !strings.Contains(list, "wants to run execute_command") {
		t.Fatalf("the waiting session is not listed as needing a person: %s", list)
	}
	if strings.Index(list, "session "+waiting) > strings.Index(list, "task "+tid) {
		t.Fatalf("needs_you work does not come first: %s", list)
	}
	// Filters.
	if got := alice.ok("list_work", map[string]any{"project_id": e.project, "states": []string{"needs_you"}}); strings.Contains(got, tid) || !strings.Contains(got, waiting) {
		t.Fatalf("states filter: %s", got)
	}
	if got := alice.ok("list_work", map[string]any{"project_id": e.project, "kinds": []string{"task"}, "query": "rate limiting"}); !strings.Contains(got, tid) || strings.Contains(got, waiting) {
		t.Fatalf("kinds/query filter: %s", got)
	}
	if got := alice.ok("list_work", map[string]any{"owner": "carol"}); !strings.Contains(got, "No work matches") {
		t.Fatalf("owner filter: %s", got)
	}

	// Privacy: dave sees none of the project's work; alice's personal session is hers alone.
	if got := dave.ok("list_work", nil); strings.Contains(got, tid) || strings.Contains(got, waiting) || strings.Contains(got, personal) {
		t.Fatalf("dave's list: %s", got)
	}
	if got := bob.ok("list_work", nil); strings.Contains(got, personal) {
		t.Fatalf("bob sees alice's personal session: %s", got)
	}
	if got := alice.ok("list_work", map[string]any{"kinds": []string{"session"}}); !strings.Contains(got, personal) {
		t.Fatalf("alice does not see her own session: %s", got)
	}
	if s, isErr := dave.call("list_work", map[string]any{"project_id": e.project}); !isErr || !strings.Contains(s, "Not found") {
		t.Fatalf("dave listing the project: %v %s", isErr, s)
	}

	// get_work: the detail with the spec, and the actions offered per role.
	got := alice.ok("get_work", map[string]any{"kind": "task", "id": tid})
	if !strings.Contains(got, "Limit each key to 100 requests a minute.") || !strings.Contains(got, "cancel") {
		t.Fatalf("get_work: %s", got)
	}
	if got := e.mcp("carol").ok("get_work", map[string]any{"kind": "task", "id": tid}); !strings.Contains(got, "Actions available from here: none") {
		t.Fatalf("a viewer is offered actions: %s", got)
	}
	if s, isErr := dave.call("get_work", map[string]any{"kind": "task", "id": tid}); !isErr || !strings.Contains(s, "Not found") {
		t.Fatalf("dave reads the task: %v %s", isErr, s)
	}
	if s, isErr := bob.call("get_work", map[string]any{"kind": "session", "id": personal}); !isErr || !strings.Contains(s, "Not found") {
		t.Fatalf("bob reads alice's personal session: %v %s", isErr, s)
	}
	// whats_waiting digests what needs a person.
	if w := alice.ok("whats_waiting", nil); !strings.Contains(w, waiting) {
		t.Fatalf("whats_waiting: %s", w)
	}
	if w := dave.ok("whats_waiting", nil); strings.Contains(w, waiting) {
		t.Fatalf("whats_waiting leaks: %s", w)
	}

	// Closed work is listed on request only.
	if _, err := e.factory.Store.UpdateTask(context.Background(), tid, factory.Patch{State: ptr(factory.StateCancelled)}); err != nil {
		t.Fatal(err)
	}
	if got := alice.ok("list_work", map[string]any{"project_id": e.project, "kinds": []string{"task"}}); strings.Contains(got, tid) {
		t.Fatalf("closed task listed as open: %s", got)
	}
	if got := alice.ok("list_work", map[string]any{"project_id": e.project, "kinds": []string{"task"}, "include_closed": true}); !strings.Contains(got, tid) {
		t.Fatalf("include_closed: %s", got)
	}
}

func TestMCPCheckVerdicts(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	inProgress := e.task("bob", "Add dark mode to the settings page", "Users want a dark theme for the settings page.", 201)["id"].(string)
	merged := e.task("bob", "Cache the search results in Redis", "Add a Redis cache in front of search.", 201)["id"].(string)
	if _, err := e.factory.Store.UpdateTask(context.Background(), merged, factory.Patch{State: ptr(factory.StateDone),
		PR: &factory.PullRequest{Number: 112, URL: "https://github.com/acme/api/pull/112"}}); err != nil {
		t.Fatal(err)
	}
	alice := e.mcp("alice")
	check := func(title, body string) string {
		return alice.ok("check_work", map[string]any{"project_id": e.project, "title": title, "body": body})
	}

	// Work someone is on: duplicate, naming who.
	if got := check("Add dark mode to settings page", "A dark theme for settings."); !strings.HasPrefix(got, "Verdict: duplicate") ||
		!strings.Contains(got, inProgress) || !strings.Contains(got, "Bob's task") || !strings.Contains(got, "blocking") {
		t.Fatalf("duplicate: %s", got)
	}
	// Work a merged pull request did: already done.
	if got := check("Cache search results in Redis", "Put Redis in front of search."); !strings.HasPrefix(got, "Verdict: already_done") || !strings.Contains(got, "merged in #112") {
		t.Fatalf("already_done: %s", got)
	}
	// Unrelated work is clear and nothing is blocking.
	if got := check("Rotate the TLS certificates of the gateway", "They expire in May."); !strings.HasPrefix(got, "Verdict: clear") || strings.Contains(got, "blocking") {
		t.Fatalf("clear: %s", got)
	}
	// Checking creates nothing.
	if got := alice.ok("list_work", map[string]any{"project_id": e.project, "kinds": []string{"task"}, "include_closed": true}); strings.Count(got, "- task ") != 2 {
		t.Fatalf("check created work: %s", got)
	}
	if s, isErr := e.mcp("dave").call("check_work", map[string]any{"project_id": e.project, "title": "x y z", "body": "q"}); !isErr || !strings.Contains(s, "Not found") {
		t.Fatalf("an outsider checks: %v %s", isErr, s)
	}
}

func TestMCPCreateWorkOnlyThroughTheCheck(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.task("bob", "Add dark mode to the settings page", "Users want a dark theme for the settings page.", 201)
	alice := e.mcp("alice")
	draft := func(extra map[string]any) map[string]any {
		m := map[string]any{"project_id": e.project, "title": "Add dark mode to settings page", "body": "A dark theme for settings."}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	tasks := func() int {
		return strings.Count(alice.ok("list_work", map[string]any{"project_id": e.project, "kinds": []string{"task"}}), "- task ")
	}

	// The duplicate is NOT created: the answer lists it with a token.
	res := alice.ok("create_work", draft(nil))
	if !strings.Contains(res, "NOT CREATED") || !strings.Contains(res, "duplicate") {
		t.Fatalf("blocked create: %s", res)
	}
	token := strings.TrimSpace(res[strings.LastIndex(res, "\n"):])
	if token == "" || strings.Contains(token, " ") {
		t.Fatalf("no token: %s", res)
	}
	if tasks() != 1 {
		t.Fatalf("a blocked create made work (%d tasks)", tasks())
	}

	// A forged token, and a real token used for another text, are refused.
	if got := alice.ok("create_work", draft(map[string]any{"acknowledged": "forged"})); !strings.Contains(got, "NOT CREATED") {
		t.Fatalf("forged: %s", got)
	}
	if got := alice.ok("create_work", draft(map[string]any{"acknowledged": token, "title": "Add dark mode to the settings page now"})); !strings.Contains(got, "NOT CREATED") {
		t.Fatalf("token reused for another title: %s", got)
	}
	if tasks() != 1 {
		t.Fatalf("a refused acknowledgement made work")
	}
	// The real token creates it, as alice, from MCP.
	if got := alice.ok("create_work", draft(map[string]any{"acknowledged": token})); !strings.HasPrefix(got, "Created task ") {
		t.Fatalf("acknowledged: %s", got)
	}
	if tasks() != 2 {
		t.Fatalf("acknowledged create made %d tasks", tasks())
	}
	if list := alice.ok("list_work", map[string]any{"project_id": e.project, "owner": "alice"}); !strings.Contains(list, "(via mcp)") {
		t.Fatalf("the new task does not say it came from MCP: %s", list)
	}

	// Clear work needs no token. A viewer cannot create; an outsider does not know the project.
	if got := alice.ok("create_work", map[string]any{"project_id": e.project, "title": "Rotate the TLS certificates of the gateway", "body": "They expire in May."}); !strings.HasPrefix(got, "Created task ") {
		t.Fatalf("clear create: %s", got)
	}
	if s, isErr := e.mcp("carol").call("create_work", map[string]any{"project_id": e.project, "title": "Write the changelog", "body": "For 2.0."}); !isErr || !strings.Contains(s, "Not allowed") {
		t.Fatalf("viewer create: %v %s", isErr, s)
	}
	if s, isErr := e.mcp("dave").call("create_work", map[string]any{"project_id": e.project, "title": "Write the changelog", "body": "For 2.0."}); !isErr || !strings.Contains(s, "Not found") {
		t.Fatalf("outsider create: %v %s", isErr, s)
	}
	if s, isErr := alice.call("create_work", map[string]any{"project_id": e.project, "title": "no body"}); !isErr || !strings.Contains(s, "Invalid arguments") {
		t.Fatalf("missing body: %v %s", isErr, s)
	}
	// A session and a requirement are work too.
	if got := alice.ok("create_work", map[string]any{"project_id": e.project, "kind": "session", "title": "Explore the caching layer", "body": "Map where we cache and why."}); !strings.HasPrefix(got, "Created session ") {
		t.Fatalf("session: %s", got)
	}
	if got := alice.ok("create_work", map[string]any{"project_id": e.project, "kind": "requirement", "title": "Export invoices as CSV", "body": "Monthly."}); !strings.HasPrefix(got, "Created requirement ") {
		t.Fatalf("requirement: %s", got)
	}
}

func TestMCPActionsSteerAnswerCancelDeny(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	alice, bob, carol := e.mcp("alice"), e.mcp("bob"), e.mcp("carol")
	act := func(c *client, kind, id, action string, extra map[string]any) (string, bool) {
		args := map[string]any{"kind": kind, "id": id, "action": action}
		for k, v := range extra {
			args[k] = v
		}
		return c.call("act_on_work", args)
	}

	// steer: alice steers bob's idle session; bob's agent gets the message.
	idle := e.thread("bob", "Bob's session")
	e.must("bob", "POST", "/api/threads/"+idle+"/runs", `{"message":"hello"}`, 202)
	e.settle(idle, "bob")
	if s, isErr := act(alice, "session", idle, "steer", nil); !isErr || !strings.Contains(s, "needs text") {
		t.Fatalf("steer without text: %v %s", isErr, s)
	}
	if s, isErr := act(alice, "session", idle, "steer", map[string]any{"text": "please add tests"}); isErr || !strings.HasPrefix(s, "Done: steer") {
		t.Fatalf("steer: %v %s", isErr, s)
	}
	e.eventually("bob's session to get the steering message", func() bool {
		_, m := e.api("bob", "GET", "/api/threads/"+idle, "")
		return strings.Contains(fmt.Sprint(m["messages"]), "please add tests")
	})
	if s, isErr := act(carol, "session", idle, "steer", map[string]any{"text": "x"}); !isErr || !strings.Contains(s, "Not allowed") {
		t.Fatalf("a viewer steers: %v %s", isErr, s)
	}
	if s, isErr := act(e.mcp("dave"), "session", idle, "steer", map[string]any{"text": "x"}); !isErr || !strings.Contains(s, "Not found") {
		t.Fatalf("an outsider steers: %v %s", isErr, s)
	}

	// answer: a session that asked a question is answered from the chat.
	asking := e.thread("alice", "Asks")
	e.must("alice", "POST", "/api/threads/"+asking+"/runs", `{"message":"ask: Which colour?","interactive":true}`, 202)
	e.eventually("a question", func() bool {
		_, m := e.api("alice", "GET", "/api/threads/"+asking, "")
		return m["pendingQuestion"] != nil
	})
	if got := alice.ok("get_work", map[string]any{"kind": "session", "id": asking}); !strings.Contains(got, "Which colour?") || !strings.Contains(got, "Can be answered from this chat") {
		t.Fatalf("get_work of a question: %s", got)
	}
	if s, isErr := act(alice, "session", asking, "answer", nil); !isErr {
		t.Fatalf("answer without text: %s", s)
	}
	if s, isErr := act(alice, "session", asking, "answer", map[string]any{"text": "blue"}); isErr || !strings.HasPrefix(s, "Done: answer") {
		t.Fatalf("answer: %v %s", isErr, s)
	}
	e.eventually("the question to be answered", func() bool {
		_, m := e.api("alice", "GET", "/api/threads/"+asking, "")
		return m["pendingQuestion"] == nil
	})

	// deny: from the chat, in every setting, even for a push.
	for _, setting := range []string{"none", "safe", "all"} {
		e.setRemote(setting)
		th := e.waiting("alice", "Deploy "+setting, "git push origin main")
		if s, isErr := act(bob, "session", th, "deny", nil); isErr || !strings.HasPrefix(s, "Done: deny") {
			t.Fatalf("deny in %s: %v %s", setting, isErr, s)
		}
		e.eventually("the denied call to clear ("+setting+")", func() bool { return e.pending(th, "alice") == nil })
	}

	// cancel: a member cancels a task; a viewer may not.
	tid := e.task("bob", "Add rate limiting to the public API", "Limit each key.", 201)["id"].(string)
	if s, isErr := act(carol, "task", tid, "cancel", nil); !isErr || !strings.Contains(s, "Not allowed") {
		t.Fatalf("a viewer cancels: %v %s", isErr, s)
	}
	if s, isErr := act(alice, "task", tid, "cancel", nil); isErr || !strings.Contains(s, "cancelled") {
		t.Fatalf("cancel: %v %s", isErr, s)
	}
	if got := alice.ok("get_work", map[string]any{"kind": "task", "id": tid}); !strings.Contains(got, "State: cancelled") {
		t.Fatalf("after cancel: %s", got)
	}
}
