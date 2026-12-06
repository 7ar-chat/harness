package work_test

import (
	"io"
	"strings"
	"testing"
)

func (e *env) audit() string {
	e.t.Helper()
	resp := e.do("alice", "GET", "/api/projects/"+e.project+"/audit", "")
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func actTool(kind, id, action, text string) func() (string, string) {
	m := map[string]any{"kind": kind, "id": id, "action": action}
	if text != "" {
		m["text"] = text
	}
	return tool("act_on_work", m)
}

func TestAssistantFromTelegramFollowsTheProjectsRemoteApprovals(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	push := e.waiting("alice", "Deploy the staging build", "git push origin staging")
	echo := e.waiting("alice", "Print a greeting", "echo hi")
	e.on("push it", actTool("session", push, "approve", ""))
	e.on("approve echo", actTool("session", echo, "approve", ""))
	e.linkTelegram("alice", 111)
	sup := e.assistant("alice")

	// In a "safe" project a push is not approved from a chat; the assistant is told to send the web link, and the
	// person is not asked to confirm what cannot be done.
	e.tg.say(111, "push it")
	e.tgWait(111, "done")
	res := e.lastTool(sup, "alice")
	if !strings.Contains(res, "NOT DONE: approve on session "+push+" must be taken in the web app (this command pushes to a branch)") || !strings.Contains(res, "/t/"+push) {
		t.Fatalf("push from Telegram: %s", res)
	}
	if e.pending(push, "alice") == nil {
		t.Fatal("the push was decided from Telegram")
	}
	for _, m := range e.tg.messages(111) {
		if m["reply_markup"] != nil && strings.Contains(m["text"].(string), "push") {
			t.Fatalf("a confirmation was asked for a refused action: %v", m)
		}
	}

	// A command that stays in the workspace may be approved from the chat, after the person confirms it there.
	e.tg.say(111, "approve echo")
	m := e.tgWait(111, "Approve the request of your session “Print a greeting” (api): it runs execute_command")
	if !strings.Contains(m["text"].(string), "echo hi") || !strings.Contains(m["text"].(string), "/t/"+echo) {
		t.Fatalf("confirmation = %v", m["text"])
	}
	kb := m["reply_markup"].(map[string]any)["inline_keyboard"].([]any)[0].([]any)
	if len(kb) != 2 || kb[0].(map[string]any)["text"] != "Confirm" {
		t.Fatalf("buttons = %v", kb)
	}
	// Nothing happens until the button is pressed.
	if e.pending(echo, "alice") == nil {
		t.Fatal("the call was approved before the person confirmed")
	}
	e.tg.press(111, kb[0].(map[string]any)["callback_data"].(string))
	e.eventually("the greeting session to be approved", func() bool { return e.pending(echo, "alice") == nil })
	e.eventually("the approval in the audit log", func() bool {
		a := e.audit()
		return strings.Contains(a, `"action":"work.approve"`) && strings.Contains(a, `"via":"telegram"`)
	})
}

func TestAssistantFromTelegramCancelledConfirmationDoesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	echo := e.waiting("alice", "Print a greeting", "echo hi")
	e.on("approve echo", actTool("session", echo, "approve", ""))
	e.linkTelegram("alice", 111)
	e.tg.say(111, "approve echo")
	m := e.tgWait(111, "Approve the request of your session")
	kb := m["reply_markup"].(map[string]any)["inline_keyboard"].([]any)[0].([]any)
	e.tg.press(111, kb[1].(map[string]any)["callback_data"].(string)) // Cancel
	e.tgWait(111, "done")
	if e.pending(echo, "alice") == nil {
		t.Fatal("a cancelled confirmation approved the call")
	}
}

func TestAssistantFromTelegramInAProjectThatSaysNone(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.setRemote("none")
	echo := e.waiting("alice", "Print a greeting", "echo hi")
	e.on("approve echo", actTool("session", echo, "approve", ""))
	e.on("deny echo", actTool("session", echo, "deny", ""))
	e.linkTelegram("alice", 111)
	sup := e.assistant("alice")

	// Not even a harmless command is approved from a chat, and nothing is asked.
	e.tg.say(111, "approve echo")
	e.tgWait(111, "done")
	if res := e.lastTool(sup, "alice"); !strings.Contains(res, "NOT DONE: approve") || !strings.Contains(res, "web-only in this project") {
		t.Fatalf("approve in a none project: %s", res)
	}
	// Denying is always possible from a chat (after the person confirms it).
	e.tg.say(111, "deny echo")
	m := e.tgWait(111, "Deny the request of your session")
	kb := m["reply_markup"].(map[string]any)["inline_keyboard"].([]any)[0].([]any)
	e.tg.press(111, kb[0].(map[string]any)["callback_data"].(string))
	e.eventually("the call to be denied", func() bool { return e.pending(echo, "alice") == nil })
}

func TestAssistantFromSlackActsFromSlackAndConfirmsWithButtons(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	echo := e.waiting("alice", "Print a greeting", "echo hi")
	push := e.waiting("alice", "Publish the release branch", "git push origin release")
	e.on("approve echo", actTool("session", echo, "approve", ""))
	e.on("approve push", actTool("session", push, "approve", ""))
	e.linkSlack("alice", "U1")
	sup := e.assistant("alice")

	e.slackDM("U1", "approve echo")
	post := e.skWait("Approve the request of your session “Print a greeting” (api)")
	b, _ := mustJSON(post["blocks"])
	if !strings.Contains(b, `"text":"Confirm"`) || !strings.Contains(b, `"text":"Cancel"`) {
		t.Fatalf("blocks = %s", b)
	}
	if e.pending(echo, "alice") == nil {
		t.Fatal("approved before the button")
	}
	// Someone else's press does nothing: the buttons belong to the person they were sent to.
	e.slackPress(post, "UOTHER", "Confirm")
	e.skWait("Not allowed")
	if e.pending(echo, "alice") == nil {
		t.Fatal("another Slack user confirmed alice's approval")
	}
	e.slackPress(post, "U1", "Confirm")
	e.eventually("the session to be approved", func() bool { return e.pending(echo, "alice") == nil })
	// The audit entry is written just after the approval takes effect.
	e.eventually("the approval in the audit log", func() bool { return strings.Contains(e.audit(), `"via":"slack"`) })

	// The push is refused from Slack as well.
	e.slackDM("U1", "approve push")
	e.eventually("the assistant's answer", func() bool { return strings.Contains(e.lastToolOr(sup, "alice"), "pushes to a branch") })
	if e.pending(push, "alice") == nil {
		t.Fatal("the push was approved from Slack")
	}
}

func (e *env) lastToolOr(th, user string) string {
	_, m := e.api(user, "GET", "/api/threads/"+th, "")
	msgs, _ := m["messages"].([]any)
	for i := len(msgs) - 1; i >= 0; i-- {
		if mm := msgs[i].(map[string]any); mm["role"] == "tool" {
			return mm["content"].(string)
		}
	}
	return ""
}

func TestAssistantConfirmsActingOnOthersWorkButNotReadsOrItsOwnSteer(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	mine, bobs := e.thread("alice", "Alice's investigation"), e.thread("bob", "Bob's refactoring")
	e.on("steer mine", actTool("session", mine, "steer", "keep going"))
	e.on("steer bob", actTool("session", bobs, "steer", "add tests"))
	e.on("read it", tool("get_work", map[string]any{"kind": "session", "id": bobs}))
	e.on("check it", tool("check_work", map[string]any{"project_id": e.project, "title": "Rotate the TLS certificates", "body": "They expire in May."}))
	e.on("list it", tool("list_work", map[string]any{}))

	// Reads, a check and steering one's own work run at once.
	for _, msg := range []string{"read it", "check it", "list it", "steer mine"} {
		th := e.ask("alice", msg)
		if e.pending(th, "alice") != nil {
			t.Fatalf("%q waited for a confirmation", msg)
		}
	}
	sup := e.assistant("alice")
	if res := e.lastTool(sup, "alice"); !strings.Contains(res, "Done: steer on session "+mine) {
		t.Fatalf("own steer: %s", res)
	}

	// Steering bob's session waits for alice's yes; "always" is not honoured: the next one asks again.
	e.ask("alice", "steer bob")
	p := e.pending(sup, "alice")
	if p == nil || p["toolName"] != "act_on_work" {
		t.Fatalf("steering bob's work did not wait: %v", p)
	}
	e.resume(sup, "alice", "approve", true)
	if res := e.lastTool(sup, "alice"); !strings.Contains(res, "Done: steer on session "+bobs) {
		t.Fatalf("after the confirmation: %s", res)
	}
	e.ask("alice", "steer bob again")
	if e.pending(sup, "alice") == nil {
		t.Fatal("an \"always\" confirmation was honoured")
	}
	// Denied: nothing happens to bob's session.
	e.resume(sup, "alice", "deny", false)
	n := 0
	_, m := e.api("bob", "GET", "/api/threads/"+bobs, "")
	for _, msg := range m["messages"].([]any) {
		if strings.Contains(msg.(map[string]any)["content"].(string), "add tests") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("bob's session got %d steers, want the one confirmed", n)
	}
}

func TestAssistantCreatesWorkOnlyThroughTheCheck(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	existing := e.thread("bob", "Add dark mode to the settings page")
	e.must("bob", "POST", "/api/threads/"+existing+"/runs", `{"message":"Users want a dark theme for the settings page."}`, 202)
	e.settle(existing, "bob")
	const title, body = "Add dark mode to settings page", "A dark theme for the settings page."
	draft := func(ack string) func() (string, string) {
		m := map[string]any{"project_id": e.project, "kind": "session", "title": title, "body": body}
		if ack != "" {
			m["acknowledged"] = ack
		}
		return tool("create_work", m)
	}
	e.on("start dark mode", draft(""))

	// The duplicate is not created: the result lists it, with a token.
	th := e.ask("alice", "start dark mode")
	if e.pending(th, "alice") != nil {
		t.Fatal("a refused creation asked for a confirmation")
	}
	res := e.lastTool(th, "alice")
	if !strings.Contains(res, "NOT CREATED") || !strings.Contains(res, existing) {
		t.Fatalf("check: %s", res)
	}
	token := strings.TrimSpace(res[strings.LastIndex(res, "\n"):])

	// A forged acknowledgement is confirmed by the person and still refused by the server.
	e.on("start forged", draft("forged"))
	e.ask("alice", "start forged")
	if p := e.pending(th, "alice"); p == nil || p["toolName"] != "create_work" {
		t.Fatalf("creating despite related work was not confirmed: %v", p)
	}
	e.resume(th, "alice", "approve", false)
	if res := e.lastTool(th, "alice"); !strings.Contains(res, "NOT CREATED") {
		t.Fatalf("forged acknowledgement: %s", res)
	}
	// The real token, once the person said yes, creates it.
	e.on("start anyway", draft(token))
	e.ask("alice", "start anyway")
	if e.pending(th, "alice") == nil {
		t.Fatal("an acknowledged creation was not confirmed by the person")
	}
	e.resume(th, "alice", "approve", false)
	if res := e.lastTool(th, "alice"); !strings.HasPrefix(res, "Created session ") {
		t.Fatalf("acknowledged: %s", res)
	}
	// Clear work is started on the person's button (not a typed "yes"), and only after it.
	e.on("start certs", tool("create_work", map[string]any{"project_id": e.project, "kind": "session", "title": "Rotate the TLS certificates of the gateway", "body": "They expire in May."}))
	e.ask("alice", "start certs")
	if e.pending(th, "alice") == nil {
		t.Fatal("clear work was started without the person's confirmation")
	}
	e.resume(th, "alice", "approve", false)
	if res := e.lastTool(th, "alice"); !strings.HasPrefix(res, "Created session ") {
		t.Fatalf("clear create: %s", res)
	}
}

func TestAssistantOfOnePersonNeverActsForAnother(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	secret := e.personal("alice", "Alice private plan")
	e.on("read it", tool("get_work", map[string]any{"kind": "session", "id": secret}))
	e.on("steer it", actTool("session", secret, "steer", "hi"))
	e.linkTelegram("bob", 333)
	for _, msg := range []string{"read it", "steer it"} {
		th := e.ask("bob", msg)
		if res := e.lastTool(th, "bob"); !strings.Contains(res, "Not found") {
			t.Fatalf("%s: bob's assistant reached alice's session: %s", msg, res)
		}
	}
	// Bob cannot read alice's assistant thread either.
	e.must("bob", "GET", "/api/threads/"+e.assistant("alice"), "", 404)
}
