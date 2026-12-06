package work_test

import (
	"io"
	"strings"
	"testing"
)

func TestAccessTokenLifecycle(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	// Created: the secret is in the answer, once.
	created := e.must("alice", "POST", "/api/me/tokens", `{"name":"Claude Desktop","expiresInDays":30}`, 201)
	secret, _ := created["token"].(string)
	if !strings.HasPrefix(secret, "7ar_pat_") || created["name"] != "Claude Desktop" || created["expiresAt"] == nil || created["active"] != true {
		t.Fatalf("created = %v", created)
	}
	id := created["id"].(string)

	// Listed: never the secret, never its hash; the MCP address is given.
	resp := e.do("alice", "GET", "/api/me/tokens", "")
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || strings.Contains(string(raw), secret) || strings.Contains(string(raw), "hash") {
		t.Fatalf("list = %d %s", resp.StatusCode, raw)
	}
	list := e.must("alice", "GET", "/api/me/tokens", "", 200)
	if !strings.HasSuffix(list["mcpUrl"].(string), "/mcp") || len(list["tokens"].([]any)) != 1 {
		t.Fatalf("list = %v", list)
	}
	if _, has := list["tokens"].([]any)[0].(map[string]any)["token"]; has {
		t.Fatal("the list repeats the secret")
	}
	// Another person has their own list.
	if other := e.must("bob", "GET", "/api/me/tokens", "", 200); len(other["tokens"].([]any)) != 0 {
		t.Fatalf("bob sees alice's tokens: %v", other)
	}

	// Used: it works, as alice, and the use is recorded.
	if got := e.mcpWith(secret).ok("list_projects", nil); !strings.Contains(got, "api") {
		t.Fatalf("list_projects = %s", got)
	}
	if tok := e.must("alice", "GET", "/api/me/tokens", "", 200)["tokens"].([]any)[0].(map[string]any); tok["lastUsedAt"] == nil {
		t.Fatalf("the use was not recorded: %v", tok)
	}

	// A token does not mint tokens or open the web API: only the session does.
	for _, path := range []string{"/api/me/tokens", "/api/projects"} {
		resp := e.do("", "GET", path, "", "Authorization", "Bearer "+secret)
		if resp.StatusCode != 401 && resp.StatusCode != 403 {
			t.Fatalf("a token opened %s: %d", path, resp.StatusCode)
		}
	}

	// Revoked: bob cannot, alice can, and it stops working at once.
	e.must("bob", "DELETE", "/api/me/tokens/"+id, "", 404)
	if code := e.do("alice", "DELETE", "/api/me/tokens/"+id, "").StatusCode; code != 204 {
		t.Fatalf("revoke = %d", code)
	}
	if code := e.mcpStatus("Bearer " + secret); code != 401 {
		t.Fatalf("revoked token: %d", code)
	}
	if tok := e.must("alice", "GET", "/api/me/tokens", "", 200)["tokens"].([]any)[0].(map[string]any); tok["active"] != false || tok["revokedAt"] == nil {
		t.Fatalf("after revoke: %v", tok)
	}
}

func TestMCPRefusesWhatIsNotAnActiveToken(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for name, authz := range map[string]string{"none": "", "garbage": "Bearer nope", "wrong scheme": "Basic abc", "unknown pat": "Bearer 7ar_pat_" + strings.Repeat("a", 40)} {
		if code := e.mcpStatus(authz); code != 401 {
			t.Errorf("%s: status %d, want 401", name, code)
		}
	}
	// The browser session does not authenticate /mcp.
	resp := e.do("alice", "POST", "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`, "Accept", "application/json, text/event-stream")
	if resp.StatusCode != 401 {
		t.Errorf("a session opened /mcp: %d", resp.StatusCode)
	}
	if code := e.mcpStatus("Bearer " + e.token("alice")); code != 200 {
		t.Errorf("a good token: %d", code)
	}
}

func TestAccessTokenValidation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.must("alice", "POST", "/api/me/tokens", `{"name":""}`, 400)
	e.must("alice", "POST", "/api/me/tokens", `{"name":"x","expiresInDays":9999}`, 400)
	e.must("alice", "POST", "/api/me/tokens", `{"name":`+q(strings.Repeat("n", 200))+`}`, 400)
	if code, _ := e.api("", "POST", "/api/me/tokens", `{"name":"anon"}`); code != 401 {
		t.Fatalf("anonymous create: %d", code)
	}
	// Two tokens of one person are independent: revoking one leaves the other.
	a, b := e.token("alice"), e.token("alice")
	list := e.must("alice", "GET", "/api/me/tokens", "", 200)["tokens"].([]any)
	if len(list) != 2 || a == b {
		t.Fatalf("tokens = %v", list)
	}
	e.do("alice", "DELETE", "/api/me/tokens/"+list[0].(map[string]any)["id"].(string), "")
	e.do("alice", "DELETE", "/api/me/tokens/"+list[1].(map[string]any)["id"].(string), "")
	if e.mcpStatus("Bearer "+a) != 401 || e.mcpStatus("Bearer "+b) != 401 {
		t.Fatal("a revoked token still works")
	}
}

func TestEachTokenIsRateLimited(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	busy, calm := "Bearer "+e.token("alice"), "Bearer "+e.token("bob")
	limited := 0
	for i := 0; i < 80; i++ {
		switch code := e.mcpStatus(busy); code {
		case 200:
		case 429:
			limited++
		default:
			t.Fatalf("request %d: status %d", i, code)
		}
	}
	if limited == 0 {
		t.Fatal("80 back-to-back requests were never limited")
	}
	// The limit is per token: another person's token is not affected.
	if code := e.mcpStatus(calm); code != 200 {
		t.Fatalf("another token: %d", code)
	}
}
