package product

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/7ar-chat/harness/ai"
	"github.com/7ar-chat/harness/ai/llm/llmtest"
	"github.com/7ar-chat/harness/app/product/mcpserver"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/work"
)

// asstEnv is a team server with the assistant, Telegram and Slack: alice owns "api", bob is a member. Its model plays
// the assistant (it has list_work), which makes the tool call its script gives for the person's latest message, once,
// and the project sessions, which run the command their user asked for ("run: <command>").
type asstEnv struct {
	*rig
	tm      *cnFaultTeam
	sv      *Supervisor
	tg      *cnTG
	sk      *fakeSlack
	project string

	mu     sync.Mutex
	calls  int                                   // tool calls made (their ids are unique in a thread)
	script map[string]func() (tool, args string) // phrase in the person's message → the call
	seen   []asstCall                            // what each assistant model call was offered
}

type asstCall struct {
	said   string
	tools  []string
	system string
}

func newAsstEnv(t *testing.T) *asstEnv {
	t.Helper()
	e := &asstEnv{tm: newCnFaultTeam(), tg: newCnTG(t), sk: newFakeSlack(t), script: map[string]func() (string, string){}}
	cnUsers(t, e.tm, "alice", "bob")
	e.sv = NewSupervisor(e.tm)
	e.rig = newRig(t, rigOpts{team: true, model: e.model(), sup: e.sv, prod: Options{Team: e.tm, SecretKey: cnKey,
		Telegram: &Telegram{Token: cnTGToken, Username: "harness_bot", API: e.tg.srv.URL, PollSeconds: 1},
		Slack:    &Slack{Token: skToken, SigningSecret: skSecret, API: e.sk.srv.URL}}})
	e.project = e.json("POST", "/api/projects", "alice", `{"name":"api"}`, 201)["id"].(string)
	e.json("PUT", "/api/projects/"+e.project+"/members/bob", "alice", `{"role":"member"}`, 204)
	return e
}

func (e *asstEnv) on(phrase string, call func() (string, string)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.script[phrase] = call
}

func (e *asstEnv) model() *llmtest.Model {
	return llmtest.NewFunc(func(c llmtest.Call) llmtest.Turn {
		if len(c.Tools) == 0 {
			return llmtest.Turn{Chunks: llmtest.Text("A title")}
		}
		var names []string
		assistant := false
		for _, tl := range c.Tools {
			n := toolName(tl)
			names = append(names, n)
			assistant = assistant || n == "list_work"
		}
		said, system := "", ""
		for i := len(c.Messages) - 1; i >= 0; i-- {
			if c.Messages[i].Role == ai.RoleUser && said == "" {
				said = c.Messages[i].Content
			}
			if c.Messages[i].Role == ai.RoleSystem {
				system += c.Messages[i].Content
			}
		}
		last := c.Messages[len(c.Messages)-1]
		if assistant {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.seen = append(e.seen, asstCall{said: said, tools: names, system: system})
			if last.Role == ai.RoleTool {
				return llmtest.Turn{Chunks: llmtest.Text("done")}
			}
			for phrase, call := range e.script {
				if strings.Contains(said, phrase) {
					tool, args := call()
					e.calls++
					id := fmt.Sprintf("c%d", e.calls)
					return llmtest.Turn{Chunks: []*ai.Message{llmtest.Finish(llmtest.ToolCall(0, id, tool, args), "tool_calls")}}
				}
			}
			return llmtest.Turn{Chunks: llmtest.Text("ack")}
		}
		if last.Role == ai.RoleTool {
			return llmtest.Turn{Chunks: llmtest.Text("done")}
		}
		if cmd, ok := strings.CutPrefix(said, "run: "); ok {
			args, _ := json.Marshal(map[string]string{"command": cmd})
			return llmtest.Turn{Chunks: []*ai.Message{llmtest.Finish(llmtest.ToolCall(0, "e1", "execute_command", string(args)), "tool_calls")}}
		}
		return llmtest.Turn{Chunks: llmtest.Text("done")}
	})
}

// thread creates a project session as user.
func (e *asstEnv) thread(user, title string) string {
	e.t.Helper()
	return e.json("POST", "/api/threads", user, `{"projectId":"`+e.project+`","title":`+jsonQuote(title)+`}`, 201)["id"].(string)
}

// waiting starts a session of alice's that ends waiting for the approval of command.
func (e *asstEnv) waiting(title, command string) string {
	e.t.Helper()
	th := e.thread("alice", title)
	run := e.json("POST", "/api/threads/"+th+"/runs", "alice", `{"message":`+jsonQuote("run: "+command)+`,"interactive":true}`, 202)["id"].(string)
	finished(e.t, e.stream(run, "alice"))
	e.waitIdle(th, "alice")
	if e.json("GET", "/api/threads/"+th, "alice", "", 200)["pendingApproval"] == nil {
		e.t.Fatalf("%s does not wait for an approval", title)
	}
	return th
}

// ask runs a message of user on their assistant thread from the web and returns the run's outcome type.
func (e *asstEnv) ask(user, msg string) (outcome string, sup string) {
	e.t.Helper()
	sup = supervisorThread(e.rig, user)
	out := finished(e.t, e.stream(e.startRun(user, sup, msg), user))
	o, _ := out["outcome"].(map[string]any)
	s, _ := o["type"].(string)
	e.waitIdle(sup, user)
	return s, sup
}

func (e *asstEnv) pendingApproval(thread, user string) map[string]any {
	e.t.Helper()
	p, _ := e.json("GET", "/api/threads/"+thread, user, "", 200)["pendingApproval"].(map[string]any)
	return p
}

func (e *asstEnv) waitFor(what string, cond func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			e.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func act(kind work.Kind, id, action, text string) func() (string, string) {
	return func() (string, string) {
		m := map[string]any{"kind": kind, "id": id, "action": action}
		if text != "" {
			m["text"] = text
		}
		b, _ := json.Marshal(m)
		return "act_on_work", string(b)
	}
}

func TestAssistantConfirmsActingOnOthersWorkButNotReadsOrItsOwnSteer(t *testing.T) {
	e := newAsstEnv(t)
	mine, bobs := e.thread("alice", "Mine"), e.thread("bob", "Bob's")
	e.on("steer mine", act(work.KindSession, mine, "steer", "keep going"))
	e.on("steer bob", act(work.KindSession, bobs, "steer", "add tests"))
	e.on("read it", func() (string, string) { return "get_work", `{"kind":"session","id":"` + bobs + `"}` })
	e.on("check it", func() (string, string) {
		return "check_work", `{"project_id":"` + e.project + `","title":"Rotate the TLS certificates","body":"They expire in May."}`
	})
	e.on("cancel bob", act(work.KindSession, bobs, "cancel", ""))

	// Reads, a check and steering one's own work run at once.
	for _, msg := range []string{"read it", "check it", "steer mine"} {
		if out, sup := e.ask("alice", msg); out != "success" || e.pendingApproval(sup, "alice") != nil {
			t.Fatalf("%q waited for a confirmation (%s)", msg, out)
		}
	}
	if res := lastToolResult(t, e.rig, supervisorThread(e.rig, "alice"), "alice"); !strings.Contains(res, "Done: steer on session "+mine) {
		t.Fatalf("own steer: %s", res)
	}

	// Steering bob's session waits for alice's yes; "always" is not honoured: the next one asks again.
	out, sup := e.ask("alice", "steer bob")
	p := e.pendingApproval(sup, "alice")
	if out != "interrupt" || p == nil || p["toolName"] != "act_on_work" {
		t.Fatalf("steering bob's work: %s, pending %v", out, p)
	}
	resumed := e.json("POST", "/api/threads/"+sup+"/resume", "alice", `{"interruptId":"`+p["id"].(string)+`","decision":"approve","always":true}`, 202)
	finished(t, e.stream(resumed["id"].(string), "alice"))
	e.waitIdle(sup, "alice")
	if res := lastToolResult(t, e.rig, sup, "alice"); !strings.Contains(res, "Done: steer on session "+bobs) {
		t.Fatalf("after the confirmation: %s", res)
	}
	if out, _ := e.ask("alice", "steer bob again"); out != "interrupt" {
		t.Fatalf("an \"always\" confirmation was honoured: %s", out)
	}
	// Denied: nothing happens to bob's session.
	p = e.pendingApproval(sup, "alice")
	resumed = e.json("POST", "/api/threads/"+sup+"/resume", "alice", `{"interruptId":"`+p["id"].(string)+`","decision":"deny"}`, 202)
	finished(t, e.stream(resumed["id"].(string), "alice"))
	e.waitIdle(sup, "alice")
	n := 0
	for _, m := range e.json("GET", "/api/threads/"+bobs, "bob", "", 200)["messages"].([]any) {
		if strings.Contains(m.(map[string]any)["content"].(string), "add tests") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("bob's session got %d steers, want the one confirmed", n)
	}
}

func TestAssistantFromTelegramFollowsTheProjectsRemoteApprovals(t *testing.T) {
	e := newAsstEnv(t)
	push := e.waiting("Deploy", "git push origin main")
	echo := e.waiting("Echo", "echo hi")
	e.on("push it", act(work.KindSession, push, "approve", ""))
	e.on("approve echo", act(work.KindSession, echo, "approve", ""))
	code := e.json("POST", "/api/connectors/telegram/link", "alice", `{}`, 200)["code"].(string)
	e.tg.say(111, "/start "+code)
	e.tg.waitSent(t, 111, "Linked")
	sup := supervisorThread(e.rig, "alice")

	// The run started from Telegram acts from Telegram: in a "safe" project a push is not approved from a chat, and the
	// assistant gets the web link instead (no confirmation is asked for what cannot be done).
	e.tg.say(111, "push it")
	e.tg.waitSent(t, 111, "done")
	if ch := e.sv.s.assistantChannel(e.ctx, sup); ch != work.ChannelTelegram {
		t.Fatalf("channel = %s", ch)
	}
	res := lastToolResult(t, e.rig, sup, "alice")
	if !strings.Contains(res, "NOT DONE: approve on session "+push+" must be taken in the web app (this command pushes to a branch)") || !strings.Contains(res, "/t/"+push) {
		t.Fatalf("push from Telegram: %s", res)
	}
	if e.pendingApproval(push, "alice") == nil || e.tg.count("editMessageReplyMarkup") != 0 {
		t.Fatal("the push was decided")
	}
	for _, m := range e.tg.callsOf("sendMessage") {
		if m["reply_markup"] != nil {
			t.Fatalf("a confirmation was asked for a refused action: %v", m)
		}
	}

	// A command that stays in the workspace may be approved from the chat, after the person confirms it there.
	e.tg.say(111, "approve echo")
	m := e.tg.waitSent(t, 111, "Approve the request of your session “Echo” (api): it runs execute_command")
	if !strings.Contains(m["text"].(string), "echo hi") || !strings.Contains(m["text"].(string), "/t/"+echo) {
		t.Fatalf("confirmation = %v", m["text"])
	}
	kb := m["reply_markup"].(map[string]any)["inline_keyboard"].([]any)[0].([]any)
	if len(kb) != 2 || kb[0].(map[string]any)["text"] != "Confirm" {
		t.Fatalf("buttons = %v", kb)
	}
	e.tg.press(111, kb[0].(map[string]any)["callback_data"].(string))
	e.waitFor("the echo session to be approved", func() bool { return e.pendingApproval(echo, "alice") == nil })
	if body := rawBody(e.do("GET", "/api/projects/"+e.project+"/audit", "alice", "").Body); !strings.Contains(body, `"action":"work.approve"`) || !strings.Contains(body, `"via":"telegram"`) {
		t.Fatalf("audit = %s", body)
	}
}

func TestAssistantFromSlackActsFromSlackAndConfirmsWithButtons(t *testing.T) {
	e := newAsstEnv(t)
	echo := e.waiting("Echo", "echo hi")
	e.on("approve echo", act(work.KindSession, echo, "approve", ""))
	if err := e.tm.SetConnector(e.ctx, store.Connector{Login: "alice", Kind: connectorSlack, Account: "U1"}); err != nil {
		t.Fatal(err)
	}
	sup := supervisorThread(e.rig, "alice")
	if _, err := e.sv.s.sk.toAssistant(e.ctx, "alice", "approve echo", slackDest{channel: "D1"}); err != nil {
		t.Fatal(err)
	}
	post := e.sk.waitPost(t, "Approve the request of your session “Echo” (api)")
	blocks, _ := json.Marshal(post["blocks"])
	if !strings.Contains(string(blocks), `"text":"Confirm"`) || !strings.Contains(string(blocks), `"text":"Cancel"`) {
		t.Fatalf("blocks = %s", blocks)
	}
	if ch := e.sv.s.assistantChannel(e.ctx, sup); ch != work.ChannelSlack {
		t.Fatalf("channel = %s", ch)
	}
	var value string
	var b struct {
		Elements []struct {
			Text  map[string]any `json:"text"`
			Value string         `json:"value"`
		} `json:"elements"`
	}
	for _, raw := range post["blocks"].([]any) {
		bb, _ := json.Marshal(raw)
		if json.Unmarshal(bb, &b) == nil && len(b.Elements) > 0 {
			value = b.Elements[0].Value
		}
	}
	e.sv.s.sk.handleButton(e.ctx, value, "U1", "U1", "1.1")
	e.waitFor("the echo session to be approved", func() bool { return e.pendingApproval(echo, "alice") == nil })
	if body := rawBody(e.do("GET", "/api/projects/"+e.project+"/audit", "alice", "").Body); !strings.Contains(body, `"via":"slack"`) {
		t.Fatalf("audit = %s", body)
	}

	// The web page and the watcher's batches act as the assistant.
	e.ask("alice", "hello from the web")
	if ch := e.sv.s.assistantChannel(e.ctx, sup); ch != work.ChannelAssistant {
		t.Fatalf("web channel = %s", ch)
	}
	actor, ok := e.sv.assistantActor(e.ctx, tmRunContext(sup, "alice"))
	if !ok || actor != (work.Actor{Login: "alice", Channel: work.ChannelAssistant, Assistant: true}) {
		t.Fatalf("actor = %+v %v", actor, ok)
	}
	if _, ok := e.sv.assistantActor(e.ctx, tmRunContext(echo, "alice")); ok {
		t.Fatal("an ordinary session acts as the assistant")
	}
}

func TestAssistantCreatesWorkOnlyThroughTheCheck(t *testing.T) {
	e := newAsstEnv(t)
	existing := e.thread("bob", "Add dark mode to the settings page")
	finished(t, e.stream(e.startRun("bob", existing, "Users want a dark theme for the settings page."), "bob"))
	draft := func(title, body, ack string) func() (string, string) {
		return func() (string, string) {
			m := map[string]any{"project_id": e.project, "kind": "session", "title": title, "body": body}
			if ack != "" {
				m["acknowledged"] = ack
			}
			b, _ := json.Marshal(m)
			return "create_work", string(b)
		}
	}
	const title, body = "Add dark mode to settings page", "A dark theme for the settings page."
	e.on("start dark mode", draft(title, body, ""))

	// The duplicate is not created: the result lists it with a token.
	if out, _ := e.ask("alice", "start dark mode"); out != "success" {
		t.Fatalf("outcome %s", out)
	}
	sup := supervisorThread(e.rig, "alice")
	res := lastToolResult(t, e.rig, sup, "alice")
	if !strings.Contains(res, "NOT CREATED") || !strings.Contains(res, existing) {
		t.Fatalf("check: %s", res)
	}
	token := strings.TrimSpace(res[strings.LastIndex(res, "\n"):])

	// A forged acknowledgement is confirmed by the person, and still refused by the server.
	e.on("start forged", draft(title, body, "forged"))
	resolve := func(msg string) string {
		out, _ := e.ask("alice", msg)
		p := e.pendingApproval(sup, "alice")
		if out != "interrupt" || p == nil || p["toolName"] != "create_work" {
			t.Fatalf("%q: creating despite related work was not confirmed (%s)", msg, out)
		}
		r := e.json("POST", "/api/threads/"+sup+"/resume", "alice", `{"interruptId":"`+p["id"].(string)+`","decision":"approve"}`, 202)
		finished(t, e.stream(r["id"].(string), "alice"))
		e.waitIdle(sup, "alice")
		return lastToolResult(t, e.rig, sup, "alice")
	}
	if res := resolve("start forged"); !strings.Contains(res, "NOT CREATED") {
		t.Fatalf("forged acknowledgement: %s", res)
	}
	// The real token, once the person said yes, creates it.
	e.on("start anyway", draft(title, body, token))
	if res := resolve("start anyway"); !strings.HasPrefix(res, "Created session ") {
		t.Fatalf("acknowledged: %s", res)
	}
	// Clear work is started on the person's button: not before it, and not by a typed "yes".
	e.on("start certs", draft("Rotate the TLS certificates of the gateway", "They expire in May.", ""))
	if res := resolve("start certs"); !strings.HasPrefix(res, "Created session ") {
		t.Fatalf("clear create: %s", res)
	}
}

func TestWatcherBatchStartsAnAssistantRunOnTheWorkTools(t *testing.T) {
	e := newAsstEnv(t)
	if err := e.tm.SetUserPrefs(e.ctx, "alice", map[string]any{"supervisor": map[string]any{"watch": true, "stuckMinutes": 1}}); err != nil {
		t.Fatal(err)
	}
	th := e.thread("bob", "Broken build")
	e.sv.onEvent(e.ctx, FeedEvent{Type: "run.finished", Status: "failed", ProjectID: e.project, ThreadID: th, RunID: "r1", owner: "bob"})
	sup := supervisorThread(e.rig, "alice")
	e.sv.flush(e.ctx)
	e.waitFor("the watcher's run", func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		for _, c := range e.seen {
			if strings.HasPrefix(c.said, "[watcher]") {
				return true
			}
		}
		return false
	})
	e.waitIdle(sup, "alice")
	var want []string
	for _, tl := range mcpserver.Tools() {
		want = append(want, tl.Name)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, c := range e.seen {
		if !strings.HasPrefix(c.said, "[watcher]") {
			continue
		}
		if !strings.Contains(c.said, "Broken build") {
			t.Fatalf("batch = %q", c.said)
		}
		for _, w := range want {
			if !strings.Contains(","+strings.Join(c.tools, ",")+",", ","+w+",") {
				t.Fatalf("the watcher's run lacks %s: %v", w, c.tools)
			}
		}
		for _, n := range c.tools {
			if strings.HasPrefix(n, "session_") || n == "list_sessions" || n == "read_session" {
				t.Fatalf("the watcher's run has the old tool %s", n)
			}
		}
		if !strings.Contains(c.system, "[watcher]") || !strings.Contains(c.system, "whats_waiting") {
			t.Fatal("the assistant's prompt is not installed")
		}
		return
	}
}

func TestConfirmTextSaysWhatWillHappen(t *testing.T) {
	e := newAsstEnv(t)
	bobs := e.thread("bob", "Bob's")
	s := e.sv.s
	for _, c := range []struct{ tool, args, want string }{
		{"act_on_work", `{"kind":"session","id":"` + bobs + `","action":"cancel"}`, "Cancel bob's session “Bob's” (api)"},
		{"act_on_work", `{"kind":"session","id":"` + bobs + `","action":"retry","text":"use the fake"}`, "Retry bob's session “Bob's” (api)\n“use the fake”"},
		{"act_on_work", `{"kind":"task","id":"t1","action":"raise_budget","budget_usd":12}`, "Raise the budget of task t1 to $12.00"},
		{"act_on_work", `{"kind":"run","id":"r1","action":"gate_reject","text":"needs a test"}`, "Send back the gate of run r1\n“needs a test”"},
		{"create_work", `{"project_id":"` + e.project + `","title":"Dark mode","body":"x","acknowledged":"tok"}`, "Start “Dark mode” in api, despite the related work found?"},
		{"create_work", `{"project_id":"` + e.project + `","title":"Echo","body":"x"}`, "Start “Echo” in api? It runs unattended in a sandbox and will not ask before each command."},
		{"create_work", `{"project_id":"` + e.project + `","title":"Echo","body":"x","policy":"supervised"}`, "Start “Echo” in api? Every command, file write and network call of the agent will wait for your approval."},
	} {
		got, ok := s.confirmText(e.ctx, "alice", c.tool, c.args)
		if !ok || !strings.HasPrefix(got, c.want) {
			t.Errorf("%s %s = %q, want %q", c.tool, c.args, got, c.want)
		}
	}
	if _, ok := s.confirmText(e.ctx, "alice", "execute_command", `{"command":"ls"}`); ok {
		t.Fatal("another tool is described as work")
	}
	if got := s.approvalText(e.ctx, "alice", "execute_command", `{"command":"ls"}`); got != "I want to run execute_command:\n{\"command\":\"ls\"}" {
		t.Fatalf("approvalText = %q", got)
	}
}
