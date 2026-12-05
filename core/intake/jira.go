package intake

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/7ar-chat/harness/core/requirements"
)

// JiraConfig connects one Jira project.
//
// Jira Cloud: BaseURL is the site ("https://acme.atlassian.net"), Email the account and Token an API token
// (id.atlassian.com, Security, API tokens); the client uses REST v3 and its /search/jql endpoint.
// Jira Data Center / Server: leave Email empty and give a personal access token; the client sends it as a Bearer
// token and uses REST v2.
//
// Project is the project key ("PROJ"). JQL replaces the default query
// (project = KEY AND statusCategory != Done ORDER BY created DESC) when set.
type JiraConfig struct {
	BaseURL string `json:"baseUrl"`
	Email   string `json:"email,omitempty"`
	Token   string `json:"token"`
	Project string `json:"project"`
	JQL     string `json:"jql,omitempty"`
}

var jiraProject = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,49}$`)

// ValidJiraProject reports whether k is shaped like a Jira project key.
func ValidJiraProject(k string) bool { return jiraProject.MatchString(k) }

// Cloud reports whether the configuration is for Jira Cloud (email and API token).
func (c JiraConfig) Cloud() bool { return c.Email != "" }

// Query is the JQL the client runs.
func (c JiraConfig) Query() string {
	if q := strings.TrimSpace(c.JQL); q != "" {
		return q
	}
	return `project = "` + c.Project + `" AND statusCategory != Done ORDER BY created DESC`
}

// Jira reads open issues of a Jira project.
type Jira struct {
	HTTP *http.Client
	Cfg  JiraConfig
}

var _ Provider = (*Jira)(nil)

func (j *Jira) Source() string { return requirements.SourceJiraIssue }

// Scope is the site's host: issue keys are unique per site.
func (j *Jira) Scope() string {
	if u, err := url.Parse(j.Cfg.BaseURL); err == nil && u.Host != "" {
		return strings.ToLower(u.Host)
	}
	return "jira"
}

func (j *Jira) api() string {
	if j.Cfg.Cloud() {
		return "/rest/api/3"
	}
	return "/rest/api/2"
}

func (j *Jira) get(ctx context.Context, path string, q url.Values, out any) error {
	u := strings.TrimRight(j.Cfg.BaseURL, "/") + j.api() + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	if j.Cfg.Cloud() {
		req.SetBasicAuth(j.Cfg.Email, j.Cfg.Token)
	} else {
		req.Header.Set("Authorization", "Bearer "+j.Cfg.Token)
	}
	body, err := do(j.HTTP, req, "jira")
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}

// Check verifies the credentials (who am I) and that the project is visible.
func (j *Jira) Check(ctx context.Context) error {
	var me struct {
		AccountID string `json:"accountId"`
		Name      string `json:"name"`
	}
	if err := j.get(ctx, "/myself", nil, &me); err != nil {
		return err
	}
	var p struct {
		Key string `json:"key"`
	}
	return j.get(ctx, "/project/"+url.PathEscape(j.Cfg.Project), nil, &p)
}

type jiraIssue struct {
	Key    string `json:"key"`
	Fields struct {
		Summary     string          `json:"summary"`
		Description json.RawMessage `json:"description"`
		Labels      []string        `json:"labels"`
		Created     string          `json:"created"`
		Reporter    *struct {
			DisplayName string `json:"displayName"`
		} `json:"reporter"`
	} `json:"fields"`
}

const jiraFields = "summary,description,labels,reporter,created"

// OpenIssues runs the project's query, newest first.
func (j *Jira) OpenIssues(ctx context.Context, max int) ([]Issue, error) {
	var raw []jiraIssue
	if j.Cfg.Cloud() {
		// Cloud: /search/jql pages with nextPageToken (the offset search is gone there).
		token := ""
		for page := 0; len(raw) < max && page < 10; page++ {
			q := url.Values{"jql": {j.Cfg.Query()}, "fields": {jiraFields}, "maxResults": {strconv.Itoa(min(100, max-len(raw)))}}
			if token != "" {
				q.Set("nextPageToken", token)
			}
			var res struct {
				Issues        []jiraIssue `json:"issues"`
				NextPageToken string      `json:"nextPageToken"`
				IsLast        bool        `json:"isLast"`
			}
			if err := j.get(ctx, "/search/jql", q, &res); err != nil {
				return nil, err
			}
			raw = append(raw, res.Issues...)
			if res.IsLast || res.NextPageToken == "" || len(res.Issues) == 0 {
				break
			}
			token = res.NextPageToken
		}
	} else {
		for page := 0; len(raw) < max && page < 10; page++ {
			q := url.Values{"jql": {j.Cfg.Query()}, "fields": {jiraFields}, "startAt": {strconv.Itoa(len(raw))}, "maxResults": {strconv.Itoa(min(100, max-len(raw)))}}
			var res struct {
				Issues []jiraIssue `json:"issues"`
				Total  int         `json:"total"`
			}
			if err := j.get(ctx, "/search", q, &res); err != nil {
				return nil, err
			}
			raw = append(raw, res.Issues...)
			if len(res.Issues) == 0 || len(raw) >= res.Total {
				break
			}
		}
	}
	if len(raw) > max {
		raw = raw[:max]
	}
	base := strings.TrimRight(j.Cfg.BaseURL, "/")
	out := make([]Issue, 0, len(raw))
	for _, r := range raw {
		is := Issue{Key: r.Key, Title: r.Fields.Summary, Body: clip(jiraText(r.Fields.Description)), URL: base + "/browse/" + url.PathEscape(r.Key), Labels: r.Fields.Labels}
		if r.Fields.Reporter != nil {
			is.Author = r.Fields.Reporter.DisplayName
		}
		if t, err := time.Parse("2006-01-02T15:04:05.000-0700", r.Fields.Created); err == nil {
			is.CreatedAt = t
		} else if t, err := time.Parse(time.RFC3339, r.Fields.Created); err == nil {
			is.CreatedAt = t
		}
		out = append(out, is)
	}
	return out, nil
}

// jiraText is the plain text of a description: a string (REST v2) or an Atlassian Document (REST v3).
func jiraText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var doc adfNode
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	var b strings.Builder
	doc.write(&b)
	return strings.TrimSpace(b.String())
}

type adfNode struct {
	Type    string    `json:"type"`
	Text    string    `json:"text"`
	Content []adfNode `json:"content"`
}

func (n adfNode) write(b *strings.Builder) {
	switch n.Type {
	case "text":
		b.WriteString(n.Text)
		return
	case "hardBreak":
		b.WriteString("\n")
		return
	case "listItem":
		b.WriteString("- ")
	case "codeBlock":
		b.WriteString("```\n")
	}
	for _, c := range n.Content {
		c.write(b)
	}
	switch n.Type {
	case "codeBlock":
		b.WriteString("\n```\n\n")
	case "paragraph", "heading", "blockquote":
		b.WriteString("\n\n")
	}
}
