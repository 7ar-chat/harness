package product

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/7ar-chat/harness/adapters/store/teamstore"
	"github.com/7ar-chat/harness/adapters/store/tokenstore"
	"github.com/7ar-chat/harness/core/apitoken"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/work"
)

// stubWork answers List with one item and records who asked.
type stubWork struct{ actors []work.Actor }

func (s *stubWork) List(_ context.Context, a work.Actor, _ work.Filter) ([]work.Item, error) {
	s.actors = append(s.actors, a)
	return []work.Item{{Kind: work.KindTask, ID: "t1", Title: "Ship it", Owner: a.Login, State: work.StateRunning, URL: "/#/t1"}}, nil
}
func (s *stubWork) Get(context.Context, work.Actor, work.Ref) (work.Detail, error) {
	return work.Detail{}, work.ErrNotFound
}
func (s *stubWork) Check(context.Context, work.Actor, work.Draft) (work.CheckResult, error) {
	return work.CheckResult{Verdict: work.VerdictClear}, nil
}
func (s *stubWork) Create(context.Context, work.Actor, work.Draft) (work.Item, error) {
	return work.Item{}, work.ErrInvalid
}
func (s *stubWork) Act(context.Context, work.Actor, work.Ref, work.Action) (work.Item, error) {
	return work.Item{}, work.ErrWebOnly
}

type mcpRig struct {
	*rig
	tokens *tokenstore.Mem
	work   *stubWork
	team   *teamstore.Mem
}

// newMCPRig authenticates the web API by an X-User header or a "session" cookie (standing for the browser session).
func newMCPRig(t *testing.T) *mcpRig {
	t.Helper()
	tm := teamstore.NewMem()
	for _, l := range []string{"alice", "bob", "pat"} {
		if _, err := tm.UpsertUser(context.Background(), store.User{Login: l}); err != nil {
			t.Fatal(err)
		}
	}
	toks, sw := tokenstore.NewMem(), &stubWork{}
	o := rigOpts{team: true, prod: Options{Team: tm, Tokens: toks, workOverride: sw}}
	o.web.Authenticate = func(r *http.Request) (string, error) {
		if c, err := r.Cookie("session"); err == nil {
			return c.Value, nil
		}
		return r.Header.Get("X-User"), nil
	}
	return &mcpRig{rig: newRig(t, o), tokens: toks, work: sw, team: tm}
}

func (m *mcpRig) mcp(hdr ...string) (int, string) {
	m.t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_work","arguments":{}}}`
	resp := m.do("POST", "/mcp", "", body, append([]string{"Accept", "application/json, text/event-stream"}, hdr...)...)
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestAccessTokenLifecycle(t *testing.T) {
	m := newMCPRig(t)

	// Create: the secret is answered once, only its hash is stored.
	created := m.json("POST", "/api/me/tokens", "alice", `{"name":"Claude Desktop","expiresInDays":30}`, 201)
	secret, _ := created["token"].(string)
	if !apitoken.LooksLike(secret) || created["name"] != "Claude Desktop" || created["expiresAt"] == nil || created["active"] != true {
		t.Fatalf("created = %v", created)
	}
	stored, err := m.tokens.List(context.Background(), "alice")
	if err != nil || len(stored) != 1 || stored[0].Hash != apitoken.Hash(secret) || strings.Contains(stored[0].Hint, secret) {
		t.Fatalf("stored = %+v, %v", stored, err)
	}

	// List: never the secret.
	resp := m.do("GET", "/api/me/tokens", "alice", "")
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || strings.Contains(string(raw), secret) || strings.Contains(string(raw), stored[0].Hash) {
		t.Fatalf("list = %d %s", resp.StatusCode, raw)
	}
	var list AccessTokenList
	_ = json.Unmarshal(raw, &list)
	if len(list.Tokens) != 1 || !strings.HasSuffix(list.MCPURL, "/mcp") {
		t.Fatalf("list = %+v", list)
	}
	if other := m.json("GET", "/api/me/tokens", "bob", "", 200); len(other["tokens"].([]any)) != 0 {
		t.Fatalf("bob sees alice's tokens: %v", other)
	}

	// Use: the call runs as alice, from MCP.
	status, body := m.mcp("Authorization", "Bearer "+secret)
	if status != 200 || !strings.Contains(body, "Ship it") {
		t.Fatalf("mcp = %d %s", status, body)
	}
	if a := m.work.actors[0]; a.Login != "alice" || a.Channel != work.ChannelMCP {
		t.Fatalf("actor = %+v", a)
	}

	// Revoke: bob cannot, alice can, and the token stops working at once.
	id := created["id"].(string)
	m.json("DELETE", "/api/me/tokens/"+id, "bob", "", 404)
	if r := m.do("DELETE", "/api/me/tokens/"+id, "alice", ""); r.StatusCode != 204 {
		t.Fatalf("revoke = %d", r.StatusCode)
	}
	if status, _ := m.mcp("Authorization", "Bearer "+secret); status != 401 {
		t.Fatalf("revoked token: %d", status)
	}
	after := m.json("GET", "/api/me/tokens", "alice", "", 200)
	if tok := after["tokens"].([]any)[0].(map[string]any); tok["active"] != false || tok["revokedAt"] == nil {
		t.Fatalf("after revoke = %v", tok)
	}
}

func TestAccessTokenValidation(t *testing.T) {
	m := newMCPRig(t)
	m.json("POST", "/api/me/tokens", "alice", `{"name":"  "}`, 400)
	m.json("POST", "/api/me/tokens", "alice", `{"name":"x","expiresInDays":1000}`, 400)
	m.json("POST", "/api/me/tokens", "alice", `{"name":"`+strings.Repeat("n", 81)+`"}`, 400)
	m.json("GET", "/api/me/tokens", "", "", 401)
}

func TestTheSessionDoesNotAuthenticateMCP(t *testing.T) {
	m := newMCPRig(t)
	if status, _ := m.mcp("Cookie", "session=alice"); status != 401 {
		t.Fatalf("session cookie on /mcp: %d, want 401", status)
	}
	if status, _ := m.mcp("X-User", "alice"); status != 401 {
		t.Fatalf("web identity on /mcp: %d, want 401", status)
	}
	if status, _ := m.mcp(); status != 401 {
		t.Fatalf("no credentials: %d", status)
	}
	// And a token does not authenticate the rest of the API.
	created := m.json("POST", "/api/me/tokens", "alice", `{"name":"cli"}`, 201)
	r := m.do("GET", "/api/me/tokens", "", "", "Authorization", "Bearer "+created["token"].(string))
	if r.StatusCode != 401 {
		t.Fatalf("token on the web API: %d", r.StatusCode)
	}
}

func TestTokensOfPendingAccountsAreRefused(t *testing.T) {
	m := newMCPRig(t)
	secret, tok, _ := apitoken.New()
	tok.Login, tok.Name = "pat", "cli"
	if err := m.tokens.Create(context.Background(), tok); err != nil {
		t.Fatal(err)
	}
	if err := m.team.SetUserStatus(context.Background(), "pat", store.UserPending); err != nil {
		t.Fatal(err)
	}
	if status, _ := m.mcp("Authorization", "Bearer "+secret); status != 401 {
		t.Fatalf("pending account: %d", status)
	}
}

// Creating tokens at the same moment never gets a person past the cap of active tokens.
func TestAccessTokenCapHoldsUnderConcurrentCreates(t *testing.T) {
	m := newMCPRig(t)
	var wg sync.WaitGroup
	var created, refused atomic.Int32
	for i := 0; i < maxTokensPerUser+30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp := m.do("POST", "/api/me/tokens", "alice", `{"name":"ci"}`)
			_ = resp.Body.Close()
			switch resp.StatusCode {
			case 201:
				created.Add(1)
			case 409:
				refused.Add(1)
			default:
				t.Errorf("status %d", resp.StatusCode)
			}
		}()
	}
	wg.Wait()
	if created.Load() != maxTokensPerUser || refused.Load() != 30 {
		t.Fatalf("created %d, refused %d", created.Load(), refused.Load())
	}
	list, _ := m.tokens.List(context.Background(), "alice")
	if len(list) != maxTokensPerUser {
		t.Fatalf("%d stored", len(list))
	}
}
