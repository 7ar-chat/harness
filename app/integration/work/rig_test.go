// Package work_test is the end-to-end suite of the work layer: personal access tokens, the MCP endpoint, the
// remote-approval gate, the duplicate check, the watcher and the assistant, all through the real HTTP server of a
// team-mode product with the factory, a scripted model and fake Telegram and Slack servers. Nothing of our own code
// is replaced: only the model, the sandbox and the two chat services.
package work_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/7ar-chat/harness/adapters/store/factorystore"
	"github.com/7ar-chat/harness/adapters/store/reqstore"
	"github.com/7ar-chat/harness/adapters/store/teamstore"
	"github.com/7ar-chat/harness/adapters/store/tokenstore"
	"github.com/7ar-chat/harness/ai"
	"github.com/7ar-chat/harness/ai/llm/llmtest"
	"github.com/7ar-chat/harness/app/product"
	"github.com/7ar-chat/harness/config"
	"github.com/7ar-chat/harness/core/sandbox/sandboxtest"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/hosts/httpapi"
	"github.com/7ar-chat/harness/sdk"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	home, _ := os.MkdirTemp("", "work-e2e-")
	defer os.RemoveAll(home)
	for k, v := range map[string]string{"HOME": home, "LLM_PROVIDER": "openai", "LLM_MODELS": "gpt-test", "AGENT_PERMISSIONS": "",
		"AGENT_PERMISSIONS_DENY": "", "LLM_DEFAULT_MODEL": "gpt-test", "AGENT_TOOLS": "+write_file"} {
		os.Setenv(k, v)
	}
	os.Exit(m.Run())
}

const (
	secretKey = "0123456789abcdef0123456789abcdef"
	tgToken   = "123:SECRET"
	skToken   = "xoxb-test"
	skSecret  = "signing-secret"
)

// clock is the supervisor's clock: the real one until a test moves it.
type clock struct {
	mu    sync.Mutex
	fixed time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fixed.IsZero() {
		return time.Now()
	}
	return c.fixed
}
func (c *clock) set(t time.Time) { c.mu.Lock(); c.fixed = t; c.mu.Unlock() }

// env is a team server: alice owns project "api", bob is a member, carol a viewer, dave belongs to nothing.
type env struct {
	t       *testing.T
	srv     *httptest.Server
	h       *harness.Harness
	tm      store.TeamStore
	tokens  *tokenstore.Mem
	sv      *product.Supervisor
	factory *harness.Factory
	clk     *clock
	tg      *fakeTelegram
	sk      *fakeSlack
	project string
	ctx     context.Context

	mu     sync.Mutex
	script map[string]func() (tool, args string) // phrase in the assistant's latest message → its tool call
	calls  int
	said   []string // what the assistant was told (its user messages), in order
}

type envOpts struct {
	cooldown time.Duration
	judge    product.WorkJudge
	hooks    func(*env)
}

func newEnv(t *testing.T) *env { return newEnvWith(t, envOpts{}) }

func newEnvWith(t *testing.T, o envOpts) *env {
	t.Helper()
	e := &env{t: t, tokens: tokenstore.NewMem(), clk: &clock{}, tg: newFakeTelegram(t), sk: newFakeSlack(t), script: map[string]func() (string, string){}}
	tm := teamstore.NewMem()
	e.tm = tm
	for _, l := range []string{"alice", "bob", "carol", "dave"} {
		if _, err := tm.UpsertUser(context.Background(), store.User{Login: l, Name: strings.ToUpper(l[:1]) + l[1:], Email: l + "@x.io"}); err != nil {
			t.Fatal(err)
		}
	}
	reqs := reqstore.NewMem(nil)
	hooks := &product.FactoryHooks{Team: tm}
	esc := &product.FactoryEscalator{}
	fo := harness.FactoryOptions{Store: factorystore.NewMem(nil), PollEvery: time.Hour, Escalator: esc, OnSpawn: hooks.OnSpawn,
		OnTaskState: hooks.OnTaskState, BeforeTriggerTask: hooks.BeforeTriggerTask, Backoff: func(int) time.Duration { return 0 }}
	e.sv = product.NewSupervisor(tm)
	e.sv.Now = e.clk.now
	e.sv.Cooldown = time.Second
	e.sv.FlushEvery, e.sv.ScanEvery = 200*time.Millisecond, 400*time.Millisecond // the real loop, on short timers
	if o.cooldown > 0 {
		e.sv.Cooldown = o.cooldown
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	ho := harness.Options{Config: cfg, Models: llmtest.Factory{M: e.model()}, Backend: sandboxtest.NewBackend()}
	ho.Tools = append(ho.Tools, e.sv.Tools())
	ho.Features = append(product.Features(), e.sv.Feature(), product.RequirementsFeature(reqs), harness.FactoryFeature(fo))
	ho.MemoryKey = product.MemoryKey(tm)
	h, err := harness.New(ho)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	go func() { _ = h.Run(ctx) }()
	web := httpapi.Options{DefaultModel: "gpt-test", Models: cfg.LLMModels,
		Authenticate: func(r *http.Request) (string, error) { return r.Header.Get("X-User"), nil }}
	handler, err := product.New(h, web, product.Options{Team: tm, Requirements: reqs, SecretKey: []byte(secretKey), Tokens: e.tokens, Supervisor: e.sv, WorkJudge: o.judge,
		Factory:  product.FactoryOptions{Escalator: esc, Hooks: hooks},
		Telegram: &product.Telegram{Token: tgToken, Username: "harness_bot", API: e.tg.srv.URL, PollSeconds: 1},
		Slack:    &product.Slack{Token: skToken, SigningSecret: skSecret, API: e.sk.srv.URL}})
	if err != nil {
		t.Fatal(err)
	}
	e.srv = httptest.NewServer(handler)
	t.Cleanup(func() { e.srv.Close(); cancel() })
	e.h, e.ctx = h, ctx
	if e.factory = h.FactoryOf(); e.factory == nil {
		t.Fatal("no factory")
	}
	e.project = e.must("alice", "POST", "/api/projects", `{"name":"api"}`, 201)["id"].(string)
	e.must("alice", "PUT", "/api/projects/"+e.project+"/members/bob", `{"role":"member"}`, 204)
	e.must("alice", "PUT", "/api/projects/"+e.project+"/members/carol", `{"role":"viewer"}`, 204)
	if o.hooks != nil {
		o.hooks(e)
	}
	return e
}

// model plays every agent: a project session runs the command its user asked for ("run: <command>"); the assistant (the
// run that has list_work) makes the tool call its script gives for the latest message, once, then says "done".
func (e *env) model() *llmtest.Model {
	return llmtest.NewFunc(func(c llmtest.Call) llmtest.Turn {
		if len(c.Tools) == 0 {
			return llmtest.Turn{Chunks: llmtest.Text("A title")}
		}
		assistant := false
		for _, tl := range c.Tools {
			b, _ := json.Marshal(tl)
			assistant = assistant || strings.Contains(string(b), `"list_work"`)
		}
		said := ""
		for i := len(c.Messages) - 1; i >= 0 && said == ""; i-- {
			if c.Messages[i].Role == ai.RoleUser {
				said = c.Messages[i].Content
			}
		}
		last := c.Messages[len(c.Messages)-1]
		if last.Role == ai.RoleTool {
			return llmtest.Turn{Chunks: llmtest.Text("done")}
		}
		if assistant {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.said = append(e.said, said)
			for phrase, call := range e.script {
				if strings.Contains(said, phrase) {
					tool, args := call()
					e.calls++
					return llmtest.Turn{Chunks: []*ai.Message{llmtest.Finish(llmtest.ToolCall(0, fmt.Sprintf("c%d", e.calls), tool, args), "tool_calls")}}
				}
			}
			return llmtest.Turn{Chunks: llmtest.Text("ack")}
		}
		if cmd, ok := strings.CutPrefix(said, "run: "); ok {
			args, _ := json.Marshal(map[string]string{"command": cmd})
			return llmtest.Turn{Chunks: []*ai.Message{llmtest.Finish(llmtest.ToolCall(0, "e1", "execute_command", string(args)), "tool_calls")}}
		}
		if qs, ok := strings.CutPrefix(said, "ask: "); ok {
			args, _ := json.Marshal(map[string]string{"question": qs})
			return llmtest.Turn{Chunks: []*ai.Message{llmtest.Finish(llmtest.ToolCall(0, "q1", "ask_user", string(args)), "tool_calls")}}
		}
		return llmtest.Turn{Chunks: llmtest.Text("done")}
	})
}

// on scripts the assistant: when a message contains phrase it makes this tool call.
func (e *env) on(phrase string, call func() (string, string)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.script[phrase] = call
}

func tool(name string, args map[string]any) func() (string, string) {
	return func() (string, string) { b, _ := json.Marshal(args); return name, string(b) }
}

// ---- HTTP ----

func (e *env) do(user, method, path, body string, hdr ...string) *http.Response {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	if user != "" {
		req.Header.Set("X-User", user)
	}
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// api performs a request as user and returns the status and the decoded JSON object (nil when the body is not one).
func (e *env) api(user, method, path, body string) (int, map[string]any) {
	e.t.Helper()
	resp := e.do(user, method, path, body)
	b, _ := io.ReadAll(resp.Body)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return resp.StatusCode, m
}

// must is api with a status check.
func (e *env) must(user, method, path, body string, want int) map[string]any {
	e.t.Helper()
	code, m := e.api(user, method, path, body)
	if code != want {
		e.t.Fatalf("%s %s as %s: status %d, want %d: %v", method, path, user, code, want, m)
	}
	return m
}

func q(s string) string { return strconv.Quote(s) }

// thread creates a project session of user.
func (e *env) thread(user, title string) string {
	e.t.Helper()
	return e.must(user, "POST", "/api/threads", `{"projectId":"`+e.project+`","title":`+q(title)+`}`, 201)["id"].(string)
}

// personal creates a personal session of user.
func (e *env) personal(user, title string) string {
	e.t.Helper()
	return e.must(user, "POST", "/api/threads", `{"title":`+q(title)+`}`, 201)["id"].(string)
}

// waiting starts a session of user's that ends up waiting for the approval of the command.
func (e *env) waiting(user, title, command string) string {
	e.t.Helper()
	th := e.thread(user, title)
	e.must(user, "POST", "/api/threads/"+th+"/runs", `{"message":`+q("run: "+command)+`,"interactive":true}`, 202)
	e.eventually("session "+title+" waits for an approval", func() bool { return e.pending(th, user) != nil })
	return th
}

func (e *env) pending(thread, user string) map[string]any {
	e.t.Helper()
	_, m := e.api(user, "GET", "/api/threads/"+thread, "")
	p, _ := m["pendingApproval"].(map[string]any)
	return p
}

func (e *env) eventually(what string, cond func() bool) {
	e.t.Helper()
	e.eventuallyIn(15*time.Second, what, cond)
}

func (e *env) eventuallyIn(d time.Duration, what string, cond func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			e.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// task creates a factory task of the project (it stays queued: the factory polls hourly).
func (e *env) task(user, title, spec string, want int) map[string]any {
	e.t.Helper()
	return e.must(user, "POST", "/api/projects/"+e.project+"/tasks", fmt.Sprintf(`{"title":%q,"spec":%q}`, title, spec), want)
}

func (e *env) setRemote(setting string) {
	e.t.Helper()
	e.must("alice", "PATCH", "/api/projects/"+e.project, `{"remoteApprovals":`+q(setting)+`}`, 200)
}

// assistant returns the id of user's assistant thread.
func (e *env) assistant(user string) string {
	e.t.Helper()
	return e.must(user, "GET", "/api/supervisor", "", 200)["id"].(string)
}

// ask sends a message to user's assistant from the web and waits until its run ends (idle or waiting for a confirmation).
func (e *env) ask(user, msg string) string {
	e.t.Helper()
	th := e.assistant(user)
	e.must(user, "POST", "/api/threads/"+th+"/runs", `{"message":`+q(msg)+`}`, 202)
	e.settle(th, user)
	return th
}

func (e *env) settle(th, user string) {
	e.t.Helper()
	time.Sleep(50 * time.Millisecond)
	e.eventually("thread "+th+" to settle", func() bool {
		_, m := e.api(user, "GET", "/api/threads/"+th, "")
		return m["activeRun"] == nil
	})
}

// resume decides a pending confirmation of the assistant.
func (e *env) resume(th, user, decision string, always bool) {
	e.t.Helper()
	p := e.pending(th, user)
	if p == nil {
		e.t.Fatal("nothing is waiting for a decision")
	}
	e.must(user, "POST", "/api/threads/"+th+"/resume", fmt.Sprintf(`{"interruptId":%q,"decision":%q,"always":%v}`, p["id"], decision, always), 202)
	e.settle(th, user)
}

// lastTool is the content of the last tool result of a thread.
func (e *env) lastTool(th, user string) string {
	e.t.Helper()
	_, m := e.api(user, "GET", "/api/threads/"+th, "")
	msgs, _ := m["messages"].([]any)
	for i := len(msgs) - 1; i >= 0; i-- {
		if mm := msgs[i].(map[string]any); mm["role"] == "tool" {
			return mm["content"].(string)
		}
	}
	e.t.Fatalf("no tool result in %v", m)
	return ""
}

// ---- tokens and MCP ----

// token creates a personal access token for user through the API and returns its secret.
func (e *env) token(user string) string {
	e.t.Helper()
	return e.must(user, "POST", "/api/me/tokens", `{"name":"e2e"}`, 201)["token"].(string)
}

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

// client is an MCP client of user, over the real /mcp endpoint with a token minted through the API.
type client struct {
	e  *env
	cs *mcp.ClientSession
}

func (e *env) mcp(user string) *client {
	e.t.Helper()
	return e.mcpWith(e.token(user))
}

func (e *env) mcpWith(secret string) *client {
	e.t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "1"}, nil)
	tr := &mcp.StreamableClientTransport{Endpoint: e.srv.URL + "/mcp", HTTPClient: &http.Client{Transport: bearer{secret}}}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	e.t.Cleanup(cancel)
	cs, err := c.Connect(ctx, tr, nil)
	if err != nil {
		e.t.Fatalf("connect: %v", err)
	}
	e.t.Cleanup(func() { _ = cs.Close() })
	return &client{e: e, cs: cs}
}

// call runs a tool and returns its text and whether it is an error result.
func (c *client) call(name string, args map[string]any) (string, bool) {
	c.e.t.Helper()
	res, err := c.cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		c.e.t.Fatalf("%s: %v", name, err)
	}
	var b strings.Builder
	for _, ct := range res.Content {
		if tc, ok := ct.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String(), res.IsError
}

// ok is call that must not be an error result.
func (c *client) ok(name string, args map[string]any) string {
	c.e.t.Helper()
	s, isErr := c.call(name, args)
	if isErr {
		c.e.t.Fatalf("%s %v failed: %s", name, args, s)
	}
	return s
}

// mcpStatus posts one raw JSON-RPC request with the given Authorization header and returns the status.
func (e *env) mcpStatus(authz string) int {
	e.t.Helper()
	req, _ := http.NewRequest("POST", e.srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// ---- fake Telegram ----

type fakeTelegram struct {
	srv   *httptest.Server
	mu    sync.Mutex
	queue []map[string]any
	next  int
	sent  []map[string]any
	wake  chan struct{}
}

func newFakeTelegram(t *testing.T) *fakeTelegram {
	f := &fakeTelegram{next: 1, wake: make(chan struct{}, 1)}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		if !strings.Contains(r.URL.Path, "/bot"+tgToken+"/") {
			http.Error(w, "wrong token", http.StatusUnauthorized)
			return
		}
		ok := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": v}) }
		switch method {
		case "getMe":
			ok(map[string]any{"username": "harness_bot"})
		case "getUpdates":
			for range 2 {
				f.mu.Lock()
				if len(f.queue) > 0 {
					qq := f.queue
					f.queue = nil
					f.mu.Unlock()
					ok(qq)
					return
				}
				f.mu.Unlock()
				select {
				case <-f.wake:
				case <-time.After(100 * time.Millisecond):
				case <-r.Context().Done():
					return
				}
			}
			ok([]any{})
		case "sendMessage":
			f.mu.Lock()
			f.sent = append(f.sent, in)
			f.mu.Unlock()
			ok(map[string]any{"message_id": 1})
		default:
			ok(true)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeTelegram) push(u map[string]any) {
	f.mu.Lock()
	u["update_id"] = f.next
	f.next++
	f.queue = append(f.queue, u)
	f.mu.Unlock()
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *fakeTelegram) say(chat int, text string) {
	f.push(map[string]any{"message": map[string]any{"message_id": 1, "text": text, "chat": map[string]any{"id": chat, "type": "private"},
		"from": map[string]any{"username": "alice_tg", "first_name": "Alice"}}})
}

func (f *fakeTelegram) press(chat int, data string) {
	f.push(map[string]any{"callback_query": map[string]any{"id": "cb-" + data, "data": data, "message": map[string]any{"message_id": 7, "chat": map[string]any{"id": chat}}}})
}

func (f *fakeTelegram) messages(chat int) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, m := range f.sent {
		if int(m["chat_id"].(float64)) == chat {
			out = append(out, m)
		}
	}
	return out
}

func (f *fakeTelegram) has(chat int, contains string) (map[string]any, bool) {
	for _, m := range f.messages(chat) {
		if strings.Contains(m["text"].(string), contains) {
			return m, true
		}
	}
	return nil, false
}

func (e *env) tgWait(chat int, contains string) map[string]any {
	e.t.Helper()
	var got map[string]any
	e.eventually(fmt.Sprintf("a Telegram message containing %q (have %v)", contains, e.tg.texts(chat)), func() bool {
		m, ok := e.tg.has(chat, contains)
		got = m
		return ok
	})
	return got
}

func (f *fakeTelegram) texts(chat int) []string {
	var out []string
	for _, m := range f.messages(chat) {
		out = append(out, m["text"].(string))
	}
	return out
}

// linkTelegram links user's account to a Telegram chat through the real /start flow.
func (e *env) linkTelegram(user string, chat int) {
	e.t.Helper()
	code := e.must(user, "POST", "/api/connectors/telegram/link", `{}`, 200)["code"].(string)
	e.tg.say(chat, "/start "+code)
	e.tgWait(chat, "Linked")
}

// ---- fake Slack ----

type fakeSlack struct {
	srv   *httptest.Server
	mu    sync.Mutex
	posts []map[string]any
}

func newFakeSlack(t *testing.T) *fakeSlack {
	f := &fakeSlack{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+skToken {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid_auth"})
			return
		}
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		switch strings.TrimPrefix(r.URL.Path, "/") {
		case "auth.test":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "user_id": "UBOT"})
		case "chat.postMessage":
			f.mu.Lock()
			f.posts = append(f.posts, in)
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "ts": "1.1", "channel": in["channel"]})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSlack) list() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.posts...)
}

func (f *fakeSlack) find(contains string) (map[string]any, bool) {
	for _, p := range f.list() {
		if s, _ := p["text"].(string); strings.Contains(s, contains) {
			return p, true
		}
	}
	return nil, false
}

func (e *env) skWait(contains string) map[string]any {
	e.t.Helper()
	var got map[string]any
	e.eventually(fmt.Sprintf("a Slack post containing %q", contains), func() bool {
		m, ok := e.sk.find(contains)
		got = m
		return ok
	})
	return got
}

var skEventID atomic.Int64

// slackSigned posts a request to the product the way Slack does: signed with the signing secret.
func (e *env) slackSigned(path, contentType, body string) int {
	e.t.Helper()
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(skSecret))
	mac.Write([]byte("v0:" + ts + ":" + body))
	req, _ := http.NewRequest("POST", e.srv.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("X-Slack-Request-Timestamp", ts)
	req.Header.Set("X-Slack-Signature", "v0="+hex.EncodeToString(mac.Sum(nil)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// slackDM is a direct message of the Slack user to the app.
func (e *env) slackDM(user, text string) {
	e.t.Helper()
	body, _ := json.Marshal(map[string]any{"type": "event_callback", "event_id": fmt.Sprintf("Ev%d", skEventID.Add(1)),
		"event": map[string]any{"type": "message", "channel_type": "im", "user": user, "text": text, "channel": "D" + user, "ts": "1.1"}})
	if code := e.slackSigned("/api/slack/events", "application/json", string(body)); code != 200 {
		e.t.Fatalf("slack event: %d", code)
	}
}

// slackPress presses a button of a post (the first button whose label is label).
func (e *env) slackPress(post map[string]any, user, label string) {
	e.t.Helper()
	b, _ := json.Marshal(post["blocks"])
	var blocks []struct {
		Elements []struct {
			Text  struct{ Text string } `json:"text"`
			Value string                `json:"value"`
		} `json:"elements"`
	}
	_ = json.Unmarshal(b, &blocks)
	for _, bl := range blocks {
		for _, el := range bl.Elements {
			if el.Text.Text == label {
				payload, _ := json.Marshal(map[string]any{"type": "block_actions", "user": map[string]any{"id": user},
					"channel": map[string]any{"id": "D" + user}, "message": map[string]any{"ts": "1.1"}, "actions": []any{map[string]any{"value": el.Value}}})
				if code := e.slackSigned("/api/slack/interactive", "application/x-www-form-urlencoded", url.Values{"payload": {string(payload)}}.Encode()); code != 200 {
					e.t.Fatalf("slack interactive: %d", code)
				}
				return
			}
		}
	}
	e.t.Fatalf("no %q button in %s", label, b)
}

func (e *env) linkSlack(user, slackID string) {
	e.t.Helper()
	if err := e.tm.SetConnector(e.ctx, store.Connector{Login: user, Kind: "slack", Account: slackID}); err != nil {
		e.t.Fatal(err)
	}
}

var _ = bytes.NewReader

func mustJSON(v any) (string, error) { b, err := json.Marshal(v); return string(b), err }
