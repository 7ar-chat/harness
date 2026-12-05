package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/7ar-chat/harness/core/requirements"
)

// LinearEndpoint is Linear's GraphQL API.
const LinearEndpoint = "https://api.linear.app/graphql"

// LinearConfig connects one Linear workspace. APIKey is a personal API key (Settings, Security & access); Team
// narrows the list to one team by its key ("ENG"); empty lists the issues of every team the key can see.
type LinearConfig struct {
	APIKey string `json:"apiKey"`
	Team   string `json:"team,omitempty"`
	// Workspace is the url key of the organization, learned on Check ("acme" of linear.app/acme); it scopes the keys.
	Workspace string `json:"workspace,omitempty"`
}

var linearTeam = regexp.MustCompile(`^[A-Za-z0-9_]{1,20}$`)

// ValidLinearTeam reports whether t is empty or shaped like a Linear team key.
func ValidLinearTeam(t string) bool { return t == "" || linearTeam.MatchString(t) }

// Linear reads open issues of a Linear workspace.
type Linear struct {
	HTTP *http.Client
	Cfg  LinearConfig
	// Endpoint overrides LinearEndpoint (tests).
	Endpoint string
}

var _ Provider = (*Linear)(nil)

func (l *Linear) Source() string { return requirements.SourceLinearIssue }

// Scope is the workspace url key, or "linear" before Check learned it.
func (l *Linear) Scope() string {
	if l.Cfg.Workspace != "" {
		return l.Cfg.Workspace
	}
	return "linear"
}

type gqlError struct {
	Message    string `json:"message"`
	Extensions struct {
		Code string `json:"code"`
	} `json:"extensions"`
}

func (l *Linear) query(ctx context.Context, q string, vars map[string]any, out any) error {
	ep := l.Endpoint
	if ep == "" {
		ep = LinearEndpoint
	}
	payload, _ := json.Marshal(map[string]any{"query": q, "variables": vars})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	// A personal API key goes as is; an OAuth token needs the Bearer prefix.
	key := strings.TrimSpace(l.Cfg.APIKey)
	if strings.HasPrefix(key, "lin_oauth_") {
		key = "Bearer " + key
	}
	req.Header.Set("Authorization", key)
	body, err := do(l.HTTP, req, "linear")
	var se *StatusError
	if err != nil && !errors.As(err, &se) {
		return err
	}
	var env struct {
		Data   json.RawMessage `json:"data"`
		Errors []gqlError      `json:"errors"`
	}
	if jerr := json.Unmarshal(body, &env); jerr != nil {
		if err != nil {
			return err
		}
		return fmt.Errorf("linear: bad answer: %w", jerr)
	}
	if len(env.Errors) > 0 {
		for _, e := range env.Errors {
			if e.Extensions.Code == "AUTHENTICATION_ERROR" || strings.Contains(strings.ToLower(e.Message), "authentication") {
				return ErrAuth
			}
		}
		return fmt.Errorf("linear: %s", clipLine(env.Errors[0].Message))
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(env.Data, out)
}

func clipLine(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// Check verifies the key and learns the workspace url key; with a team, it checks the team exists.
func (l *Linear) Check(ctx context.Context) error {
	var out struct {
		Viewer struct {
			Organization struct {
				URLKey string `json:"urlKey"`
			} `json:"organization"`
		} `json:"viewer"`
		Teams struct {
			Nodes []struct {
				Key string `json:"key"`
			} `json:"nodes"`
		} `json:"teams"`
	}
	vars := map[string]any{"filter": map[string]any{}}
	if l.Cfg.Team != "" {
		vars["filter"] = map[string]any{"key": map[string]any{"eqIgnoreCase": l.Cfg.Team}}
	}
	if err := l.query(ctx, `query($filter: TeamFilter) { viewer { organization { urlKey } } teams(filter: $filter, first: 1) { nodes { key } } }`, vars, &out); err != nil {
		return err
	}
	if l.Cfg.Team != "" && len(out.Teams.Nodes) == 0 {
		return ErrNoTeam
	}
	l.Cfg.Workspace = out.Viewer.Organization.URLKey
	return nil
}

// ErrNoTeam is a configured team key the API key cannot see.
var ErrNoTeam = errors.New("linear: no such team")

const linearIssues = `query($first: Int!, $after: String, $filter: IssueFilter) {
  issues(first: $first, after: $after, filter: $filter, orderBy: createdAt) {
    nodes { identifier title description url createdAt creator { displayName name } labels { nodes { name } } }
    pageInfo { hasNextPage endCursor }
  }
}`

// OpenIssues lists the issues whose workflow state is not completed or canceled.
func (l *Linear) OpenIssues(ctx context.Context, max int) ([]Issue, error) {
	filter := map[string]any{"state": map[string]any{"type": map[string]any{"nin": []string{"completed", "canceled"}}}}
	if l.Cfg.Team != "" {
		filter["team"] = map[string]any{"key": map[string]any{"eqIgnoreCase": l.Cfg.Team}}
	}
	var out []Issue
	var after any
	for page := 0; len(out) < max && page < 10; page++ {
		var res struct {
			Issues struct {
				Nodes []struct {
					Identifier  string    `json:"identifier"`
					Title       string    `json:"title"`
					Description string    `json:"description"`
					URL         string    `json:"url"`
					CreatedAt   time.Time `json:"createdAt"`
					Creator     *struct {
						DisplayName string `json:"displayName"`
						Name        string `json:"name"`
					} `json:"creator"`
					Labels struct {
						Nodes []struct {
							Name string `json:"name"`
						} `json:"nodes"`
					} `json:"labels"`
				} `json:"nodes"`
				PageInfo struct {
					HasNextPage bool   `json:"hasNextPage"`
					EndCursor   string `json:"endCursor"`
				} `json:"pageInfo"`
			} `json:"issues"`
		}
		vars := map[string]any{"first": min(50, max-len(out)), "after": after, "filter": filter}
		if err := l.query(ctx, linearIssues, vars, &res); err != nil {
			return nil, err
		}
		for _, n := range res.Issues.Nodes {
			is := Issue{Key: n.Identifier, Title: n.Title, Body: clip(n.Description), URL: n.URL, CreatedAt: n.CreatedAt}
			if n.Creator != nil {
				is.Author = firstNonEmpty(n.Creator.DisplayName, n.Creator.Name)
			}
			for _, lb := range n.Labels.Nodes {
				is.Labels = append(is.Labels, lb.Name)
			}
			out = append(out, is)
		}
		if !res.Issues.PageInfo.HasNextPage || res.Issues.PageInfo.EndCursor == "" {
			break
		}
		after = res.Issues.PageInfo.EndCursor
	}
	if len(out) > max {
		out = out[:max]
	}
	return out, nil
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
