package product

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/7ar-chat/harness/core/factory"
	"github.com/7ar-chat/harness/core/githost"
	"github.com/7ar-chat/harness/core/intake"
	"github.com/7ar-chat/harness/core/netguard"
	"github.com/7ar-chat/harness/core/projdata"
	"github.com/7ar-chat/harness/core/requirements"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/work"
	"github.com/7ar-chat/harness/sdk"
)

// Intake: the open issues of everything a project tracks work in, in one list, each with an Investigate button that
// starts a session on it. The sources are the project's repositories (GitHub through the App; GitLab and Gitea
// through the registered host and the caller's token) and, when the owner connected them, one Linear workspace and
// one Jira project. The Linear and Jira credentials are sealed with the server key in core/projdata, as TAPD's are,
// and never returned or logged. Served when Options.Requirements is set; the Linear and Jira settings also need
// Options.ProjectData and a SecretKey.
//
//	GET    /api/projects/{pid}/intake?source=                → IntakeList     (viewer+; source narrows to one source id)
//	POST   /api/projects/{pid}/intake/investigate {kind,repo?,number?,id?,title,body?,url?,author?,labels?}
//	                                                         → 201 IntakeInvestigation   (member)
//	GET    /api/projects/{pid}/intake/linear                 → IntakeTracker  (viewer+)
//	PUT    /api/projects/{pid}/intake/linear {apiKey?,team?} → IntakeTracker  (owner; checks the key with Linear)
//	DELETE /api/projects/{pid}/intake/linear                 → 204            (owner)
//	GET    /api/projects/{pid}/intake/jira                   → IntakeTracker  (viewer+)
//	PUT    /api/projects/{pid}/intake/jira {baseUrl,email?,token?,project,jql?} → IntakeTracker (owner; checks with Jira)
//	DELETE /api/projects/{pid}/intake/jira                   → 204            (owner)
//
// A blank key or token on save keeps the stored one (for Jira, as long as the site and email are unchanged).
// An issue is "linked" when a requirement of the project has it as its source (the requirements import, or an
// earlier Investigate); the list then carries the requirement and its sessions. Investigate creates that requirement
// when there is none, starts a session with the issue as its prompt, links the session and moves the requirement to
// in progress. With the agent factory on, the work is a factory task (so it goes through a pull request, the review
// and the project's budget); without it, a plain session. Investigate is checked like any new work first (see
// work_check.go): it answers 409 related_work when someone is already on the issue, it was done, or the team decided
// against it, unless the body carries the check's token as "acknowledged".

const (
	intakeDomain     = "harness-intake:"
	intakeMaxPer     = 100
	intakeTimeout    = 25 * time.Second
	linearSecretKind = "linear"
	jiraSecretKind   = "jira"
)

// linearEndpoint is Linear's API (a test points it at a fake).
var linearEndpoint = intake.LinearEndpoint

// IntakeSource is one place issues come from. ID is what the list's source filter takes.
type IntakeSource struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"` // github, gitlab, gitea, linear, jira
	Label string `json:"label"`
	Count int    `json:"count"`
	// Error is why the source could not be read this time (the other sources are still listed).
	Error string `json:"error,omitempty"`
}

// IntakeIssue is an open issue of a source, with the requirement it is linked to, if any.
type IntakeIssue struct {
	Source    string     `json:"source"`
	Kind      string     `json:"kind"` // the requirements.Origin kind
	Repo      string     `json:"repo"`
	Number    int        `json:"number,omitempty"`
	ID        string     `json:"id,omitempty"`
	Ref       string     `json:"ref"` // "#12", "ENG-12"
	Title     string     `json:"title"`
	Body      string     `json:"body,omitempty"`
	URL       string     `json:"url,omitempty"`
	Author    string     `json:"author,omitempty"`
	Labels    []string   `json:"labels"`
	CreatedAt *time.Time `json:"createdAt,omitempty"`
	// RequirementID, RequirementStatus and ThreadIDs are set when the issue is linked to a requirement.
	RequirementID     string   `json:"requirementId,omitempty"`
	RequirementStatus string   `json:"requirementStatus,omitempty"`
	ThreadIDs         []string `json:"threadIds,omitempty"`
}

// IntakeList is the answer of GET /intake.
type IntakeList struct {
	Sources []IntakeSource `json:"sources"`
	Issues  []IntakeIssue  `json:"issues"`
}

// IntakeInvestigation is the answer of Investigate: the factory task it started (when the factory is on), else the
// session.
type IntakeInvestigation struct {
	RequirementID string                   `json:"requirementId"`
	SessionID     string                   `json:"sessionId,omitempty"`
	TaskID        string                   `json:"taskId,omitempty"`
	Created       bool                     `json:"created"` // the requirement is new
	Requirement   requirements.Requirement `json:"requirement"`
}

// IntakeTracker is what the page may know about a Linear or Jira connection: never a secret.
type IntakeTracker struct {
	Kind      string `json:"kind"`
	Connected bool   `json:"connected"`
	// Available is false when this server cannot keep the credentials (no secret key or no project data store).
	Available bool `json:"available"`
	HasToken  bool `json:"hasToken,omitempty"`
	// Linear
	Team      string `json:"team,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	// Jira
	BaseURL string `json:"baseUrl,omitempty"`
	Email   string `json:"email,omitempty"`
	Project string `json:"project,omitempty"`
	JQL     string `json:"jql,omitempty"`
}

func (s *server) routeIntake() error {
	if s.opt.Requirements == nil {
		return nil
	}
	if s.digestStore() != nil && len(s.opt.SecretKey) > 0 {
		b, err := newSecretBoxFor(intakeDomain, s.opt.SecretKey)
		if err != nil {
			return err
		}
		s.intakeBox = b
	}
	s.Route("GET /projects/{pid}/intake", s.listIntake)
	s.Route("POST /projects/{pid}/intake/investigate", s.investigateIssue)
	s.Route("GET /projects/{pid}/intake/{tracker}", s.getIntakeTracker)
	s.Route("PUT /projects/{pid}/intake/{tracker}", s.putIntakeTracker)
	s.Route("DELETE /projects/{pid}/intake/{tracker}", s.deleteIntakeTracker)
	return nil
}

// ---- tracker settings ----

func trackerKind(w http.ResponseWriter, r *http.Request) (string, bool) {
	switch k := r.PathValue("tracker"); k {
	case linearSecretKind, jiraSecretKind:
		return k, true
	}
	writeError(w, http.StatusNotFound, "not_found", "Not found.")
	return "", false
}

// trackerConfig loads a tracker's sealed configuration into out; false when none is stored or it cannot be read.
func (s *server) trackerConfig(ctx context.Context, project, kind string, out any) (bool, error) {
	if s.intakeBox == nil {
		return false, nil
	}
	sealed, err := s.digestStore().GetSecret(ctx, project, kind)
	if errors.Is(err, projdata.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	plain, err := s.intakeBox.open(sealed)
	if err != nil {
		slog.Warn("intake: the stored credentials cannot be read; connect again", "project", project, "tracker", kind)
		return false, nil
	}
	return json.Unmarshal(plain, out) == nil, nil
}

func (s *server) trackerHTTP() *http.Client {
	allow := s.opt.ProjectData != nil && s.opt.ProjectData.TapdAllowPrivate
	return &http.Client{Transport: netguard.Transport(allow), Timeout: 30 * time.Second, CheckRedirect: netguard.SafeCheckRedirect}
}

func (s *server) linearClient(cfg intake.LinearConfig) *intake.Linear {
	return &intake.Linear{HTTP: s.trackerHTTP(), Cfg: cfg, Endpoint: linearEndpoint}
}

func (s *server) jiraClient(cfg intake.JiraConfig) *intake.Jira {
	return &intake.Jira{HTTP: s.trackerHTTP(), Cfg: cfg}
}

func linearStatus(cfg intake.LinearConfig, connected, available bool) IntakeTracker {
	t := IntakeTracker{Kind: linearSecretKind, Available: available}
	if connected {
		t.Connected, t.HasToken, t.Team, t.Workspace = true, cfg.APIKey != "", cfg.Team, cfg.Workspace
	}
	return t
}

func jiraStatus(cfg intake.JiraConfig, connected, available bool) IntakeTracker {
	t := IntakeTracker{Kind: jiraSecretKind, Available: available}
	if connected {
		t.Connected, t.HasToken, t.BaseURL, t.Email, t.Project, t.JQL = true, cfg.Token != "", cfg.BaseURL, cfg.Email, cfg.Project, cfg.JQL
	}
	return t
}

func (s *server) trackerStatus(ctx context.Context, project, kind string) (IntakeTracker, error) {
	avail := s.intakeBox != nil
	if kind == linearSecretKind {
		var cfg intake.LinearConfig
		ok, err := s.trackerConfig(ctx, project, kind, &cfg)
		return linearStatus(cfg, ok, avail), err
	}
	var cfg intake.JiraConfig
	ok, err := s.trackerConfig(ctx, project, kind, &cfg)
	return jiraStatus(cfg, ok, avail), err
}

func (s *server) getIntakeTracker(w http.ResponseWriter, r *http.Request, c Caller) {
	kind, ok := trackerKind(w, r)
	if !ok {
		return
	}
	p, _, ok := s.project(w, r, c, store.RoleViewer)
	if !ok {
		return
	}
	st, err := s.trackerStatus(r.Context(), p.ID, kind)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *server) putIntakeTracker(w http.ResponseWriter, r *http.Request, c Caller) {
	kind, ok := trackerKind(w, r)
	if !ok {
		return
	}
	p, _, ok := s.project(w, r, c, store.RoleOwner)
	if !ok {
		return
	}
	if s.intakeBox == nil {
		writeError(w, http.StatusConflict, "no_secret_key", "This server has no secret key, so it cannot keep tracker credentials.")
		return
	}
	bad := func(msg string) { writeError(w, http.StatusBadRequest, "invalid_request", msg) }
	var (
		plain []byte
		out   IntakeTracker
		check func(context.Context) error
	)
	if kind == linearSecretKind {
		var b struct {
			APIKey string `json:"apiKey"`
			Team   string `json:"team"`
		}
		if !decode(w, r, &b) {
			return
		}
		cfg := intake.LinearConfig{APIKey: strings.TrimSpace(b.APIKey), Team: strings.ToUpper(strings.TrimSpace(b.Team))}
		if cfg.APIKey == "" {
			var prev intake.LinearConfig
			if had, err := s.trackerConfig(r.Context(), p.ID, kind, &prev); err != nil {
				fail(w, err)
				return
			} else if had {
				cfg.APIKey = prev.APIKey
			}
		}
		switch {
		case cfg.APIKey == "":
			bad("Give a Linear API key (Settings, Security & access, Personal API keys).")
			return
		case len(cfg.APIKey) > 500 || strings.ContainsAny(cfg.APIKey, " \r\n\x00"):
			bad("That API key does not look right.")
			return
		case !intake.ValidLinearTeam(cfg.Team):
			bad("The team is the short key of a Linear team, such as ENG (letters and digits).")
			return
		}
		lc := s.linearClient(cfg)
		check = func(ctx context.Context) error {
			if err := lc.Check(ctx); err != nil {
				return err
			}
			plain, _ = json.Marshal(lc.Cfg) // Check learned the workspace
			out = linearStatus(lc.Cfg, true, true)
			return nil
		}
	} else {
		var b struct {
			BaseURL string `json:"baseUrl"`
			Email   string `json:"email"`
			Token   string `json:"token"`
			Project string `json:"project"`
			JQL     string `json:"jql"`
		}
		if !decode(w, r, &b) {
			return
		}
		base, err := checkBaseURL(b.BaseURL, s.opt.ProjectData != nil && s.opt.ProjectData.TapdAllowPrivate, "https://your-site.atlassian.net")
		if err != nil {
			bad(err.Error())
			return
		}
		cfg := intake.JiraConfig{BaseURL: base, Email: strings.TrimSpace(b.Email), Token: strings.TrimSpace(b.Token), Project: strings.ToUpper(strings.TrimSpace(b.Project)), JQL: strings.TrimSpace(b.JQL)}
		if cfg.Token == "" {
			var prev intake.JiraConfig
			if had, err := s.trackerConfig(r.Context(), p.ID, kind, &prev); err != nil {
				fail(w, err)
				return
			} else if had && prev.BaseURL == cfg.BaseURL && prev.Email == cfg.Email {
				cfg.Token = prev.Token
			}
		}
		switch {
		case cfg.BaseURL == "":
			bad("Give the address of the Jira site, such as https://your-site.atlassian.net")
			return
		case !intake.ValidJiraProject(cfg.Project):
			bad("The project is the key of a Jira project, such as PROJ (capital letters and digits).")
			return
		case cfg.Token == "":
			bad("Give an API token (Jira Cloud, with the account's email) or a personal access token (Jira Data Center).")
			return
		case len(cfg.Token) > 1000 || len(cfg.Email) > 200 || len(cfg.JQL) > 2000 || strings.ContainsAny(cfg.Token+cfg.Email, " \r\n\x00"):
			bad("A value is too long or has spaces or line breaks.")
			return
		}
		jc := s.jiraClient(cfg)
		check = func(ctx context.Context) error {
			if err := jc.Check(ctx); err != nil {
				return err
			}
			plain, _ = json.Marshal(cfg)
			out = jiraStatus(cfg, true, true)
			return nil
		}
	}
	if err := check(r.Context()); err != nil {
		s.trackerFailed(w, p.ID, kind, err)
		return
	}
	if err := s.digestStore().PutSecret(r.Context(), p.ID, kind, s.intakeBox.seal(plain)); err != nil {
		fail(w, err)
		return
	}
	s.note(inProject(c, p.ID), "", "intake."+kind+".connect", nil, FeedEvent{Type: "requirement.changed"})
	writeJSON(w, http.StatusOK, out)
}

func trackerName(kind string) string {
	if kind == linearSecretKind {
		return "Linear"
	}
	return "Jira"
}

// trackerMessage is a short reason a person can act on, without the tracker's own text or any credential.
func trackerMessage(kind string, err error) string {
	name := trackerName(kind)
	var se *intake.StatusError
	switch {
	case errors.Is(err, intake.ErrAuth):
		if kind == linearSecretKind {
			return "Linear refused the API key."
		}
		return "Jira refused the credentials. Check the email and API token (Cloud) or the personal access token (Data Center)."
	case errors.Is(err, intake.ErrNoTeam):
		return "Linear has no team with that key that this API key can see."
	case errors.As(err, &se) && se.Status == http.StatusNotFound && kind == jiraSecretKind:
		return "Jira did not find that project; check its key and that the account can see it."
	case errors.As(err, &se) && se.Status == http.StatusBadRequest && kind == jiraSecretKind:
		return "Jira refused the query; check the JQL."
	case errors.As(err, &se):
		return fmt.Sprintf("%s answered with status %d.", name, se.Status)
	}
	return name + " could not be reached; try again."
}

func (s *server) trackerFailed(w http.ResponseWriter, project, kind string, err error) {
	slog.Warn("intake: tracker request failed", "project", project, "tracker", kind, "error", harness.RedactSecrets(err.Error()))
	status := http.StatusBadGateway
	if errors.Is(err, intake.ErrAuth) || errors.Is(err, intake.ErrNoTeam) {
		status = http.StatusBadRequest
	}
	var se *intake.StatusError
	if errors.As(err, &se) && (se.Status == http.StatusNotFound || se.Status == http.StatusBadRequest) {
		status = http.StatusBadRequest
	}
	writeError(w, status, "tracker_error", trackerMessage(kind, err))
}

func (s *server) deleteIntakeTracker(w http.ResponseWriter, r *http.Request, c Caller) {
	kind, ok := trackerKind(w, r)
	if !ok {
		return
	}
	p, _, ok := s.project(w, r, c, store.RoleOwner)
	if !ok {
		return
	}
	if s.digestStore() != nil {
		if err := s.digestStore().DeleteSecret(r.Context(), p.ID, kind); err != nil {
			fail(w, err)
			return
		}
	}
	s.note(inProject(c, p.ID), "", "intake."+kind+".disconnect", nil, FeedEvent{Type: "requirement.changed"})
	w.WriteHeader(http.StatusNoContent)
}

// ---- the list ----

// intakeFetch is one source to read: fetch returns its issues or an error a person can read.
type intakeFetch struct {
	src   IntakeSource
	fetch func(ctx context.Context) ([]IntakeIssue, string)
}

// repoSources are the project's repositories as sources.
func (s *server) repoSources(ctx context.Context, c Caller, p *store.Project) []intakeFetch {
	var out []intakeFetch
	seen := map[string]bool{}
	for _, raw := range append([]string{p.RepoURL}, p.ExtraRepos...) {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		if owner, repo, gh := ParseRepo(raw); gh {
			full := owner + "/" + repo
			id := "github:" + strings.ToLower(full)
			if seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, intakeFetch{IntakeSource{ID: id, Kind: "github", Label: full}, func(ctx context.Context) ([]IntakeIssue, string) {
				switch {
				case s.opt.GitHub == nil:
					return nil, "This server has no GitHub App configured."
				case p.GitHubInstallation == 0:
					return nil, "Connect the project's GitHub repository first."
				}
				issues, err := s.opt.GitHub.OpenIssues(ctx, p.GitHubInstallation, owner, repo, "", intakeMaxPer)
				if err != nil {
					slog.Warn("intake: listing GitHub issues failed", "project", p.ID, "repo", full, "error", harness.RedactSecrets(err.Error()))
					return nil, "GitHub could not be reached or refused the request; try again."
				}
				rows := make([]IntakeIssue, 0, len(issues))
				for _, is := range issues {
					rows = append(rows, intakeRow(id, requirements.SourceGitHubIssue, full, is.Number, "", is.Title, is.Body, is.URL, is.Author, is.Labels, is.CreatedAt))
				}
				return rows, ""
			}})
			continue
		}
		ref, parsed := githost.ParseRepoURL(raw)
		if !parsed || ref.Host == "" || s.opt.GitHosts == nil {
			continue
		}
		id := "repo:" + strings.ToLower(ref.Repo())
		if seen[id] {
			continue
		}
		seen[id] = true
		src := IntakeSource{ID: id, Kind: "git", Label: ref.Repo()}
		host, err := s.opt.GitHosts.Host(ctx, ref.Host)
		if err == nil {
			src.Kind = string(host.Kind)
		}
		out = append(out, intakeFetch{src, func(ctx context.Context) ([]IntakeIssue, string) {
			if err != nil {
				return nil, ref.Host + " is not a registered git host. Ask an administrator to add it."
			}
			is, ok := harness.HostIssueSource(host, s.opt.GitHosts, s.opt.GitHosts.HTTP)
			if !ok {
				return nil, host.Name + " is a plain git host: it has no issues."
			}
			issues, err := is.OpenIssues(githost.WithLogin(ctx, c.Actor), ref.Repo(), "", intakeMaxPer)
			if err != nil {
				slog.Warn("intake: listing issues failed", "project", p.ID, "host", host.Name, "error", harness.RedactSecrets(err.Error()))
				if errors.Is(err, githost.ErrNoCredential) || strings.Contains(err.Error(), "Git access") {
					return nil, "Add a personal access token for " + host.Name + " in Profile, Git access."
				}
				return nil, host.Name + " could not be reached; try again."
			}
			rows := make([]IntakeIssue, 0, len(issues))
			for _, it := range issues {
				rows = append(rows, intakeRow(id, is.Source(), ref.Repo(), it.Number, "", it.Title, it.Body, it.URL, it.Author, it.Labels, it.CreatedAt))
			}
			return rows, ""
		}})
	}
	return out
}

// trackerSources are the connected Linear and Jira trackers as sources.
func (s *server) trackerSources(ctx context.Context, p *store.Project) ([]intakeFetch, error) {
	var out []intakeFetch
	var lc intake.LinearConfig
	if ok, err := s.trackerConfig(ctx, p.ID, linearSecretKind, &lc); err != nil {
		return nil, err
	} else if ok {
		label := "Linear"
		if lc.Team != "" {
			label += " · " + lc.Team
		}
		out = append(out, intakeFetch{IntakeSource{ID: "linear", Kind: "linear", Label: label}, s.trackerFetch(p.ID, "linear", s.linearClient(lc))})
	}
	var jc intake.JiraConfig
	if ok, err := s.trackerConfig(ctx, p.ID, jiraSecretKind, &jc); err != nil {
		return nil, err
	} else if ok {
		out = append(out, intakeFetch{IntakeSource{ID: "jira", Kind: "jira", Label: "Jira · " + jc.Project}, s.trackerFetch(p.ID, "jira", s.jiraClient(jc))})
	}
	return out, nil
}

func (s *server) trackerFetch(project, id string, pr intake.Provider) func(ctx context.Context) ([]IntakeIssue, string) {
	return func(ctx context.Context) ([]IntakeIssue, string) {
		issues, err := pr.OpenIssues(ctx, intakeMaxPer)
		if err != nil {
			slog.Warn("intake: listing tracker issues failed", "project", project, "tracker", id, "error", harness.RedactSecrets(err.Error()))
			return nil, trackerMessage(id, err)
		}
		rows := make([]IntakeIssue, 0, len(issues))
		for _, is := range issues {
			rows = append(rows, intakeRow(id, pr.Source(), pr.Scope(), 0, is.Key, is.Title, is.Body, is.URL, is.Author, is.Labels, is.CreatedAt))
		}
		return rows, ""
	}
}

func intakeRow(source, kind, repo string, number int, id, title, body, url, author string, labels []string, created time.Time) IntakeIssue {
	row := IntakeIssue{Source: source, Kind: kind, Repo: repo, Number: number, ID: id, Title: title, Body: body, URL: url, Author: author, Labels: labels}
	if row.Labels == nil {
		row.Labels = []string{}
	}
	if number > 0 {
		row.Ref = fmt.Sprintf("#%d", number)
	} else {
		row.Ref = id
	}
	if !created.IsZero() {
		c := created.UTC()
		row.CreatedAt = &c
	}
	return row
}

func (i IntakeIssue) origin() requirements.Origin {
	return requirements.Origin{Kind: i.Kind, Repo: i.Repo, Number: i.Number, ID: i.ID, URL: i.URL}
}

func (s *server) listIntake(w http.ResponseWriter, r *http.Request, c Caller) {
	p, _, ok := s.project(w, r, c, store.RoleViewer)
	if !ok {
		return
	}
	fetches := s.repoSources(r.Context(), c, p)
	more, err := s.trackerSources(r.Context(), p)
	if err != nil {
		fail(w, err)
		return
	}
	fetches = append(fetches, more...)
	if only := r.URL.Query().Get("source"); only != "" {
		fetches = slices.DeleteFunc(fetches, func(f intakeFetch) bool { return f.src.ID != only })
	}
	ctx, cancel := context.WithTimeout(r.Context(), intakeTimeout)
	defer cancel()
	rows := make([][]IntakeIssue, len(fetches))
	var wg sync.WaitGroup
	for i := range fetches {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rows[i], fetches[i].src.Error = fetches[i].fetch(ctx)
			fetches[i].src.Count = len(rows[i])
		}()
	}
	wg.Wait()
	linked, err := s.opt.Requirements.List(r.Context(), requirements.Filter{ProjectID: p.ID, Limit: 500})
	if err != nil {
		fail(w, err)
		return
	}
	byKey := map[string]requirements.Requirement{}
	for _, rq := range linked {
		if k := rq.Source.Key(); k != "" {
			byKey[k] = rq
		}
	}
	out := IntakeList{Sources: make([]IntakeSource, 0, len(fetches)), Issues: []IntakeIssue{}}
	for i, f := range fetches {
		out.Sources = append(out.Sources, f.src)
		for _, is := range rows[i] {
			if rq, ok := byKey[is.origin().Key()]; ok {
				is.RequirementID, is.RequirementStatus, is.ThreadIDs = rq.ID, string(rq.Status), rq.ThreadIDs
			}
			out.Issues = append(out.Issues, is)
		}
	}
	// Newest first; an issue without a date goes last.
	slices.SortStableFunc(out.Issues, func(a, b IntakeIssue) int {
		switch {
		case a.CreatedAt == nil && b.CreatedAt == nil:
			return 0
		case a.CreatedAt == nil:
			return 1
		case b.CreatedAt == nil:
			return -1
		}
		return cmp.Compare(b.CreatedAt.UnixNano(), a.CreatedAt.UnixNano())
	})
	writeJSON(w, http.StatusOK, out)
}

// ---- investigate ----

var intakeKinds = map[string]bool{
	requirements.SourceGitHubIssue: true, requirements.SourceGitLabIssue: true, requirements.SourceGiteaIssue: true,
	requirements.SourceLinearIssue: true, requirements.SourceJiraIssue: true,
}

// investigatePrompt is what the agent reads first: the issue, where it is, and what to do with it.
func investigatePrompt(req *requirements.Requirement, ref string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Investigate issue %s: %s\n", ref, req.Title)
	if req.Source.URL != "" {
		fmt.Fprintf(&b, "Issue: %s\n", req.Source.URL)
	}
	fmt.Fprintf(&b, "Requirement: %s\n", req.ID)
	if body := strings.TrimSpace(req.Body); body != "" {
		b.WriteString("\n" + body + "\n")
	}
	fmt.Fprintf(&b, "\nFind the cause in the code. If a change is needed, make it, test it and open a pull request that mentions requirement %s", req.ID)
	if req.Source.URL != "" {
		fmt.Fprintf(&b, " and links the issue (%s)", req.Source.URL)
	}
	b.WriteString(". If it is not a bug, or it needs a decision from a person, say what you found and stop.")
	return b.String()
}

func (s *server) investigateIssue(w http.ResponseWriter, r *http.Request, c Caller) {
	p, _, ok := s.project(w, r, c, store.RoleMember)
	if !ok {
		return
	}
	var b struct {
		Kind   string   `json:"kind"`
		Repo   string   `json:"repo"`
		Number int      `json:"number"`
		ID     string   `json:"id"`
		Title  string   `json:"title"`
		Body   string   `json:"body"`
		URL    string   `json:"url"`
		Author string   `json:"author"`
		Labels []string `json:"labels"`
		// Acknowledged is the token of the check's answer the person saw: investigate anyway.
		Acknowledged string `json:"acknowledged"`
	}
	if !decode(w, r, &b) {
		return
	}
	origin := requirements.Origin{Kind: b.Kind, Repo: strings.TrimSpace(b.Repo), Number: b.Number, ID: strings.TrimSpace(b.ID), URL: strings.TrimSpace(b.URL)}
	switch {
	case !intakeKinds[b.Kind] || origin.Key() == "":
		writeError(w, http.StatusBadRequest, "invalid_request", "Name the issue: its kind and repository with its number, or its tracker key.")
		return
	case origin.URL != "" && !strings.HasPrefix(origin.URL, "https://") && !strings.HasPrefix(origin.URL, "http://"):
		writeError(w, http.StatusBadRequest, "invalid_request", "The issue URL must be an http(s) address.")
		return
	}
	body := b.Body
	if len(body) > intake.MaxBody {
		body = body[:intake.MaxBody]
	}
	// The issue's own requirement is not "someone on it"; the sessions and tasks already linked to it are.
	own := origin.Key()
	ownReq := func(e *workEntry) bool { return e.req != nil && e.req.Source.Key() == own }
	release, ok := s.guardCreate(r.Context(), w, c.Actor, work.Draft{ProjectID: p.ID, Kind: work.KindTask, Title: b.Title, Body: body}, b.Acknowledged, checkOpts{exclude: ownReq})
	if !ok {
		return
	}
	defer release()
	req, created, err := s.opt.Requirements.Create(r.Context(), requirements.Requirement{
		ProjectID: p.ID, Title: b.Title, Body: body, Labels: b.Labels, Author: c.Actor, Source: origin,
	})
	if err != nil {
		requirementError(w, err)
		return
	}
	if created {
		s.note(inProject(c, p.ID), "", "requirement.create", map[string]any{"requirement": req.ID, "source": b.Kind}, FeedEvent{Type: "requirement.changed", Title: req.Title})
	}
	ref := origin.ID
	if origin.Number > 0 {
		ref = fmt.Sprintf("%s#%d", origin.Repo, origin.Number)
	}
	var sid, tid string
	patch := requirements.Patch{}
	if f := s.factory(); f != nil {
		st, err := s.opt.Requirements.GetSettings(r.Context(), p.ID)
		if err != nil {
			fail(w, err)
			return
		}
		t, _, err := f.Tasks.Create(r.Context(), factory.Task{
			ProjectID: p.ID, Owner: c.Actor, Title: req.Title, Spec: investigatePrompt(req, ref), Policy: st.Policy,
			Repo: projectRepo(p), BaseBranch: p.DefaultBranch, Budget: factory.Budget(st.Budget), Labels: req.Labels, Priority: req.Priority,
			Source: factory.Source{Kind: string(work.ChannelIntake), URL: origin.URL},
		})
		if errors.Is(err, factory.ErrInvalid) {
			writeError(w, http.StatusBadRequest, "invalid_task", err.Error())
			return
		}
		if err != nil {
			fail(w, err)
			return
		}
		f.Tasks.Kick()
		tid, patch.AddTaskID = t.ID, t.ID
		s.note(inProject(c, p.ID), "", "task.create", map[string]any{"task": t.ID, "title": t.Title, "requirement": req.ID, "via": "intake"}, FeedEvent{Type: "task.created", Title: t.Title})
	} else {
		if sid, err = s.startRequirementSession(r.Context(), c, p, req, investigatePrompt(req, ref), "intake.investigate"); err != nil {
			fail(w, err)
			return
		}
		patch.AddThreadID = sid
	}
	// The issue is open where it lives, so investigating it reopens a closed requirement; one in review stays there.
	if req.Status != requirements.StatusInReview {
		st, empty := requirements.StatusInProgress, ""
		patch.Status, patch.Flag = &st, &empty
	}
	up, err := s.opt.Requirements.Update(r.Context(), req.ID, patch)
	if err != nil {
		fail(w, err)
		return
	}
	s.note(inProject(c, p.ID), sid, "intake.investigate", map[string]any{"requirement": up.ID, "source": b.Kind, "task": tid}, FeedEvent{Type: "requirement.changed", Title: up.Title})
	writeJSON(w, http.StatusCreated, IntakeInvestigation{RequirementID: up.ID, SessionID: sid, TaskID: tid, Created: created, Requirement: *up})
}
