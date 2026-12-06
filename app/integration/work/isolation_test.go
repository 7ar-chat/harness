package work_test

import (
	"strings"
	"testing"
)

func ids(m map[string]any) []string {
	var out []string
	for _, x := range m["items"].([]any) {
		out = append(out, x.(map[string]any)["id"].(string))
	}
	return out
}

func contains(list []string, id string) bool {
	for _, x := range list {
		if x == id {
			return true
		}
	}
	return false
}

func TestWorkIsVisibleOnlyToTheProjectAndItsOwner(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	task := e.task("bob", "Add rate limiting to the public API", "Limit each key.", 201)["id"].(string)
	shared := e.thread("bob", "Investigate flaky checkout")
	private := e.personal("alice", "Alice's private notes")
	path := "/api/work/task/" + task

	// Members and viewers read the project's work; an outsider does not know it exists.
	for _, u := range []string{"alice", "bob", "carol"} {
		if d := e.must(u, "GET", path, "", 200); d["owner"] != "bob" || d["url"] != "/p/"+e.project+"?tab=tasks&task="+task {
			t.Fatalf("%s sees %v", u, d)
		}
		list := ids(e.must(u, "GET", "/api/work?project="+e.project, "", 200))
		if !contains(list, task) || !contains(list, shared) {
			t.Fatalf("%s lists %v", u, list)
		}
	}
	e.must("dave", "GET", path, "", 404)
	e.must("dave", "GET", "/api/work/session/"+shared, "", 404)
	e.must("dave", "GET", "/api/work?project="+e.project, "", 404)
	if list := ids(e.must("dave", "GET", "/api/work", "", 200)); contains(list, task) || contains(list, shared) {
		t.Fatalf("dave lists %v", list)
	}
	// A personal session is its owner's alone — not even a teammate sees it.
	e.must("alice", "GET", "/api/work/session/"+private, "", 200)
	for _, u := range []string{"bob", "carol", "dave"} {
		e.must(u, "GET", "/api/work/session/"+private, "", 404)
		e.must(u, "POST", "/api/work/session/"+private+"/act", `{"kind":"steer","text":"hi"}`, 404)
		if list := ids(e.must(u, "GET", "/api/work", "", 200)); contains(list, private) {
			t.Fatalf("%s lists alice's private session", u)
		}
	}
	// A viewer reads but cannot act; an outsider cannot even try.
	if d := e.must("carol", "GET", path, "", 200); len(d["actions"].([]any)) != 0 {
		t.Fatalf("a viewer is offered %v", d["actions"])
	}
	e.must("carol", "POST", path+"/act", `{"kind":"cancel"}`, 403)
	e.must("dave", "POST", path+"/act", `{"kind":"cancel"}`, 404)

	// Losing membership closes the door, for the web and for the person's MCP token alike.
	bob := e.mcp("bob")
	if got := bob.ok("list_work", map[string]any{"project_id": e.project}); !strings.Contains(got, task) {
		t.Fatalf("bob before removal: %s", got)
	}
	e.must("alice", "DELETE", "/api/projects/"+e.project+"/members/bob", "", 204)
	e.must("bob", "GET", path, "", 404)
	if got := bob.ok("list_work", nil); strings.Contains(got, task) || strings.Contains(got, shared) {
		t.Fatalf("a removed member still lists project work: %s", got)
	}
	if s, isErr := bob.call("get_work", map[string]any{"kind": "task", "id": task}); !isErr || !strings.Contains(s, "Not found") {
		t.Fatalf("a removed member reads a task: %v %s", isErr, s)
	}
	// Another person's token never acts as its owner for someone else.
	if s, isErr := e.mcp("dave").call("act_on_work", map[string]any{"kind": "task", "id": task, "action": "cancel"}); !isErr || !strings.Contains(s, "Not found") {
		t.Fatalf("dave cancels: %v %s", isErr, s)
	}
	if d := e.must("alice", "GET", path, "", 200); d["state"] == "cancelled" {
		t.Fatal("the task was cancelled by an outsider")
	}
}
