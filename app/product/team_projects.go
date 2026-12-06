package product

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/7ar-chat/harness/core/blobs"
	"github.com/7ar-chat/harness/core/capabilities"
	"github.com/7ar-chat/harness/core/githost"
	"github.com/7ar-chat/harness/core/notify"
	"github.com/7ar-chat/harness/core/roles"
	"github.com/7ar-chat/harness/core/store"
)

func (s *server) routeTeam() {
	s.Route("GET /me", s.me)
	s.routeProfile()
	s.routeDocuments()
	s.routeConnectors()
	s.Route("GET /templates", s.listTemplates)
	s.Route("GET /projects", s.listProjects)
	s.Route("POST /projects", s.createProject)
	s.Route("GET /projects/{pid}", s.getProject)
	s.Route("PATCH /projects/{pid}", s.patchProject)
	s.Route("DELETE /projects/{pid}", s.deleteProject)
	s.Route("GET /projects/{pid}/members", s.listMembers)
	s.Route("PUT /projects/{pid}/members/{login}", s.putMember)
	s.Route("DELETE /projects/{pid}/members/{login}", s.removeMember)
	s.Route("GET /projects/{pid}/invites", s.listInvites)
	s.Route("POST /projects/{pid}/invites", s.createInvite)
	s.Route("DELETE /projects/{pid}/invites", s.deleteInvite)
	s.Route("GET /projects/{pid}/audit", s.listAudit)
	s.Route("GET /overview", s.overview)
	s.Route("GET /events", s.feed)
	s.Route("GET /seen", s.listSeen)
	s.Route("POST /seen", s.markSeen)
	s.routeGitHub()
	s.routePreview()
}

type projectView struct {
	store.Project
	Role string `json:"role"`
}

func (s *server) me(w http.ResponseWriter, r *http.Request, c Caller) {
	u, err := s.team.GetUser(r.Context(), c.Actor)
	if errors.Is(err, store.ErrNotFound) {
		u = &store.User{Login: c.Actor, Name: c.Actor}
	} else if err != nil {
		fail(w, err)
		return
	}
	list, err := s.team.ListProjects(r.Context(), c.Actor)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": viewOf(*u), "admin": s.isAdmin(u.Login, u.Email), "projects": nonNil(list)})
}

func nonNil[T any](l []T) []T {
	if l == nil {
		return []T{}
	}
	return l
}

func (s *server) listProjects(w http.ResponseWriter, r *http.Request, c Caller) {
	list, err := s.team.ListProjects(r.Context(), c.Actor)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, nonNil(list))
}

func (s *server) listTemplates(w http.ResponseWriter, _ *http.Request, _ Caller) {
	writeJSON(w, http.StatusOK, nonNil(Templates()))
}

// blobStore is where the files of projects without a repository live (nil when the harness has none).
func (s *server) blobStore() blobs.Blobs {
	if s.H == nil || s.H.Artifacts == nil {
		return nil
	}
	return s.H.Artifacts.Blobs
}

func validRepoURL(u string) bool {
	if u == "" {
		return true
	}
	p, err := url.Parse(u)
	if err == nil && (p.Scheme == "https" || p.Scheme == "ssh" || p.Scheme == "git") && p.Host != "" {
		return true
	}
	// git@host:group/project.git, the form every code host shows for SSH
	_, ok := githost.ParseRepoURL(u)
	return ok && !strings.Contains(u, "://")
}

// MaxExtraRepos is how many repositories a project can have besides its main one.
const MaxExtraRepos = 10

// cleanExtraRepos trims and de-duplicates the additional repositories (the main one never repeats among them) and
// returns the reason when the list is not acceptable.
func cleanExtraRepos(main string, in []string) ([]string, string) {
	seen := map[string]bool{strings.ToLower(strings.TrimSuffix(strings.TrimSpace(main), ".git")): true}
	out := []string{}
	for _, raw := range in {
		raw = strings.TrimSpace(raw)
		key := strings.ToLower(strings.TrimSuffix(raw, ".git"))
		if raw == "" || seen[key] {
			continue
		}
		if !validRepoURL(raw) {
			return nil, "Each repository must be an https, ssh or git URL: " + raw
		}
		seen[key] = true
		out = append(out, raw)
	}
	if len(out) > MaxExtraRepos {
		return nil, fmt.Sprintf("A project can have at most %d more repositories.", MaxExtraRepos)
	}
	if len(out) > 0 && strings.TrimSpace(main) == "" {
		return nil, "Set the project's main repository before adding more."
	}
	return out, ""
}

func (s *server) createProject(w http.ResponseWriter, r *http.Request, c Caller) {
	var body struct {
		Name          string `json:"name"`
		Description   string `json:"description"`
		RepoURL       string `json:"repoUrl"`
		DefaultBranch string `json:"defaultBranch"`
		// ExtraRepos are more repositories cloned beside RepoURL.
		ExtraRepos []string `json:"extraRepos"`
		// Template starts a project without a repository from one of GET /templates.
		Template string `json:"template"`
	}
	if !decode(w, r, &body) {
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	if body.Name == "" || len(body.Name) > 100 {
		writeError(w, http.StatusBadRequest, "invalid_request", "A project name of 1 to 100 characters is required.")
		return
	}
	if !validRepoURL(body.RepoURL) {
		writeError(w, http.StatusBadRequest, "invalid_request", "repoUrl must be an https, ssh or git URL.")
		return
	}
	extra, bad := cleanExtraRepos(body.RepoURL, body.ExtraRepos)
	if bad != "" {
		writeError(w, http.StatusBadRequest, "invalid_request", bad)
		return
	}
	if body.Template != "" {
		if body.RepoURL != "" {
			writeError(w, http.StatusBadRequest, "invalid_request", "A project starts from a template or from a repository, not both.")
			return
		}
		if _, ok := TemplateByID(body.Template); !ok {
			writeError(w, http.StatusBadRequest, "invalid_request", "Unknown template.")
			return
		}
		if s.blobStore() == nil {
			writeError(w, http.StatusServiceUnavailable, "unavailable", "Projects from a template need file storage, which is not configured.")
			return
		}
	}
	p, err := s.team.CreateProject(r.Context(), store.Project{Name: body.Name, Description: body.Description,
		RepoURL: body.RepoURL, DefaultBranch: body.DefaultBranch, ExtraRepos: extra}, c.Actor)
	if err != nil {
		fail(w, err)
		return
	}
	if body.Template != "" {
		if err := SeedProjectTemplate(r.Context(), s.blobStore(), p.ID, body.Template); err != nil {
			// A project that cannot be seeded would silently start empty: remove it and say so.
			_ = s.team.DeleteProject(r.Context(), p.ID)
			fail(w, err)
			return
		}
	}
	s.note(Caller{Actor: c.Actor, ProjectID: p.ID}, "", "project.create", map[string]any{"name": p.Name}, FeedEvent{Type: "project.changed", affects: c.Actor})
	writeJSON(w, http.StatusCreated, projectView{*p, store.RoleOwner})
}

// project loads the project of the route with the actor's role, answering the error itself.
func (s *server) project(w http.ResponseWriter, r *http.Request, c Caller, need string) (*store.Project, string, bool) {
	id := r.PathValue("pid")
	role, err := s.requireProject(r.Context(), id, c.Actor, need)
	if err != nil {
		s.FailAccess(w, err)
		return nil, "", false
	}
	p, err := s.team.GetProject(r.Context(), id)
	if err != nil {
		s.FailAccess(w, errNotFound)
		return nil, "", false
	}
	return p, role, true
}

func (s *server) getProject(w http.ResponseWriter, r *http.Request, c Caller) {
	if p, role, ok := s.project(w, r, c, store.RoleViewer); ok {
		writeJSON(w, http.StatusOK, projectView{*p, role})
	}
}

func (s *server) patchProject(w http.ResponseWriter, r *http.Request, c Caller) {
	p, _, ok := s.project(w, r, c, store.RoleOwner)
	if !ok {
		return
	}
	var body struct {
		Name          *string `json:"name"`
		Description   *string `json:"description"`
		RepoURL       *string `json:"repoUrl"`
		DefaultBranch *string `json:"defaultBranch"`
		// ExtraRepos replaces the list of additional repositories.
		ExtraRepos *[]string `json:"extraRepos"`
		// SlackChannel is a channel id or #name; empty stops the channel notifications.
		SlackChannel *string `json:"slackChannel"`
		// RemoteApprovals is none, safe or all: what may be decided from a chat (see remotegate.go).
		RemoteApprovals *string `json:"remoteApprovals"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.RemoteApprovals != nil {
		v, ok := parseRemoteApprovals(*body.RemoteApprovals)
		if !ok {
			writeError(w, http.StatusBadRequest, "invalid_request", "remoteApprovals must be none, safe or all.")
			return
		}
		body.RemoteApprovals = &v
	}
	if body.Name != nil && (strings.TrimSpace(*body.Name) == "" || len(*body.Name) > 100) {
		writeError(w, http.StatusBadRequest, "invalid_request", "A project name of 1 to 100 characters is required.")
		return
	}
	if body.RepoURL != nil && !validRepoURL(*body.RepoURL) {
		writeError(w, http.StatusBadRequest, "invalid_request", "repoUrl must be an https, ssh or git URL.")
		return
	}
	if body.ExtraRepos != nil || (body.RepoURL != nil && len(p.ExtraRepos) > 0) {
		main, list := p.RepoURL, p.ExtraRepos
		if body.RepoURL != nil {
			main = *body.RepoURL
		}
		if body.ExtraRepos != nil {
			list = *body.ExtraRepos
		}
		clean, bad := cleanExtraRepos(main, list)
		if bad != "" {
			writeError(w, http.StatusBadRequest, "invalid_request", bad)
			return
		}
		body.ExtraRepos = &clean
	}
	// Without Slack an unchanged (typically empty) channel is not an error: the settings form always sends it, so refusing
	// it would make every other setting (remote approvals, the name...) impossible to save.
	if body.SlackChannel != nil && s.sk == nil && strings.TrimSpace(*body.SlackChannel) == strings.TrimSpace(p.SlackChannel) {
		body.SlackChannel = nil
	}
	if body.SlackChannel != nil {
		if s.sk == nil {
			writeError(w, http.StatusNotImplemented, "not_configured", "Slack is not configured on this server.")
			return
		}
		id, err := s.sk.resolveChannel(r.Context(), *body.SlackChannel)
		if err == nil && id != "" && id != p.SlackChannel {
			err = s.sk.checkChannel(r.Context(), id, p.Name)
			if err != nil {
				err = fmt.Errorf("the app cannot post in that channel; invite it there first: %w", err)
			}
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		body.SlackChannel = &id
	}
	up, err := s.team.UpdateProject(r.Context(), p.ID, store.ProjectPatch{Name: body.Name, Description: body.Description,
		RepoURL: body.RepoURL, DefaultBranch: body.DefaultBranch, ExtraRepos: body.ExtraRepos, SlackChannel: body.SlackChannel,
		RemoteApprovals: body.RemoteApprovals})
	if err != nil {
		fail(w, err)
		return
	}
	s.note(Caller{Actor: c.Actor, ProjectID: p.ID}, "", "project.update", nil, FeedEvent{Type: "project.changed"})
	writeJSON(w, http.StatusOK, projectView{*up, store.RoleOwner})
}

func (s *server) deleteProject(w http.ResponseWriter, r *http.Request, c Caller) {
	p, _, ok := s.project(w, r, c, store.RoleOwner)
	if !ok {
		return
	}
	s.cancelProjectTasks(r.Context(), p.ID)
	// The threads are deleted with the project: they are only reachable through it. Their queue and thread-state
	// documents go with them (H.DeleteThread), and a thread no store could delete still loses its documents.
	if metas, err := s.team.ListProjectThreads(r.Context(), p.ID); err == nil {
		for _, m := range metas {
			if _, err := s.H.DeleteThread(r.Context(), m.Owner, m.ThreadID); err != nil {
				s.H.ThreadDeleted(r.Context(), m.ThreadID)
			}
		}
	}
	s.cancelProjectRuns(r.Context(), p.ID)
	members, _ := s.team.ListMembers(r.Context(), p.ID)
	if bs := s.blobStore(); bs != nil && p.RepoURL == "" {
		DeleteProjectFiles(r.Context(), bs, p.ID)
	}
	if err := s.team.DeleteProject(r.Context(), p.ID); err != nil {
		fail(w, err)
		return
	}
	s.dropProjectSchedules(r.Context(), p.ID)
	s.dropProjectRecipes(r.Context(), p.ID)
	s.dropProjectNotifications(r.Context(), p.ID)
	s.dropProjectData(r.Context(), p.ID)
	s.dropProjectRecords(r.Context(), p.ID)
	s.dropProjectTasks(r.Context(), p.ID)
	// The project's marketplace installs (and their sealed keys) go with it; the project is already gone, so a
	// failure here is logged and leaves rows nobody can reach.
	if s.opt.Capabilities != nil {
		if err := s.opt.Capabilities.DeleteInstalls(r.Context(), capabilities.ScopeProject, p.ID); err != nil {
			slog.Warn("project deleted but its marketplace installs were not", "project", p.ID, "error", err)
		}
	}
	if s.opt.Roles != nil {
		if err := s.opt.Roles.DeleteScope(r.Context(), roles.ScopeProject, p.ID); err != nil {
			slog.Warn("project deleted but its roles were not", "project", p.ID, "error", err)
		}
	}
	for _, m := range members {
		s.hub.publish(FeedEvent{Type: "project.changed", ProjectID: p.ID, Actor: c.Actor, affects: m.Login})
	}
	w.WriteHeader(http.StatusNoContent)
}

type memberView struct {
	Login     string    `json:"login"`
	Name      string    `json:"name,omitempty"`
	AvatarURL string    `json:"avatarUrl,omitempty"`
	Email     string    `json:"email,omitempty"`
	Role      string    `json:"role"`
	AddedAt   time.Time `json:"addedAt"`
}

func (s *server) listMembers(w http.ResponseWriter, r *http.Request, c Caller) {
	p, role, ok := s.project(w, r, c, store.RoleViewer)
	if !ok {
		return
	}
	members, err := s.team.ListMembers(r.Context(), p.ID)
	if err != nil {
		fail(w, err)
		return
	}
	logins := make([]string, len(members))
	for i, m := range members {
		logins[i] = m.Login
	}
	users, _ := s.team.GetUsers(r.Context(), logins)
	out := make([]memberView, 0, len(members))
	for _, m := range members {
		v := memberView{Login: m.Login, Name: m.Login, Role: m.Role, AddedAt: m.AddedAt}
		if u := users[m.Login]; u != nil {
			v.Name, v.AvatarURL = u.Label(), u.Avatar()
			if role == store.RoleOwner {
				v.Email = u.Email
			}
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) putMember(w http.ResponseWriter, r *http.Request, c Caller) {
	p, _, ok := s.project(w, r, c, store.RoleOwner)
	if !ok {
		return
	}
	var body struct {
		Role string `json:"role"`
	}
	if !decode(w, r, &body) {
		return
	}
	if !store.ValidRole(body.Role) {
		writeError(w, http.StatusBadRequest, "invalid_request", "role must be owner, member or viewer.")
		return
	}
	login := r.PathValue("login")
	if _, err := s.team.GetUser(r.Context(), login); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "No such user: they must log in once, or be invited by email.")
			return
		}
		fail(w, err)
		return
	}
	_, roleErr := s.team.MemberRole(r.Context(), p.ID, login)
	if err := s.team.SetMember(r.Context(), p.ID, login, body.Role); err != nil {
		s.memberError(w, err)
		return
	}
	if roleErr != nil { // not a member before: tell the owners
		for _, o := range s.projectOwners(r.Context(), p.ID) {
			s.emitNotification(notify.Event{Key: "member:" + p.ID + ":" + login, Kind: notify.MemberJoined, ProjectID: p.ID, Title: login + " joined " + p.Name, Login: o,
				URL: s.appURL("/#/p/" + p.ID + "?tab=members")})
		}
	}
	s.note(Caller{Actor: c.Actor, ProjectID: p.ID}, "", "member.set", map[string]any{"login": login, "role": body.Role}, FeedEvent{Type: "member.changed", affects: login})
	s.hub.publish(FeedEvent{Type: "member.changed", ProjectID: p.ID, Actor: c.Actor})
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) memberError(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrLastOwner) {
		writeError(w, http.StatusConflict, "last_owner", "A project needs at least one owner.")
		return
	}
	s.FailAccess(w, err)
}

func (s *server) removeMember(w http.ResponseWriter, r *http.Request, c Caller) {
	id, login := r.PathValue("pid"), r.PathValue("login")
	// Owners remove anyone; a member may leave.
	need := store.RoleOwner
	if login == c.Actor {
		need = store.RoleViewer
	}
	if _, err := s.requireProject(r.Context(), id, c.Actor, need); err != nil {
		s.FailAccess(w, err)
		return
	}
	if err := s.team.RemoveMember(r.Context(), id, login); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			err = errNotFound
		}
		s.memberError(w, err)
		return
	}
	s.note(Caller{Actor: c.Actor, ProjectID: id}, "", "member.remove", map[string]any{"login": login}, FeedEvent{Type: "member.changed", affects: login})
	s.hub.publish(FeedEvent{Type: "member.changed", ProjectID: id, Actor: c.Actor})
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) listInvites(w http.ResponseWriter, r *http.Request, c Caller) {
	p, _, ok := s.project(w, r, c, store.RoleOwner)
	if !ok {
		return
	}
	list, err := s.team.ListInvites(r.Context(), p.ID)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, nonNil(list))
}

func (s *server) createInvite(w http.ResponseWriter, r *http.Request, c Caller) {
	p, _, ok := s.project(w, r, c, store.RoleOwner)
	if !ok {
		return
	}
	var body struct {
		Email string `json:"email"`
		Role  string `json:"role"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.Role == "" {
		body.Role = store.RoleMember
	}
	if !strings.Contains(body.Email, "@") || !store.ValidRole(body.Role) {
		writeError(w, http.StatusBadRequest, "invalid_request", "A valid email and a role (owner, member, viewer) are required.")
		return
	}
	iv, err := s.team.CreateInvite(r.Context(), store.Invite{ProjectID: p.ID, Email: body.Email, Role: body.Role, InvitedBy: c.Actor})
	if err != nil {
		s.memberError(w, err)
		return
	}
	s.note(Caller{Actor: c.Actor, ProjectID: p.ID}, "", "member.invite", map[string]any{"email": body.Email, "role": body.Role}, FeedEvent{Type: "member.changed"})
	if iv == nil { // the user exists: added at once
		writeJSON(w, http.StatusOK, map[string]any{"added": true})
		return
	}
	writeJSON(w, http.StatusCreated, iv)
}

func (s *server) deleteInvite(w http.ResponseWriter, r *http.Request, c Caller) {
	p, _, ok := s.project(w, r, c, store.RoleOwner)
	if !ok {
		return
	}
	if err := s.team.DeleteInvite(r.Context(), p.ID, r.URL.Query().Get("email")); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			err = errNotFound
		}
		s.FailAccess(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) listAudit(w http.ResponseWriter, r *http.Request, c Caller) {
	p, _, ok := s.project(w, r, c, store.RoleMember)
	if !ok {
		return
	}
	list, err := s.team.ListAudit(r.Context(), p.ID, limitParam(r, 100))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, nonNil(list))
}

// overviewProject is a project with its threads.
type overviewProject struct {
	projectView
	Threads []threadSummary `json:"threads"`
}

// overview lists everything the user can see: personal threads and, per
// project, every member's threads with their status. It is the dashboard's
// snapshot (the feed then keeps it fresh) and what the supervisor reads.
func (s *server) overview(w http.ResponseWriter, r *http.Request, c Caller) {
	out, err := s.buildOverview(r, c.Actor)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type overviewDoc struct {
	Personal []threadSummary   `json:"personal"`
	Projects []overviewProject `json:"projects"`
}

func (s *server) buildOverview(r *http.Request, actor string) (*overviewDoc, error) {
	ctx := r.Context()
	personal, err := s.personalThreads(ctx, actor, 50)
	if err != nil {
		return nil, err
	}
	list, err := s.team.ListProjects(ctx, actor)
	if err != nil {
		return nil, err
	}
	doc := &overviewDoc{Personal: nonNil(personal), Projects: []overviewProject{}}
	for _, p := range list {
		ths, err := s.projectThreads(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		doc.Projects = append(doc.Projects, overviewProject{projectView{p.Project, p.Role}, nonNil(ths)})
	}
	return doc, nil
}

func (s *server) feed(w http.ResponseWriter, r *http.Request, c Caller) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal", "Streaming is not supported.")
		return
	}
	sub, done := s.hub.subscribe(s.allowEvent(c.Actor))
	defer done()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(": connected\n\n"))
	fl.Flush()
	ping := time.NewTicker(s.O.PingEvery)
	defer ping.Stop()
	for {
		select {
		case ev := <-sub.ch:
			if _, err := w.Write(ev.sse(s.hub.nextID())); err != nil {
				return
			}
			fl.Flush()
		case <-ping.C:
			if _, err := w.Write([]byte(": ping\n\n")); err != nil {
				return
			}
			fl.Flush()
		case <-r.Context().Done():
			return
		}
	}
}
