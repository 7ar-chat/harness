package work_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"
)

// Many creators submit the same draft at once: the check must see the earlier one, so only one is created.
func TestConcurrentCreateOfTheSameWorkMakesOne(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var wg sync.WaitGroup
	codes := make([]int, 8)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			user := []string{"alice", "bob"}[i%2]
			codes[i], _ = e.api(user, "POST", "/api/work", e.draft("Add dark mode to the settings page", "Users want a dark theme for the settings page."))
		}()
	}
	wg.Wait()
	created := 0
	for _, c := range codes {
		switch c {
		case 201:
			created++
		case 409:
		default:
			t.Fatalf("unexpected status %v", codes)
		}
	}
	if created != 1 {
		t.Fatalf("created %d tasks from the same draft at once (statuses %v), want 1", created, codes)
	}
}

// Unicode, huge and odd inputs never crash the check or the create.
func TestOddTitlesAndBodies(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	cases := map[string]string{
		"emoji":    "🚀 Ship the 日本語 ドキュメント",
		"arabic":   "إضافة الوضع الداكن إلى الإعدادات",
		"rtl+nul":  "title\x00with nul",
		"newlines": "line one\n\nline two\r\n",
		"quotes":   `"; DROP TABLE tasks; --`,
		"long":     strings.Repeat("word ", 4000),
	}
	for name, title := range cases {
		code, m := e.api("alice", "POST", "/api/work/check", e.draft(title, "some body text for it"))
		if code != 200 && code != 400 {
			t.Errorf("check %s: %d %v", name, code, m)
		}
		code, m = e.api("alice", "POST", "/api/work", e.draft(title, "some body text for it"))
		if code >= 500 {
			t.Errorf("create %s: %d %v", name, code, m)
		}
	}
	// the same arabic/japanese title twice is a duplicate, not two tasks
	code, _ := e.api("bob", "POST", "/api/work", e.draft("إضافة الوضع الداكن إلى الإعدادات", "some body text for it"))
	if code != 409 {
		t.Errorf("repeating a non-latin title: %d, want 409", code)
	}
}

// List paging: limit bounds, negative and huge limits.
func TestListLimits(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for i := range 5 {
		e.task("alice", []string{"Rotate the TLS certificates", "Upgrade the postgres cluster", "Translate onboarding emails", "Compress uploaded avatars", "Audit the billing webhook"}[i], fmt.Sprintf("completely separate subject %d", i), 201)
	}
	c := e.mcp("alice")
	for lim, bad := range map[int]bool{-1: true, 0: true, 1: false, 3: false, 200: false, 1000000: true} {
		if s, isErr := c.call("list_work", map[string]any{"limit": lim}); isErr != bad {
			t.Errorf("limit %d: error=%v, want %v: %s", lim, isErr, bad, s)
		}
	}
	s, isErr := c.call("list_work", map[string]any{"limit": 2})
	if isErr || strings.Count(s, "task") < 1 {
		t.Errorf("limit 2: %v %s", isErr, s)
	}
}

// A steer from a chat has a bound, and a pile of concurrent decisions on one waiting call is decided once.
func TestConcurrentDecisionsOnOneCall(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.setRemote("all")
	th := e.waiting("alice", "Concurrent", "echo hi")
	c := e.mcp("alice")
	var wg sync.WaitGroup
	results := make([]string, 6)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			action := []string{"approve", "deny"}[i%2]
			s, _ := c.call("act_on_work", map[string]any{"kind": "session", "id": th, "action": action})
			results[i] = s
		}()
	}
	wg.Wait()
	done := 0
	for _, r := range results {
		if strings.HasPrefix(r, "Done:") {
			done++
		}
		if strings.Contains(strings.ToLower(r), "panic") || strings.Contains(r, "internal") {
			t.Errorf("internal error: %s", r)
		}
	}
	if done != 1 {
		t.Fatalf("%d of 6 concurrent decisions on one call reported Done (want exactly 1): %q", done, results)
	}
}

// Work whose project is gone, and ids that are not ids.
func TestWorkOfAGoneProjectAndOddIDs(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.mcp("alice")
	for _, id := range []string{"../../etc/passwd", strings.Repeat("x", 5000), "日本語", "a/b%00"} {
		for _, kind := range []string{"task", "session", "requirement", "run"} {
			if s, isErr := c.call("get_work", map[string]any{"kind": kind, "id": id}); !isErr || strings.Contains(strings.ToLower(s), "panic") {
				t.Errorf("get_work %s %q: err=%v %.100s", kind, id, isErr, s)
			}
		}
	}
	tid := e.task("alice", "Doomed task", "A task in a project that is deleted.", 201)["id"].(string)
	if code, m := e.api("alice", "DELETE", "/api/projects/"+e.project, ""); code >= 300 {
		t.Skipf("projects cannot be deleted here: %d %v", code, m)
	}
	for _, call := range []struct {
		name string
		args map[string]any
	}{
		{"get_work", map[string]any{"kind": "task", "id": tid}},
		{"list_work", map[string]any{"projectId": e.project}},
		{"check_work", map[string]any{"projectId": e.project, "title": "x y z", "body": "q"}},
		{"create_work", map[string]any{"projectId": e.project, "title": "x y z", "body": "q"}},
		{"act_on_work", map[string]any{"kind": "task", "id": tid, "action": "cancel"}},
	} {
		s, isErr := c.call(call.name, call.args)
		if !isErr || strings.Contains(strings.ToLower(s), "internal") || strings.Contains(strings.ToLower(s), "panic") {
			t.Errorf("%s after the project is gone: err=%v %.200s", call.name, isErr, s)
		}
	}
	if s, isErr := c.call("list_work", nil); isErr {
		t.Errorf("list_work over all projects after one is gone: %s", s)
	}
	if s, isErr := c.call("whats_waiting", nil); isErr {
		t.Errorf("whats_waiting after a project is gone: %s", s)
	}
}

// Hostile request bodies to /mcp and the work API answer with a 4xx, never a 5xx or a hang.
func TestHostileBodies(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	secret := e.token("alice")
	mcpPost := func(body string) int {
		resp := e.do("", "POST", "/mcp", body, "Authorization", "Bearer "+secret, "Accept", "application/json, text/event-stream")
		return resp.StatusCode
	}
	for name, body := range map[string]string{
		"empty":      "",
		"not json":   "{{{",
		"array":      "[1,2,3]",
		"huge":       `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"pad":"` + strings.Repeat("a", 2<<20) + `"}}`,
		"unknown":    `{"jsonrpc":"2.0","id":1,"method":"nope","params":{}}`,
		"bad params": `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_work","arguments":"x"}}`,
		"no tool":    `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"drop_everything","arguments":{}}}`,
	} {
		if code := mcpPost(body); code >= 500 {
			t.Errorf("mcp %s: %d", name, code)
		}
	}
	for name, body := range map[string]string{
		"empty": "", "array": "[]", "huge": `{"projectId":"` + e.project + `","title":"` + strings.Repeat("a", 3<<20) + `"}`,
		"wrong types": `{"projectId":5,"title":[],"body":{}}`, "null": "null",
	} {
		for _, path := range []string{"/api/work", "/api/work/check"} {
			if code, _ := e.api("alice", "POST", path, body); code >= 500 {
				t.Errorf("%s %s: %d", path, name, code)
			}
		}
	}
	if code := e.mcpStatus("Bearer " + secret); code != 200 {
		t.Errorf("the endpoint no longer answers after hostile bodies: %d", code)
	}
}

// The web's own task route is serialized too (it checks and creates in two steps).
func TestConcurrentWebTasksOfTheSameWorkMakeOne(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var wg sync.WaitGroup
	codes := make([]int, 8)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i], _ = e.api([]string{"alice", "bob"}[i%2], "POST", "/api/projects/"+e.project+"/tasks",
				`{"title":"Translate the onboarding emails","spec":"Translate every onboarding email into Spanish and German."}`)
		}()
	}
	wg.Wait()
	created := 0
	for _, c := range codes {
		if c == 201 {
			created++
		} else if c != 409 {
			t.Fatalf("statuses %v", codes)
		}
	}
	if created != 1 {
		t.Fatalf("created %d tasks (statuses %v), want 1", created, codes)
	}
}
