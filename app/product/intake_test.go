package product

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/7ar-chat/harness/adapters/store/projdatastore"
	"github.com/7ar-chat/harness/adapters/store/reqstore"
	"github.com/7ar-chat/harness/ai/llm/llmtest"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/sdk"
)

// intakeEnv: alice owns "api" (GitHub acme/api through the fake App), bob is a member, carol a viewer.
type intakeEnv struct {
	*rig
	tm      *cnFaultTeam
	pd      *projdatastore.Mem
	reqs    *reqstore.Mem
	project string
	mu      sync.Mutex
	prompts []string
}

func newIntakeEnv(t *testing.T, github bool) *intakeEnv {
	t.Helper()
	e := &intakeEnv{tm: newCnFaultTeam(), pd: projdatastore.NewMem(), reqs: reqstore.NewMem(nil)}
	cnUsers(t, e.tm, "alice", "bob", "carol", "dave")
	model := llmtest.NewFunc(func(c llmtest.Call) llmtest.Turn {
		b, _ := json.Marshal(c.Messages)
		e.mu.Lock()
		e.prompts = append(e.prompts, string(b))
		e.mu.Unlock()
		return llmtest.Turn{Chunks: llmtest.Text("ok")}
	})
	prod := Options{Team: e.tm, Requirements: e.reqs, SecretKey: cnKey, ProjectData: &ProjectDataOptions{Store: e.pd, NoJob: true, TapdAllowPrivate: true}}
	if github {
		prod.GitHub, _ = rqGitHub(t)
	}
	e.rig = newRig(t, rigOpts{team: true, model: model, prod: prod, env: map[string]string{"LLM_DEFAULT_MODEL": "gpt-test"},
		mod: func(ho *harness.Options) {
			ho.Features = append([]harness.Feature{harness.Sandbox(), harness.Plan()}, RequirementsFeature(e.reqs))
		}})
	e.project = e.json("POST", "/api/projects", "alice", `{"name":"api"}`, 201)["id"].(string)
	e.json("PUT", "/api/projects/"+e.project+"/members/bob", "alice", `{"role":"member"}`, 204)
	e.json("PUT", "/api/projects/"+e.project+"/members/carol", "alice", `{"role":"viewer"}`, 204)
	if github {
		inst, repo := int64(42), "https://github.com/acme/api"
		if _, err := e.tm.UpdateProject(e.ctx, e.project, store.ProjectPatch{GitHubInstallation: &inst, RepoURL: &repo}); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func (e *intakeEnv) path(s string) string { return "/api/projects/" + e.project + "/intake" + s }

func intakeLinear(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "lin_api_secret_key" {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"errors":[{"message":"Authentication required","extensions":{"code":"AUTHENTICATION_ERROR"}}]}`))
			return
		}
		b, _ := io.ReadAll(r.Body)
		if bytes.Contains(b, []byte("viewer")) {
			_, _ = w.Write([]byte(`{"data":{"viewer":{"organization":{"urlKey":"acme"}},"teams":{"nodes":[{"key":"ENG"}]}}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"issues":{"nodes":[{"identifier":"ENG-7","title":"Slow search","description":"p99 is 4s","url":"https://linear.app/acme/issue/ENG-7","createdAt":"2026-12-01T09:00:00Z","creator":{"displayName":"ann"},"labels":{"nodes":[{"name":"perf"}]}}],"pageInfo":{"hasNextPage":false}}}}`))
	}))
	t.Cleanup(srv.Close)
	old := linearEndpoint
	linearEndpoint = srv.URL
	t.Cleanup(func() { linearEndpoint = old })
	return srv
}

func intakeJira(t *testing.T, down *bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "me@acme.test" || p != "jira_secret_tok" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/rest/api/3/myself":
			_, _ = w.Write([]byte(`{"accountId":"1"}`))
		case "/rest/api/3/project/PROJ":
			_, _ = w.Write([]byte(`{"key":"PROJ"}`))
		case "/rest/api/3/search/jql":
			if *down {
				w.WriteHeader(503)
				return
			}
			_, _ = w.Write([]byte(`{"issues":[{"key":"PROJ-3","fields":{"summary":"Export fails","labels":["export"],"created":"2026-11-20T10:00:00.000+0000","reporter":{"displayName":"Bo"},"description":"csv is empty"}}],"isLast":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestIntakeTrackersAreOwnerOnlySealedAndNeverShown(t *testing.T) {
	intakeLinear(t)
	down := false
	jira := intakeJira(t, &down)
	e := newIntakeEnv(t, false)
	var logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))

	if st := e.json("GET", e.path("/linear"), "carol", "", 200); st["connected"] != false || st["available"] != true {
		t.Fatalf("linear before: %v", st)
	}
	e.json("PUT", e.path("/linear"), "bob", `{"apiKey":"lin_api_secret_key"}`, 403)
	e.json("PUT", e.path("/linear"), "dave", `{"apiKey":"lin_api_secret_key"}`, 404)
	e.json("PUT", e.path("/linear"), "alice", `{"apiKey":"lin_api_wrong"}`, 400)
	e.json("PUT", e.path("/linear"), "alice", `{"apiKey":"lin_api_secret_key","team":"bad team"}`, 400)
	st := e.json("PUT", e.path("/linear"), "alice", `{"apiKey":"lin_api_secret_key","team":"eng"}`, 200)
	if st["connected"] != true || st["team"] != "ENG" || st["workspace"] != "acme" || st["hasToken"] != true {
		t.Fatalf("linear: %v", st)
	}
	// A blank key keeps the stored one.
	e.json("PUT", e.path("/linear"), "alice", `{"team":"ENG"}`, 200)

	e.json("PUT", e.path("/jira"), "alice", fmt.Sprintf(`{"baseUrl":%q,"email":"me@acme.test","token":"jira_secret_tok","project":"proj"}`, "ftp://x"), 400)
	e.json("PUT", e.path("/jira"), "alice", fmt.Sprintf(`{"baseUrl":%q,"email":"me@acme.test","token":"nope","project":"PROJ"}`, jira.URL), 400)
	st = e.json("PUT", e.path("/jira"), "alice", fmt.Sprintf(`{"baseUrl":%q,"email":"me@acme.test","token":"jira_secret_tok","project":"proj"}`, jira.URL), 200)
	if st["connected"] != true || st["project"] != "PROJ" || st["email"] != "me@acme.test" {
		t.Fatalf("jira: %v", st)
	}
	e.json("PUT", e.path("/jira"), "alice", fmt.Sprintf(`{"baseUrl":%q,"email":"me@acme.test","project":"PROJ","jql":"project = PROJ"}`, jira.URL), 200)
	e.json("GET", e.path("/asana"), "alice", "", 404)

	for _, k := range []string{"linear", "jira"} {
		resp := e.do("GET", e.path("/"+k), "carol", "")
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 || bytes.Contains(b, []byte("secret")) {
			t.Fatalf("GET %s: %d %s", k, resp.StatusCode, b)
		}
		sealed, err := e.pd.GetSecret(context.Background(), e.project, k)
		if err != nil || bytes.Contains(sealed, []byte("secret")) {
			t.Fatalf("%s is not sealed: %v", k, err)
		}
	}
	if strings.Contains(logs.String(), "secret_key") || strings.Contains(logs.String(), "secret_tok") {
		t.Fatalf("a credential reached the log: %s", logs.String())
	}
	e.json("DELETE", e.path("/linear"), "bob", "", 403)
	e.do("DELETE", e.path("/linear"), "alice", "")
	if st := e.json("GET", e.path("/linear"), "alice", "", 200); st["connected"] != false {
		t.Fatalf("still connected: %v", st)
	}
}

func TestIntakeListsEverySourceMarksLinkedIssuesAndSurvivesAFailingOne(t *testing.T) {
	intakeLinear(t)
	down := false
	jira := intakeJira(t, &down)
	e := newIntakeEnv(t, true)
	e.json("PUT", e.path("/linear"), "alice", `{"apiKey":"lin_api_secret_key"}`, 200)
	e.json("PUT", e.path("/jira"), "alice", fmt.Sprintf(`{"baseUrl":%q,"email":"me@acme.test","token":"jira_secret_tok","project":"PROJ"}`, jira.URL), 200)
	// #1 is already a requirement (the import).
	e.json("POST", "/api/projects/"+e.project+"/requirements/import/github", "bob", `{"label":"bug"}`, 200)

	var out IntakeList
	resp := e.do("GET", e.path(""), "carol", "")
	if resp.StatusCode != 200 {
		t.Fatalf("list: %d", resp.StatusCode)
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if len(out.Sources) != 3 || out.Sources[0].ID != "github:acme/api" || out.Sources[1].ID != "linear" || out.Sources[2].ID != "jira" {
		t.Fatalf("sources: %+v", out.Sources)
	}
	byRef := map[string]IntakeIssue{}
	for _, is := range out.Issues {
		byRef[is.Ref] = is
	}
	if len(out.Issues) != 4 || byRef["#2"].Title != "" { // the pull request is not an issue
		t.Fatalf("issues: %+v", out.Issues)
	}
	if one := byRef["#1"]; one.RequirementID == "" || one.RequirementStatus != "backlog" || one.Kind != "github_issue" || one.Repo != "acme/api" || one.Labels[0] != "bug" {
		t.Fatalf("#1: %+v", one)
	}
	if three := byRef["#3"]; three.RequirementID != "" {
		t.Fatalf("#3 should not be linked: %+v", three)
	}
	eng := byRef["ENG-7"]
	if eng.Source != "linear" || eng.Kind != "linear_issue" || eng.Repo != "acme" || eng.Author != "ann" || eng.CreatedAt == nil {
		t.Fatalf("ENG-7: %+v", eng)
	}
	if out.Issues[0].Ref != "ENG-7" { // newest first
		t.Fatalf("order: %s first", out.Issues[0].Ref)
	}
	if pj := byRef["PROJ-3"]; pj.Kind != "jira_issue" || pj.URL != jira.URL+"/browse/PROJ-3" || pj.Body != "csv is empty" {
		t.Fatalf("PROJ-3: %+v", pj)
	}

	// Jira down: its source says so, the others are listed; narrowing by source reads one.
	down = true
	out = IntakeList{}
	_ = json.NewDecoder(e.do("GET", e.path(""), "bob", "").Body).Decode(&out)
	if out.Sources[2].Error == "" || out.Sources[2].Count != 0 || len(out.Issues) != 3 {
		t.Fatalf("with jira down: %+v", out)
	}
	out = IntakeList{}
	_ = json.NewDecoder(e.do("GET", e.path("?source=linear"), "bob", "").Body).Decode(&out)
	if len(out.Sources) != 1 || len(out.Issues) != 1 || out.Issues[0].Ref != "ENG-7" {
		t.Fatalf("narrowed: %+v", out)
	}
	e.json("GET", e.path(""), "dave", "", 404)
}

func TestIntakeWithoutAGitHubAppSaysWhyTheRepositoryIsEmpty(t *testing.T) {
	e := newIntakeEnv(t, false)
	repo := "https://github.com/acme/api"
	if _, err := e.tm.UpdateProject(e.ctx, e.project, store.ProjectPatch{RepoURL: &repo}); err != nil {
		t.Fatal(err)
	}
	var out IntakeList
	_ = json.NewDecoder(e.do("GET", e.path(""), "bob", "").Body).Decode(&out)
	if len(out.Sources) != 1 || !strings.Contains(out.Sources[0].Error, "GitHub App") || out.Issues == nil {
		t.Fatalf("list: %+v", out)
	}
}

func TestInvestigateCreatesOrReusesTheRequirementAndStartsASession(t *testing.T) {
	intakeLinear(t)
	e := newIntakeEnv(t, true)
	body := `{"kind":"linear_issue","repo":"acme","id":"ENG-7","title":"Slow search","body":"p99 is 4s","url":"https://linear.app/acme/issue/ENG-7","labels":["perf"]}`
	e.json("POST", e.path("/investigate"), "carol", body, 403)
	e.json("POST", e.path("/investigate"), "bob", `{"kind":"linear_issue","title":"no key"}`, 400)
	e.json("POST", e.path("/investigate"), "bob", `{"kind":"tapd_story","repo":"1","id":"2","title":"x"}`, 400)
	e.json("POST", e.path("/investigate"), "bob", `{"kind":"linear_issue","repo":"acme","id":"ENG-8","title":"x","url":"javascript:alert(1)"}`, 400)

	inv := e.json("POST", e.path("/investigate"), "bob", body, 201)
	sid, rid := inv["sessionId"].(string), inv["requirementId"].(string)
	if sid == "" || rid == "" || inv["created"] != true {
		t.Fatalf("investigate: %v", inv)
	}
	req := inv["requirement"].(map[string]any)
	if req["status"] != "in_progress" || len(req["threadIds"].([]any)) != 1 || req["source"].(map[string]any)["kind"] != "linear_issue" {
		t.Fatalf("requirement: %v", req)
	}
	th := e.json("GET", "/api/threads/"+sid, "carol", "", 200)
	if th["projectId"] != e.project {
		t.Fatalf("thread: %v", th)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		e.mu.Lock()
		got := strings.Join(e.prompts, "\n")
		e.mu.Unlock()
		if strings.Contains(got, "Investigate issue ENG-7: Slow search") && strings.Contains(got, "p99 is 4s") && strings.Contains(got, "https://linear.app/acme/issue/ENG-7") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the agent never saw the issue: %s", got)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Again (another person): bob is already on it, so the check stops it (409) until alice acknowledges what it found;
	// then the same requirement gets a second session.
	conflict := e.json("POST", e.path("/investigate"), "alice", body, 409)
	related := conflict["related"].(map[string]any)
	if related["verdict"] != "duplicate" || related["related"].([]any)[0].(map[string]any)["item"].(map[string]any)["id"] != sid {
		t.Fatalf("related: %v", related)
	}
	acked := strings.TrimSuffix(body, "}") + `,"acknowledged":` + strconv.Quote(related["token"].(string)) + "}"
	again := e.json("POST", e.path("/investigate"), "alice", acked, 201)
	if again["requirementId"] != rid || again["created"] != false || again["sessionId"] == sid {
		t.Fatalf("again: %v", again)
	}
	if n := len(again["requirement"].(map[string]any)["threadIds"].([]any)); n != 2 {
		t.Fatalf("%d sessions linked", n)
	}

	// A GitHub issue is linked in the list afterwards.
	e.json("POST", e.path("/investigate"), "bob", `{"kind":"github_issue","repo":"acme/api","number":3,"title":"Feature","url":"https://github.com/acme/api/issues/3"}`, 201)
	var out IntakeList
	_ = json.NewDecoder(e.do("GET", e.path(""), "bob", "").Body).Decode(&out)
	for _, is := range out.Issues {
		if is.Ref == "#3" && (is.RequirementID == "" || is.RequirementStatus != "in_progress" || len(is.ThreadIDs) != 1) {
			t.Fatalf("#3 after investigate: %+v", is)
		}
	}
}
