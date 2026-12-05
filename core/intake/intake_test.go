package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func fakeLinear(t *testing.T, pages int) (*httptest.Server, *[]map[string]any) {
	t.Helper()
	var seen []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "lin_api_good" {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"errors":[{"message":"Authentication required, not authenticated","extensions":{"code":"AUTHENTICATION_ERROR"}}]}`))
			return
		}
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		seen = append(seen, body.Variables)
		if strings.Contains(body.Query, "viewer") {
			nodes := `[{"key":"ENG"}]`
			if f, _ := body.Variables["filter"].(map[string]any); f != nil {
				if k, _ := f["key"].(map[string]any); k != nil && k["eqIgnoreCase"] != "eng" && k["eqIgnoreCase"] != "ENG" {
					nodes = `[]`
				}
			}
			_, _ = fmt.Fprintf(w, `{"data":{"viewer":{"organization":{"urlKey":"acme"}},"teams":{"nodes":%s}}}`, nodes)
			return
		}
		after, _ := body.Variables["after"].(string)
		switch {
		case after == "" && pages > 1:
			_, _ = w.Write([]byte(`{"data":{"issues":{"nodes":[{"identifier":"ENG-2","title":"Crash","description":"stack","url":"https://linear.app/acme/issue/ENG-2","createdAt":"2026-11-02T10:00:00Z","creator":{"displayName":"ann","name":"Ann B"},"labels":{"nodes":[{"name":"bug"}]}}],"pageInfo":{"hasNextPage":true,"endCursor":"c1"}}}}`))
		default:
			_, _ = w.Write([]byte(`{"data":{"issues":{"nodes":[{"identifier":"ENG-1","title":"Docs","description":"","url":"https://linear.app/acme/issue/ENG-1","createdAt":"2026-10-01T10:00:00Z","creator":null,"labels":{"nodes":[]}}],"pageInfo":{"hasNextPage":false,"endCursor":""}}}}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func TestLinearListsOpenIssuesAcrossPagesWithTheTeamFilter(t *testing.T) {
	srv, seen := fakeLinear(t, 2)
	l := &Linear{Endpoint: srv.URL, Cfg: LinearConfig{APIKey: "lin_api_good", Team: "ENG"}}
	if err := l.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if l.Scope() != "acme" || l.Source() != "linear_issue" {
		t.Fatalf("scope %q source %q", l.Scope(), l.Source())
	}
	got, err := l.OpenIssues(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Key != "ENG-2" || got[0].Author != "ann" || got[0].Labels[0] != "bug" || got[0].CreatedAt.IsZero() || got[1].Key != "ENG-1" || got[1].Author != "" {
		t.Fatalf("issues = %+v", got)
	}
	last := (*seen)[len(*seen)-1]
	filter, _ := json.Marshal(last["filter"])
	if !strings.Contains(string(filter), `"nin":["completed","canceled"]`) || !strings.Contains(string(filter), `"eqIgnoreCase":"ENG"`) || last["after"] != "c1" {
		t.Fatalf("variables = %v", last)
	}
	// max caps the list
	if got, _ := l.OpenIssues(context.Background(), 1); len(got) != 1 {
		t.Fatalf("max 1 = %d", len(got))
	}
}

func TestLinearRefusedKeyAndUnknownTeam(t *testing.T) {
	srv, _ := fakeLinear(t, 1)
	bad := &Linear{Endpoint: srv.URL, Cfg: LinearConfig{APIKey: "lin_api_bad"}}
	if err := bad.Check(context.Background()); !errors.Is(err, ErrAuth) {
		t.Fatalf("bad key: %v", err)
	}
	if _, err := bad.OpenIssues(context.Background(), 5); !errors.Is(err, ErrAuth) || strings.Contains(err.Error(), "lin_api_bad") {
		t.Fatalf("bad key list: %v", err)
	}
	noTeam := &Linear{Endpoint: srv.URL, Cfg: LinearConfig{APIKey: "lin_api_good", Team: "OPS"}}
	if err := noTeam.Check(context.Background()); !errors.Is(err, ErrNoTeam) {
		t.Fatalf("unknown team: %v", err)
	}
	if !ValidLinearTeam("") || !ValidLinearTeam("ENG") || ValidLinearTeam("a b") {
		t.Fatal("team validation")
	}
}

func fakeJira(t *testing.T, cloud bool) (*httptest.Server, *[]string) {
	t.Helper()
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cloud {
			if u, p, ok := r.BasicAuth(); !ok || u != "me@acme.test" || p != "jira_tok" {
				w.WriteHeader(401)
				return
			}
		} else if r.Header.Get("Authorization") != "Bearer dc_pat" {
			w.WriteHeader(401)
			return
		}
		api := "/rest/api/2"
		if cloud {
			api = "/rest/api/3"
		}
		switch r.URL.Path {
		case api + "/myself":
			_, _ = w.Write([]byte(`{"accountId":"1"}`))
		case api + "/project/PROJ":
			_, _ = w.Write([]byte(`{"key":"PROJ"}`))
		case api + "/project/NOPE":
			w.WriteHeader(404)
		case api + "/search/jql":
			queries = append(queries, r.URL.RawQuery)
			if r.URL.Query().Get("nextPageToken") == "" {
				_, _ = w.Write([]byte(`{"issues":[{"key":"PROJ-2","fields":{"summary":"Crash","labels":["bug"],"created":"2026-11-02T10:00:00.000+0000","reporter":{"displayName":"Ann"},"description":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"It "},{"type":"text","text":"breaks"}]},{"type":"bulletList","content":[{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"step one"}]}]}]}]}}}],"nextPageToken":"n1","isLast":false}`))
				return
			}
			_, _ = w.Write([]byte(`{"issues":[{"key":"PROJ-1","fields":{"summary":"Docs","labels":[],"created":"2026-10-01T10:00:00.000+0000","description":null}}],"isLast":true}`))
		case api + "/search":
			queries = append(queries, r.URL.RawQuery)
			_, _ = w.Write([]byte(`{"total":1,"issues":[{"key":"PROJ-9","fields":{"summary":"DC issue","labels":["ops"],"created":"2026-11-02T10:00:00.000+0100","description":"plain text"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &queries
}

func TestJiraCloudPagesWithTokensAndFlattensTheDocument(t *testing.T) {
	srv, queries := fakeJira(t, true)
	j := &Jira{Cfg: JiraConfig{BaseURL: srv.URL + "/", Email: "me@acme.test", Token: "jira_tok", Project: "PROJ"}}
	if err := j.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err := j.OpenIssues(context.Background(), 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Key != "PROJ-2" || got[0].Author != "Ann" || got[0].URL != srv.URL+"/browse/PROJ-2" || got[0].CreatedAt.IsZero() {
		t.Fatalf("issues = %+v", got)
	}
	if !strings.Contains(got[0].Body, "It breaks") || !strings.Contains(got[0].Body, "- step one") || got[1].Body != "" {
		t.Fatalf("body = %q / %q", got[0].Body, got[1].Body)
	}
	if !strings.Contains((*queries)[0], "statusCategory") || !strings.Contains((*queries)[1], "nextPageToken=n1") {
		t.Fatalf("queries = %v", *queries)
	}
	if j.Scope() == "jira" || j.Source() != "jira_issue" {
		t.Fatalf("scope %q", j.Scope())
	}
}

func TestJiraDataCenterUsesBearerAndV2AndCustomJQL(t *testing.T) {
	srv, queries := fakeJira(t, false)
	j := &Jira{Cfg: JiraConfig{BaseURL: srv.URL, Token: "dc_pat", Project: "PROJ", JQL: "project = PROJ AND labels = ops"}}
	got, err := j.OpenIssues(context.Background(), 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Body != "plain text" || got[0].Labels[0] != "ops" || got[0].CreatedAt.IsZero() {
		t.Fatalf("issues = %+v", got)
	}
	if !strings.Contains((*queries)[0], "labels+%3D+ops") {
		t.Fatalf("query = %s", (*queries)[0])
	}
	bad := &Jira{Cfg: JiraConfig{BaseURL: srv.URL, Token: "wrong", Project: "PROJ"}}
	if err := bad.Check(context.Background()); !errors.Is(err, ErrAuth) {
		t.Fatalf("bad token: %v", err)
	}
	missing := &Jira{Cfg: JiraConfig{BaseURL: srv.URL, Token: "dc_pat", Project: "NOPE"}}
	var se *StatusError
	if err := missing.Check(context.Background()); !errors.As(err, &se) || se.Status != 404 {
		t.Fatalf("missing project: %v", err)
	}
	if !ValidJiraProject("PROJ") || ValidJiraProject("proj") || ValidJiraProject(`P" OR 1=1`) {
		t.Fatal("project validation")
	}
}

func TestClipKeepsUTF8(t *testing.T) {
	s := strings.Repeat("é", MaxBody)
	c := clip(s)
	if !strings.HasSuffix(c, "[truncated]") || !json.Valid([]byte(`"`+strings.TrimSuffix(c, "\n\n[truncated]")+`"`)) {
		t.Fatal("clip broke a rune")
	}
}
