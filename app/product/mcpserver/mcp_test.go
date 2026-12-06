package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/7ar-chat/harness/adapters/store/tokenstore"
	"github.com/7ar-chat/harness/ai"
	"github.com/7ar-chat/harness/core/apitoken"
	"github.com/7ar-chat/harness/core/work"
	"github.com/7ar-chat/harness/engine/tools"
)

type endpoint struct {
	srv    *httptest.Server
	tokens *tokenstore.Mem
	work   *fakeWork
	now    time.Time
}

func newEndpoint(t *testing.T, mod func(*Options)) *endpoint {
	t.Helper()
	e := &endpoint{tokens: tokenstore.NewMem(), work: newFakeWork(), now: time.Now()}
	o := Options{Deps: Deps{Work: e.work}, Tokens: e.tokens, Now: func() time.Time { return e.now }}
	if mod != nil {
		mod(&o)
	}
	e.srv = httptest.NewServer(NewHandler(o))
	t.Cleanup(e.srv.Close)
	return e
}

// token creates a token of login and returns its secret.
func (e *endpoint) token(t *testing.T, login string, expires *time.Time) (string, apitoken.Token) {
	t.Helper()
	secret, tok, err := apitoken.New()
	if err != nil {
		t.Fatal(err)
	}
	tok.Login, tok.Name, tok.CreatedAt, tok.ExpiresAt = login, "test", time.Now(), expires
	if err := e.tokens.Create(context.Background(), tok); err != nil {
		t.Fatal(err)
	}
	return secret, tok
}

type bearer struct {
	token string
	base  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}

func (e *endpoint) connect(t *testing.T, secret string) *mcp.ClientSession {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	tr := &mcp.StreamableClientTransport{Endpoint: e.srv.URL, HTTPClient: &http.Client{Transport: bearer{secret, http.DefaultTransport}}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	cs, err := c.Connect(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// post sends one raw JSON-RPC request and returns the status.
func (e *endpoint) post(t *testing.T, authz string, hdr ...string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", e.srv.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func text(r *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func TestMCPClientEndToEnd(t *testing.T) {
	e := newEndpoint(t, nil)
	secret, _ := e.token(t, "alice", nil)
	cs := e.connect(t, secret)
	ctx := context.Background()

	if init := cs.InitializeResult(); init.ServerInfo.Name != "7ar" || !strings.Contains(init.Instructions, "agent factory") {
		t.Fatalf("initialize = %+v", init)
	}
	lt, err := cs.ListTools(ctx, nil)
	if err != nil || len(lt.Tools) != 7 {
		t.Fatalf("tools = %+v, %v", lt, err)
	}

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "whats_waiting", Arguments: map[string]any{}})
	if err != nil || res.IsError || !strings.Contains(text(res), "2 item(s) waiting") {
		t.Fatalf("whats_waiting = %+v %q, %v", res, text(res), err)
	}
	if e.work.calls[0] != "List alice mcp" {
		t.Fatalf("the call did not run as the token's owner from mcp: %v", e.work.calls)
	}

	// A refusal of the gatekeeper is a result with the link, not a protocol error.
	e.work.actErr = work.ErrWebOnly
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "act_on_work", Arguments: map[string]any{"kind": "task", "id": "t2", "action": "merge"}})
	if err != nil || res.IsError || !strings.Contains(text(res), "https://7ar.test/#/tasks/t2") {
		t.Fatalf("web only = %+v %q, %v", res, text(res), err)
	}

	// A not-found is a tool error the model reads.
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_work", Arguments: map[string]any{"kind": "task", "id": "missing"}})
	if err != nil || !res.IsError || !strings.Contains(text(res), "Not found") {
		t.Fatalf("not found = %+v, %v", res, err)
	}
	// Bad arguments too.
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "act_on_work", Arguments: map[string]any{"kind": "task", "id": "t1", "action": "nuke"}})
	if err != nil || !res.IsError || !strings.Contains(text(res), "Invalid arguments") {
		t.Fatalf("invalid = %+v, %v", res, err)
	}

	// Blocking create, then acknowledged create.
	e.work.check = work.CheckResult{Verdict: work.VerdictAlreadyDone, Token: "ack-9", Related: []work.Related{{Relation: work.RelationDone, Score: 1, Why: "merged in #3"}}}
	draft := map[string]any{"project_id": "p1", "title": "Cache", "body": "Cache the lookups"}
	res, _ = cs.CallTool(ctx, &mcp.CallToolParams{Name: "create_work", Arguments: draft})
	if res.IsError || !strings.Contains(text(res), "NOT CREATED") || !strings.Contains(text(res), "ack-9") {
		t.Fatalf("blocked create = %q", text(res))
	}
	draft["acknowledged"] = "ack-9"
	res, _ = cs.CallTool(ctx, &mcp.CallToolParams{Name: "create_work", Arguments: draft})
	if res.IsError || !strings.Contains(text(res), "Created task new1") {
		t.Fatalf("acknowledged create = %q", text(res))
	}
}

func TestTokensAuthenticateTheEndpoint(t *testing.T) {
	e := newEndpoint(t, nil)
	secret, tok := e.token(t, "alice", nil)
	past := time.Now().Add(-time.Hour)
	expired, _ := e.token(t, "alice", &past)

	if got := e.post(t, "Bearer "+secret); got != http.StatusOK {
		t.Fatalf("valid token: %d", got)
	}
	for name, authz := range map[string]string{
		"no header":          "",
		"not bearer":         "Basic " + secret,
		"unknown token":      "Bearer " + apitoken.Prefix + strings.Repeat("A", 43),
		"garbage":            "Bearer hello",
		"expired token":      "Bearer " + expired,
		"hash as the secret": "Bearer " + tok.Hash,
	} {
		if got := e.post(t, authz); got != http.StatusUnauthorized {
			t.Errorf("%s: %d, want 401", name, got)
		}
	}
	// A browser session (a cookie) is not a token.
	if got := e.post(t, "", "Cookie", "harness_session=valid-looking"); got != http.StatusUnauthorized {
		t.Fatalf("cookie: %d, want 401", got)
	}

	if err := e.tokens.Revoke(context.Background(), "alice", tok.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := e.post(t, "Bearer "+secret); got != http.StatusUnauthorized {
		t.Fatalf("revoked token: %d, want 401", got)
	}
}

func TestTokenUseIsRecordedAndExpiryFollowsTheClock(t *testing.T) {
	e := newEndpoint(t, nil)
	exp := e.now.Add(time.Hour)
	secret, tok := e.token(t, "alice", &exp)
	if got := e.post(t, "Bearer "+secret); got != http.StatusOK {
		t.Fatalf("status %d", got)
	}
	got, _ := e.tokens.ByHash(context.Background(), tok.Hash)
	if got.LastUsedAt == nil {
		t.Fatal("last use not recorded")
	}
	e.now = e.now.Add(2 * time.Hour)
	if got := e.post(t, "Bearer "+secret); got != http.StatusUnauthorized {
		t.Fatalf("after expiry: %d", got)
	}
}

func TestInactiveAccountsAreRefused(t *testing.T) {
	e := newEndpoint(t, func(o *Options) {
		o.Allowed = func(_ context.Context, login string) (bool, error) { return login != "mallory", nil }
	})
	secret, _ := e.token(t, "mallory", nil)
	if got := e.post(t, "Bearer "+secret); got != http.StatusUnauthorized {
		t.Fatalf("pending account: %d", got)
	}
}

func TestEachTokenIsRateLimited(t *testing.T) {
	e := newEndpoint(t, func(o *Options) { o.Rate, o.Burst = 0.001, 2 })
	a, _ := e.token(t, "alice", nil)
	b, _ := e.token(t, "bob", nil)
	for i := 0; i < 2; i++ {
		if got := e.post(t, "Bearer "+a); got != http.StatusOK {
			t.Fatalf("request %d: %d", i, got)
		}
	}
	if got := e.post(t, "Bearer "+a); got != http.StatusTooManyRequests {
		t.Fatalf("over the rate: %d", got)
	}
	if got := e.post(t, "Bearer "+b); got != http.StatusOK {
		t.Fatalf("another token is limited too: %d", got)
	}
}

// The two adapters expose the same tools: same names, descriptions and argument schemas.
func TestHarnessAndMCPToolsAreIdentical(t *testing.T) {
	e := newEndpoint(t, nil)
	secret, _ := e.token(t, "alice", nil)
	lt, err := e.connect(t, secret).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	prov := HarnessTools(Deps{Work: e.work}, nil)
	hts, _, err := prov.Tools(context.Background(), tools.RunContext{Login: "alice", ThreadID: "th"})
	if err != nil || len(hts) != len(lt.Tools) {
		t.Fatalf("harness tools = %d, mcp = %d, %v", len(hts), len(lt.Tools), err)
	}
	byName := map[string]*mcp.Tool{}
	for _, mt := range lt.Tools {
		byName[mt.Name] = mt
	}
	for _, ht := range hts {
		info, _ := ht.Info(context.Background())
		mt := byName[info.Name]
		if mt == nil || info.Desc != mt.Description {
			t.Fatalf("tool %q: not served the same over MCP", info.Name)
		}
		var mschema map[string]any
		b, _ := json.Marshal(mt.InputSchema)
		_ = json.Unmarshal(b, &mschema)
		if !reflect.DeepEqual(info.Parameters, mschema) {
			hb, _ := json.Marshal(info.Parameters)
			t.Fatalf("%s: schemas differ:\nharness %s\nmcp     %s", info.Name, hb, b)
		}
	}
}

func TestHarnessToolsRunAsTheAssistant(t *testing.T) {
	f := newFakeWork()
	prov := HarnessTools(Deps{Work: f}, nil)
	ts, _, _ := prov.Tools(context.Background(), tools.RunContext{Login: "alice"})
	var list ai.InvokableTool
	for _, tl := range ts {
		if info, _ := tl.Info(context.Background()); info.Name == "list_work" {
			list = tl.(ai.InvokableTool)
		}
	}
	out, err := list.InvokableRun(context.Background(), `{}`)
	if err != nil || !strings.Contains(out, "3 item(s)") || f.calls[0] != "List alice assistant" {
		t.Fatalf("out = %q, %v, calls %v", out, err, f.calls)
	}
	if _, err := list.InvokableRun(context.Background(), `{"limit":-1}`); err == nil || !strings.Contains(err.Error(), "Invalid arguments") {
		t.Fatalf("invalid arguments: %v", err)
	}
	if ts, _, _ := prov.Tools(context.Background(), tools.RunContext{}); len(ts) != 0 {
		t.Fatal("tools offered to a run without a user")
	}
}
