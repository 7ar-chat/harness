package work_test

import (
	"context"
	"strings"
	"testing"

	"github.com/7ar-chat/harness/core/factory"
)

func (e *env) taskList() []factory.Task {
	e.t.Helper()
	ts, err := e.factory.Tasks.List(context.Background(), factory.Filter{ProjectID: e.project, Limit: 50})
	if err != nil {
		e.t.Fatal(err)
	}
	return ts
}

// A chat can ask for a supervised task: the policy reaches the task, and anything else than sandboxed or supervised
// is refused.
func TestCreateWorkPolicyReachesTheTask(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	alice := e.mcp("alice")
	draft := func(title, policy string) map[string]any {
		m := map[string]any{"project_id": e.project, "kind": "task", "title": title, "body": "Run echo hi in the sandbox and report."}
		if policy != "" {
			m["policy"] = policy
		}
		return m
	}
	if got := alice.ok("create_work", draft("TG-TEST supervised echo", "supervised")); !strings.HasPrefix(got, "Created task ") {
		t.Fatalf("supervised: %s", got)
	}
	if got := alice.ok("create_work", draft("TG-TEST plain echo of another thing entirely", "")); !strings.HasPrefix(got, "Created task ") {
		t.Fatalf("default: %s", got)
	}
	if _, isErr := alice.call("create_work", draft("TG-TEST autonomous echo", "autonomous")); !isErr {
		t.Fatal("a chat could ask for the autonomous policy")
	}
	policies := map[string]string{}
	for _, tk := range e.taskList() {
		policies[tk.Title] = tk.Policy
	}
	if policies["TG-TEST supervised echo"] != "supervised" {
		t.Fatalf("policies = %v", policies)
	}
	if p := policies["TG-TEST plain echo of another thing entirely"]; p == "supervised" {
		t.Fatalf("the default task was supervised: %v", policies)
	}
}

// The assistant starts clear work from Telegram on a button, and says what the task will do about approvals.
func TestTelegramCreationIsConfirmedWithButtonsAndSaysWhatItDoesAboutApprovals(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.linkTelegram("alice", 111)
	e.on("start echo", tool("create_work", map[string]any{"project_id": e.project, "kind": "task", "title": "Echo a greeting",
		"body": "Run echo hi in the sandbox.", "policy": "supervised"}))
	e.on("start plain", tool("create_work", map[string]any{"project_id": e.project, "kind": "task", "title": "Print the date",
		"body": "Print the date and report it."}))
	sup := e.assistant("alice")

	e.tg.say(111, "start echo")
	m := e.tgWait(111, "Start “Echo a greeting” in api?")
	if !strings.Contains(m["text"].(string), "will wait for your approval") {
		t.Fatalf("supervised confirmation = %v", m["text"])
	}
	kb := m["reply_markup"].(map[string]any)["inline_keyboard"].([]any)[0].([]any)
	if len(kb) != 2 || kb[0].(map[string]any)["text"] != "Confirm" {
		t.Fatalf("buttons = %v", kb)
	}
	if n := len(e.taskList()); n != 0 {
		t.Fatalf("%d tasks before the button", n)
	}
	e.tg.press(111, kb[0].(map[string]any)["callback_data"].(string))
	e.eventually("the task to be created", func() bool {
		return len(e.taskList()) == 1
	})

	e.tg.say(111, "start plain")
	m = e.tgWait(111, "Start “Print the date” in api?")
	if !strings.Contains(m["text"].(string), "will not ask before each command") {
		t.Fatalf("sandboxed confirmation = %v", m["text"])
	}
	_ = sup
}

// Cancelling a task says where it is first.
func TestTelegramCancelConfirmationShowsTheTasksState(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.linkTelegram("alice", 111)
	tk := e.task("alice", "Fix the flaky test", "Make the flaky test stable.", 201)
	id := tk["id"].(string)
	e.on("cancel it", actTool("task", id, "cancel", ""))
	e.assistant("alice")
	e.tg.say(111, "cancel it")
	m := e.tgWait(111, "Cancel your task “Fix the flaky test”")
	if !strings.Contains(m["text"].(string), "\nNow: ") || !strings.Contains(m["text"].(string), "/") {
		t.Fatalf("cancel confirmation = %v", m["text"])
	}
}
