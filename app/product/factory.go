package product

import (
	"context"
	"errors"
	"fmt"
	"github.com/7ar-chat/harness/core/money"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/7ar-chat/harness/core/factory"
	"github.com/7ar-chat/harness/core/githost"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/usage"
	"github.com/7ar-chat/harness/core/work"
	"github.com/7ar-chat/harness/hosts/client"
	"github.com/7ar-chat/harness/hosts/inproc"
	"github.com/7ar-chat/harness/sdk"
)

// The agent factory over HTTP. Tasks and triggers belong to a project; a
// member can create and read them, an owner schedules triggers and cancels or
// unblocks work. The GitHub webhook is the one unauthenticated route: it
// verifies the delivery's HMAC itself.
//
//	GET    /api/projects/{pid}/tasks?state=&limit=          → [Task]
//	POST   /api/projects/{pid}/tasks {title,spec,role?,model?,policy?,repo?,baseBranch?,budget?,maxAttempts?,autoMerge?,dependsOn?,priority?} → 201 Task
//	GET    /api/projects/{pid}/tasks/{tid}                  → {task, events}
//	POST   /api/projects/{pid}/tasks/{tid}/cancel           → 202
//	POST   /api/projects/{pid}/tasks/{tid}/resume {feedback?,budget?} → 202   (a blocked task goes back to work; budget: its creator or a project owner replaces the cap)
//	GET    /api/projects/{pid}/triggers                     → [Trigger]
//	POST   /api/projects/{pid}/triggers {name,kind,schedule|event,match,template,enabled} → 201 Trigger   (owner)
//	DELETE /api/projects/{pid}/triggers/{trid}              → 204   (owner)
//	GET    /api/projects/{pid}/factory/report?days=         → spend report
//	GET    /api/projects/{pid}/factory/status               → {review: "independent"|"same_model"|"off", independentReview, canAutoMerge}   (members and owners; never names the model)
//	GET    /api/projects/{pid}/factory/learning?view=rows|clusters|experiment&min=&n= → the learning dataset (rows: JSON lines of finished tasks with the context their runs had), the recurring failures mined from it, or the prompt-variant standings (404 without FACTORY_LEARNING=1)
//	POST   /hooks/github                                    → GitHub webhook deliveries

// FactoryOptions connects the product to the factory service of the harness.
type FactoryOptions struct {
	// Escalator is the factory.Escalator the harness was built with
	// (harness.FactoryOptions.Escalator). The server binds itself to it when it starts, so a task that
	// needs a human reaches the project's live feed and Notify.
	Escalator *FactoryEscalator
	// Hooks is the FactoryHooks the harness was built with (harness.FactoryOptions.OnSpawn); bound like Escalator.
	Hooks *FactoryHooks
	// Review says how the merge gate reviews a change: ReviewIndependent (a second model, FACTORY_REVIEW_MODEL),
	// ReviewSameModel (the model that wrote the change also reviews it) or ReviewOff (no reviewer: green CI alone, or no
	// forge). Empty is read as ReviewOff. It is only reported (GET /factory/status); the factory itself ignores it.
	Review string
}

// The values of FactoryOptions.Review.
const (
	ReviewIndependent = "independent"
	ReviewSameModel   = "same_model"
	ReviewOff         = "off"
)

// ReviewMode derives FactoryOptions.Review from the harness factory options.
func ReviewMode(reviewModel string, noReview, hasForge bool) string {
	switch {
	case noReview || !hasForge:
		return ReviewOff
	case reviewModel == "":
		return ReviewSameModel
	}
	return ReviewIndependent
}

// FactoryEscalator is a factory.Escalator that can be handed to the harness before the server exists.
type FactoryEscalator struct {
	mu sync.Mutex
	s  *server
	// Notify, when set, also messages the task owner (Telegram, mail...).
	Notify func(ctx context.Context, login, text string)
}

// Escalate implements factory.Escalator. Before the server binds it only logs.
func (e *FactoryEscalator) Escalate(ctx context.Context, t factory.Task, reason string) {
	e.mu.Lock()
	s := e.s
	e.mu.Unlock()
	slog.Warn("factory: task needs a human", "task_id", t.ID, "title", t.Title, "reason", reason)
	if s != nil {
		s.hub.publish(FeedEvent{Type: "task.blocked", ProjectID: t.ProjectID, ThreadID: t.ThreadID, Title: t.Title, Status: reason, owner: t.Owner})
		s.escalate(ctx, t, reason)
	}
	if e.Notify != nil {
		e.Notify(ctx, t.Owner, fmt.Sprintf("Task needs you: %s\n%s", t.Title, reason))
	}
}

func (e *FactoryEscalator) bind(s *server) {
	e.mu.Lock()
	e.s = s
	e.mu.Unlock()
}

// FactoryHooks links the threads the factory spawns to the project of their task, so the project's members can open
// them. It is handed to the harness (OnSpawn) before the server exists; the linking needs only the team store, so a
// task dispatched while the server is still starting is linked too. The server binds itself for the live feed.
type FactoryHooks struct {
	// Team is the store the thread's project link is written to.
	Team store.TeamStore
	// Hosts, when set, lets a chat session of a project whose repository is on a registered GitLab, Gitea or git host
	// open change requests (the GitHub App is not needed for those).
	Hosts githost.Resolver

	mu sync.Mutex
	s  *server
}

// OnSpawn is harness.FactoryOptions.OnSpawn. A task outside a project keeps its threads private to the owner.
// A failure is logged: the agent must still run, only the project's members would not see the thread.
func (h *FactoryHooks) OnSpawn(ctx context.Context, threadID string, t factory.Task, req factory.SpawnRequest) {
	if t.ProjectID == "" || h.Team == nil {
		return
	}
	meta := store.ThreadMeta{ThreadID: threadID, ProjectID: t.ProjectID, Owner: req.Login, CreatedBy: t.Owner, Kind: store.ThreadChat}
	if err := h.Team.SetThreadMeta(ctx, meta); err != nil {
		slog.Warn("factory: linking a task thread to its project failed", "task_id", t.ID, "thread_id", threadID, "error", err)
		return
	}
	h.mu.Lock()
	s := h.s
	h.mu.Unlock()
	if s != nil {
		s.hub.publish(FeedEvent{Type: "thread.created", ProjectID: t.ProjectID, ThreadID: threadID, Actor: t.Owner, Title: req.Title, owner: req.Login})
	}
}

// AdoptSession is harness.FactoryOptions.AdoptSession: a chat session of a project whose repository the GitHub App
// reaches may open pull requests. The checkout and the branch (har/<thread>) are the ones RepoCheckout made.
func (h *FactoryHooks) AdoptSession(ctx context.Context, threadID string) (*harness.SessionAdoption, error) {
	if h.Team == nil {
		return nil, nil
	}
	meta, err := h.Team.GetThreadMeta(ctx, threadID)
	if err != nil || meta.ProjectID == "" || meta.Kind != store.ThreadChat {
		return nil, nil // a personal thread, a supervisor thread, an unknown thread: no repository
	}
	p, err := h.Team.GetProject(ctx, meta.ProjectID)
	if err != nil {
		return nil, nil
	}
	repo := projectRepo(p)
	if repo == "" {
		return nil, nil
	}
	if githost.IsQualified(repo) {
		if h.Hosts == nil {
			return nil, nil
		}
		host, _, _ := githost.SplitRepo(repo)
		if _, err := h.Hosts.Host(ctx, host); err != nil {
			return nil, nil // a host nobody registered is not reached
		}
	} else if p.GitHubInstallation == 0 {
		return nil, nil
	}
	owner := firstNonEmpty(meta.CreatedBy, meta.Owner)
	branch := branchFor(threadID)
	return &harness.SessionAdoption{
		Info: factory.ThreadInfo{Login: meta.Owner, Repo: repo, BaseBranch: p.DefaultBranch, Branch: branch},
		Task: factory.Task{ProjectID: p.ID, Owner: owner, Repo: repo, BaseBranch: p.DefaultBranch, Branch: branch},
	}, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// DeliverToSession is harness.FactoryOptions.DeliverToSession: CI and review feedback of a session's pull request
// arrives in the session's own chat, as a message from the factory, so the agent that wrote the change fixes it.
func (h *FactoryHooks) DeliverToSession(ctx context.Context, t factory.Task, feedback string) error {
	h.mu.Lock()
	s := h.s
	h.mu.Unlock()
	if s == nil || h.Team == nil {
		return errors.New("the server is not ready")
	}
	meta, err := h.Team.GetThreadMeta(ctx, t.ThreadID)
	if err != nil {
		return err
	}
	cl := inproc.New(s.H, meta.Owner, inproc.WithModels(s.O.Models, s.O.DefaultModel),
		inproc.WithAuthor(harness.Author{Login: "factory", Kind: store.AuthorSystem}))
	th, err := cl.GetThread(ctx, t.ThreadID)
	if err != nil {
		return err
	}
	text := "About your pull request (" + t.PR.URL + "):\n\n" + feedback + "\n\nFix it on your branch, commit, and call open_pr again."
	if th.ActiveRun != nil {
		return cl.Steer(ctx, th.ActiveRun.ID, text)
	}
	if th.PendingApproval != nil || th.PendingQuestion != nil {
		return errors.New("the session is waiting for an answer")
	}
	run, err := cl.Send(ctx, t.ThreadID, text, client.SendOptions{})
	if err != nil {
		return err
	}
	s.AfterRun(Caller{Login: meta.Owner, Actor: "factory", ProjectID: t.ProjectID}, run, "factory.feedback", map[string]any{"task": t.ID})
	return nil
}

var stateLabel = map[factory.State]string{
	factory.StatePending: "Waiting", factory.StateReady: "Ready", factory.StateRunning: "Running", factory.StateReview: "In review",
	factory.StateBlocked: "Needs you", factory.StateDone: "Done", factory.StateFailed: "Failed", factory.StateCancelled: "Cancelled",
}

// OnTaskState is harness.FactoryOptions.OnTaskState: a plain line in the project's Slack channel for every move of a
// task, "<title>: Running → In review". A task that blocks is announced by the escalator with its reason, so it is
// left out here, and so is the adoption of a session (it is announced by its next move). Nothing is posted for a project without a channel.
func (h *FactoryHooks) OnTaskState(t factory.Task, from, to factory.State) {
	h.mu.Lock()
	srv := h.s
	h.mu.Unlock()
	if srv != nil && from != to {
		srv.requirementTaskMoved(t, to) // requirements follow their tasks (see requirements.go)
		srv.taskNotify(t, to)           // the notification rules (see notifications.go)
		if t.ProjectID != "" {
			// The Tasks tab and the task detail follow the move at once instead of at their next poll.
			srv.hub.publish(FeedEvent{Type: "task.updated", ProjectID: t.ProjectID, ThreadID: t.ThreadID, Title: t.Title, Status: string(to), owner: t.Owner})
		}
		if eng := srv.opt.WorkflowEngine; eng != nil {
			eng.TaskMoved(t) // workflow runs follow their tasks (see workflows.go)
		}
	}
	if to == factory.StateBlocked || t.ProjectID == "" || from == to || from == "" {
		return
	}
	h.mu.Lock()
	s := h.s
	h.mu.Unlock()
	if s == nil || s.sk == nil || s.team == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		p, err := s.team.GetProject(ctx, t.ProjectID)
		if err != nil || p.SlackChannel == "" {
			return
		}
		move := stateLabel[to]
		if from != "" {
			move = stateLabel[from] + " → " + stateLabel[to]
		}
		text := fmt.Sprintf("[%s] %s: %s", p.Name, t.Title, move)
		if t.PR.URL != "" && to == factory.StateReview {
			text += "\n" + t.PR.URL
		}
		if err := s.sk.send(ctx, slackDest{channel: p.SlackChannel}, text, nil); err != nil {
			slog.Warn("factory: posting a task state change to slack failed", "task_id", t.ID, "error", err)
		}
	}()
}

func (h *FactoryHooks) bind(s *server) {
	h.mu.Lock()
	h.s = s
	h.mu.Unlock()
}

// FactoryAuth adapts a GitHub App to factory.RepoAuth: one installation token
// limited to the repository, found through the App's installation on it.
type FactoryAuth struct {
	App *GitHubApp
}

// Token implements factory.RepoAuth.
func (a FactoryAuth) Token(ctx context.Context, repo string) (string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", fmt.Errorf("factory auth: %q is not owner/name", repo)
	}
	inst, err := a.App.RepoInstallation(ctx, owner, name)
	if err != nil {
		return "", fmt.Errorf("factory auth: installation for %s: %w", repo, err)
	}
	return a.App.InstallationToken(ctx, inst, name)
}

// factoryService is the harness's factory, nil when the feature is off.
func (s *server) factory() *harness.Factory { return s.H.FactoryOf() }

func (s *server) routeFactory() {
	if s.factory() == nil {
		return
	}
	if e := s.opt.Factory.Escalator; e != nil {
		e.bind(s)
	}
	if h := s.opt.Factory.Hooks; h != nil {
		h.bind(s)
	}
	s.Route("GET /projects/{pid}/tasks", s.listTasks)
	s.Route("POST /projects/{pid}/tasks", s.createTask)
	s.Route("GET /projects/{pid}/tasks/{tid}", s.getTask)
	s.Route("POST /projects/{pid}/tasks/{tid}/cancel", s.cancelTask)
	s.Route("POST /projects/{pid}/tasks/{tid}/resume", s.resumeTask)
	s.Route("GET /projects/{pid}/triggers", s.listTriggers)
	s.Route("POST /projects/{pid}/triggers", s.createTrigger)
	s.Route("DELETE /projects/{pid}/triggers/{trid}", s.deleteTrigger)
	s.Route("GET /projects/{pid}/factory/report", s.factoryReport)
	s.Route("GET /projects/{pid}/factory/status", s.factoryStatus)
	s.Route("GET /projects/{pid}/factory/learning", s.factoryLearning)
	s.Mux.Handle("POST /hooks/github", s.factory().WebhookHandler())
	s.Mux.Handle("POST /api/hooks/github", s.factory().WebhookHandler())
}

// inProject is the caller of a project route for the audit log and the feed: those routes resolve no thread, so
// the Caller carries no project and its events would reach nobody but the actor.
func inProject(c Caller, projectID string) Caller {
	c.ProjectID = projectID
	return c
}

// taskOf loads the task of the path and checks it belongs to the project.
func (s *server) taskOf(w http.ResponseWriter, r *http.Request, pid string) (*factory.Task, bool) {
	t, err := s.factory().Tasks.Get(r.Context(), r.PathValue("tid"))
	if errors.Is(err, factory.ErrNotFound) || err == nil && t.ProjectID != pid {
		s.FailAccess(w, errNotFound)
		return nil, false
	}
	if err != nil {
		fail(w, err)
		return nil, false
	}
	return t, true
}

func (s *server) listTasks(w http.ResponseWriter, r *http.Request, c Caller) {
	p, _, ok := s.project(w, r, c, store.RoleViewer)
	if !ok {
		return
	}
	f := factory.Filter{ProjectID: p.ID, Limit: min(limitParam(r, 100), 500)}
	if st := r.URL.Query().Get("state"); st != "" {
		for _, v := range strings.Split(st, ",") {
			if state := factory.State(v); state.Valid() {
				f.States = append(f.States, state)
			}
		}
	}
	ts, err := s.factory().Tasks.List(r.Context(), f)
	if err != nil {
		fail(w, err)
		return
	}
	if ts == nil {
		ts = []factory.Task{}
	}
	writeJSON(w, http.StatusOK, ts)
}

type taskBody struct {
	Title       string         `json:"title"`
	Spec        string         `json:"spec"`
	Role        string         `json:"role"`
	Model       string         `json:"model"`
	Policy      string         `json:"policy"`
	Repo        string         `json:"repo"`
	BaseBranch  string         `json:"baseBranch"`
	Budget      factory.Budget `json:"budget"`
	MaxAttempts int            `json:"maxAttempts"`
	AutoMerge   bool           `json:"autoMerge"`
	DependsOn   []string       `json:"dependsOn"`
	Labels      []string       `json:"labels"`
	Priority    int            `json:"priority"`
	// Acknowledged is the token of the check's answer the person saw (a 409 related_work): create anyway.
	Acknowledged string `json:"acknowledged"`
}

func (s *server) createTask(w http.ResponseWriter, r *http.Request, c Caller) {
	p, role, ok := s.project(w, r, c, store.RoleMember)
	if !ok {
		return
	}
	var b taskBody
	if !decode(w, r, &b) {
		return
	}
	switch b.Policy {
	case "", factory.PolicySupervised, factory.PolicySandboxed, factory.PolicyAutonomous:
	default:
		writeError(w, http.StatusBadRequest, "invalid_policy", "policy must be supervised, sandboxed or autonomous.")
		return
	}
	// The run's GitHub token is minted for the task's repository, so it is always the project's own.
	repo, ok := scopeRepo(w, p, b.Repo)
	if !ok {
		return
	}
	if err := validBudget(b.Budget); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_budget", err.Error())
		return
	}
	// Merging without a human is the owner's decision.
	if b.AutoMerge && !store.RoleAtLeast(role, store.RoleOwner) {
		writeError(w, http.StatusForbidden, "forbidden", "only a project owner can allow automatic merging.")
		return
	}
	base := b.BaseBranch
	if base == "" {
		base = p.DefaultBranch
	}
	release, ok := s.guardCreate(r.Context(), w, c.Actor, work.Draft{ProjectID: p.ID, Kind: work.KindTask, Title: b.Title, Body: b.Spec}, b.Acknowledged, checkOpts{})
	if !ok {
		return
	}
	defer release()
	t, _, err := s.factory().Tasks.Create(r.Context(), factory.Task{
		ProjectID: p.ID, Owner: c.Actor, Title: b.Title, Spec: b.Spec, Role: b.Role, Model: b.Model, Policy: b.Policy,
		Repo: repo, BaseBranch: base, Budget: b.Budget, MaxAttempts: b.MaxAttempts, AutoMerge: b.AutoMerge,
		DependsOn: b.DependsOn, Labels: b.Labels, Priority: b.Priority,
		Source: factory.Source{Kind: factory.SourceManual},
	})
	if errors.Is(err, factory.ErrInvalid) {
		writeError(w, http.StatusBadRequest, "invalid_task", err.Error())
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	s.factory().Tasks.Kick()
	s.note(inProject(c, p.ID), "", "task.create", map[string]any{"task": t.ID, "title": t.Title}, FeedEvent{Type: "task.created", Title: t.Title})
	writeJSON(w, http.StatusCreated, t)
}

func (s *server) getTask(w http.ResponseWriter, r *http.Request, c Caller) {
	p, _, ok := s.project(w, r, c, store.RoleViewer)
	if !ok {
		return
	}
	t, ok := s.taskOf(w, r, p.ID)
	if !ok {
		return
	}
	ev, err := s.factory().Tasks.Events(r.Context(), t.ID, 200)
	if err != nil {
		fail(w, err)
		return
	}
	if ev == nil {
		ev = []factory.TaskEvent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"task": t, "events": ev})
}

func (s *server) cancelTask(w http.ResponseWriter, r *http.Request, c Caller) {
	p, _, ok := s.project(w, r, c, store.RoleMember)
	if !ok {
		return
	}
	t, ok := s.taskOf(w, r, p.ID)
	if !ok {
		return
	}
	if err := s.factory().Tasks.Cancel(r.Context(), t.ID); err != nil {
		if errors.Is(err, factory.ErrConflict) {
			writeError(w, http.StatusConflict, "conflict", "The task already finished.")
			return
		}
		fail(w, err)
		return
	}
	s.note(inProject(c, p.ID), t.ThreadID, "task.cancel", map[string]any{"task": t.ID}, FeedEvent{Type: "task.updated", Title: t.Title})
	w.WriteHeader(http.StatusAccepted)
}

func (s *server) resumeTask(w http.ResponseWriter, r *http.Request, c Caller) {
	p, role, ok := s.project(w, r, c, store.RoleMember)
	if !ok {
		return
	}
	t, ok := s.taskOf(w, r, p.ID)
	if !ok {
		return
	}
	var b struct {
		Feedback string          `json:"feedback"`
		Budget   *factory.Budget `json:"budget"`
	}
	if !decode(w, r, &b) {
		return
	}
	if t.State != factory.StateBlocked {
		writeError(w, http.StatusConflict, "conflict", "Only a blocked task can be resumed.")
		return
	}
	if b.Budget != nil && !s.changeBudget(w, r, c, role, t, *b.Budget) {
		return
	}
	feedback := strings.TrimSpace(b.Feedback)
	if feedback == "" {
		feedback = "A human unblocked this task. Continue."
	} else {
		feedback = "A human says: " + feedback
	}
	if err := s.factory().Tasks.Resume(r.Context(), t.ID, feedback); err != nil {
		fail(w, err)
		return
	}
	s.factory().Tasks.Kick()
	s.note(inProject(c, p.ID), t.ThreadID, "task.resume", map[string]any{"task": t.ID}, FeedEvent{Type: "task.updated", Title: t.Title})
	w.WriteHeader(http.StatusAccepted)
}

// validBudget accepts a cap of zero (none) or more on each axis; the JSON decoder already refuses what is not a
// number, so what is left to refuse is a negative or a non-finite one.
func validBudget(b factory.Budget) error {
	if math.IsNaN(b.MaxUSD) || math.IsInf(b.MaxUSD, 0) || b.MaxUSD < 0 {
		return errors.New("budget.maxUsd must be a number >= 0")
	}
	if b.MaxTokens < 0 {
		return errors.New("budget.maxTokens must be a number >= 0")
	}
	return nil
}

func describeBudget(b factory.Budget) string {
	usd, tokens := "no $ cap", "no token cap"
	if b.MaxUSD > 0 {
		usd = money.FormatUSD(b.MaxUSD)
	}
	if b.MaxTokens > 0 {
		tokens = fmt.Sprintf("%d tokens", b.MaxTokens)
	}
	return usd + ", " + tokens
}

// changeBudget replaces the cap of a blocked task before it is resumed. The budget is the choice of whoever created
// the task, so only that person or a project owner may move it; a cap the task has already reached would block it
// again at once, so it is refused with what the task spent. It writes the failure response and returns false when
// the task must not be resumed.
func (s *server) changeBudget(w http.ResponseWriter, r *http.Request, c Caller, role string, t *factory.Task, b factory.Budget) bool {
	err := s.applyBudget(r.Context(), c.Actor, role, t, b)
	var de *dispatchError
	switch {
	case errors.As(err, &de):
		writeError(w, de.status, de.code, de.msg)
		return false
	case err != nil:
		fail(w, err)
		return false
	}
	return true
}

// applyBudget replaces the cap of a blocked task for actor (see changeBudget); a refusal is a *dispatchError.
func (s *server) applyBudget(ctx context.Context, actor, role string, t *factory.Task, b factory.Budget) error {
	if t.Owner != actor && !store.RoleAtLeast(role, store.RoleOwner) {
		return &dispatchError{http.StatusForbidden, "forbidden", "only the task's creator or a project owner can change its budget."}
	}
	if err := validBudget(b); err != nil {
		return &dispatchError{http.StatusBadRequest, "invalid_budget", err.Error()}
	}
	if b.MaxUSD > 0 && b.MaxUSD <= t.Spent.USD || b.MaxTokens > 0 && b.MaxTokens <= t.Spent.Tokens {
		return &dispatchError{http.StatusBadRequest, "invalid_budget",
			fmt.Sprintf("the task already spent %s and %d tokens; set a higher cap, or 0 to remove it.", money.FormatUSD(t.Spent.USD), t.Spent.Tokens)}
	}
	_, err := s.factory().Store.UpdateTask(ctx, t.ID, factory.Patch{IfState: []factory.State{factory.StateBlocked}, Budget: &b})
	if errors.Is(err, factory.ErrConflict) {
		return &dispatchError{http.StatusConflict, "conflict", "Only a blocked task can be resumed."}
	}
	if err != nil {
		return err
	}
	text := fmt.Sprintf("budget changed by %s: %s -> %s", actor, describeBudget(t.Budget), describeBudget(b))
	e := factory.TaskEvent{TaskID: t.ID, Kind: factory.EventBudget, Text: text, Data: map[string]any{"actor": actor, "from": t.Budget, "to": b}, At: time.Now()}
	// The cap is already stored; a lost history line must not leave the task blocked.
	if err := s.factory().Store.AppendEvent(ctx, e); err != nil {
		slog.Warn("product: recording a budget change failed", "task", t.ID, "error", err)
	}
	return nil
}

func (s *server) listTriggers(w http.ResponseWriter, r *http.Request, c Caller) {
	p, _, ok := s.project(w, r, c, store.RoleViewer)
	if !ok {
		return
	}
	ts, err := s.factory().Store.ListTriggers(r.Context(), p.ID)
	if err != nil {
		fail(w, err)
		return
	}
	if ts == nil {
		ts = []factory.Trigger{}
	}
	writeJSON(w, http.StatusOK, ts)
}

// projectRepo is the project's own repository as "owner/name", spelled as the URL spells it ("" when the project
// has none). Every task and trigger of the project is bound to it: the GitHub App token minted for a run reaches
// whatever repository the App is installed on, so the repository must never come from the request.
func projectRepo(p *store.Project) string {
	if o, n, ok := ParseRepo(p.RepoURL); ok {
		return o + "/" + n
	}
	// A repository on another code host is "host/path"; whether the host is registered is the forge's business.
	if ref, ok := githost.ParseRepoURL(p.RepoURL); ok && ref.Host != "" {
		return ref.Repo()
	}
	return ""
}

// scopeRepo checks a repository named in a request against the project's own: empty or the same repository
// (case-insensitively) is accepted and yields the project's spelling; anything else is refused with 400 invalid_repo.
func scopeRepo(w http.ResponseWriter, p *store.Project, named string) (string, bool) {
	own := projectRepo(p)
	named = strings.TrimSpace(named)
	if named == "" || own != "" && strings.EqualFold(named, own) {
		return own, true
	}
	writeError(w, http.StatusBadRequest, "invalid_repo", "tasks run in the project's own repository.")
	return "", false
}

func (s *server) createTrigger(w http.ResponseWriter, r *http.Request, c Caller) {
	p, _, ok := s.project(w, r, c, store.RoleOwner)
	if !ok {
		return
	}
	// A trigger without "enabled" is on: the documented body has no such field and a stored-off trigger never fires.
	var body struct {
		factory.Trigger
		Enabled *bool `json:"enabled"`
	}
	if !decode(w, r, &body) {
		return
	}
	t := body.Trigger
	t.ID, t.ProjectID, t.Owner, t.Enabled = "", p.ID, c.Actor, body.Enabled == nil || *body.Enabled
	if strings.TrimSpace(t.Name) == "" || strings.TrimSpace(t.Template.Title) == "" {
		writeError(w, http.StatusBadRequest, "invalid_trigger", "name and template.title are required.")
		return
	}
	if err := validBudget(t.Template.Budget); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_budget", "template."+err.Error())
		return
	}
	// The trigger's tasks run in the project's repository and nowhere else (a template is rejected, not rendered).
	repo, ok := scopeRepo(w, p, t.Template.Repo)
	if !ok {
		return
	}
	t.Template.Repo = repo
	if t.Template.BaseBranch == "" {
		t.Template.BaseBranch = p.DefaultBranch
	}
	switch t.Kind {
	case factory.TriggerCron:
	case factory.TriggerWebhook:
		if strings.TrimSpace(t.Event) == "" {
			writeError(w, http.StatusBadRequest, "invalid_trigger", "a webhook trigger needs an event, for example issues.labeled.")
			return
		}
		if repo == "" {
			writeError(w, http.StatusBadRequest, "invalid_trigger", "connect a repository first: a webhook trigger fires only for events of the project's repository.")
			return
		}
		// A webhook delivery carries events of every repository the App is installed on; only this project's reach it.
		match := make(map[string]string, len(t.Match)+1)
		for k, v := range t.Match {
			match[k] = v
		}
		match["repo"] = repo
		t.Match = match
	default:
		writeError(w, http.StatusBadRequest, "invalid_trigger", "kind must be cron or webhook.")
		return
	}
	// Register validates the schedule and renders the template once, for both kinds.
	out, err := s.factory().Triggers.Register(r.Context(), t)
	if errors.Is(err, factory.ErrInvalid) {
		writeError(w, http.StatusBadRequest, "invalid_trigger", err.Error())
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	s.note(inProject(c, p.ID), "", "trigger.create", map[string]any{"trigger": out.ID, "name": out.Name}, FeedEvent{Type: "project.changed"})
	writeJSON(w, http.StatusCreated, out)
}

func (s *server) deleteTrigger(w http.ResponseWriter, r *http.Request, c Caller) {
	p, _, ok := s.project(w, r, c, store.RoleOwner)
	if !ok {
		return
	}
	tr, err := s.factory().Store.GetTrigger(r.Context(), r.PathValue("trid"))
	if errors.Is(err, factory.ErrNotFound) || err == nil && tr.ProjectID != p.ID {
		s.FailAccess(w, errNotFound)
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	if err := s.factory().Store.DeleteTrigger(r.Context(), tr.ID); err != nil {
		fail(w, err)
		return
	}
	s.note(inProject(c, p.ID), "", "trigger.delete", map[string]any{"trigger": tr.ID}, FeedEvent{Type: "project.changed"})
	w.WriteHeader(http.StatusNoContent)
}

// factoryStatus tells a project's members whether the merge review is independent of the model that writes the change.
// Only the verdict is returned, not the model or any other configuration; viewers do not see it.
func (s *server) factoryStatus(w http.ResponseWriter, r *http.Request, c Caller) {
	p, role, ok := s.project(w, r, c, store.RoleMember)
	if !ok {
		return
	}
	mode := s.opt.Factory.Review
	if mode == "" {
		mode = ReviewOff
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"projectId": p.ID, "review": mode, "independentReview": mode == ReviewIndependent,
		"canAutoMerge": store.RoleAtLeast(role, store.RoleOwner),
	})
}

func (s *server) factoryReport(w http.ResponseWriter, r *http.Request, c Caller) {
	p, _, ok := s.project(w, r, c, store.RoleViewer)
	if !ok {
		return
	}
	days := 7
	if n, err := strconv.Atoi(r.URL.Query().Get("days")); err == nil && n > 0 {
		days = min(n, 90)
	}
	since := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	rep, err := s.factory().Report(r.Context(), p.ID, since)
	if err != nil {
		fail(w, err)
		return
	}
	if s.opt.Usage != nil && s.opt.Usage.Store != nil { // the per-day and per-model breakdowns come from the ledger
		for _, g := range []string{usage.GroupDay, usage.GroupModel} {
			u, err := s.usageStore().Report(r.Context(), usage.Query{ProjectID: p.ID, From: since, Group: g})
			if err != nil {
				fail(w, err)
				return
			}
			rows := make([]harness.SpendBreakdown, 0, len(u.Rows))
			for _, x := range u.Rows {
				rows = append(rows, harness.SpendBreakdown{Key: x.Key, USD: x.CostUSD, Runs: x.Runs, InputTokens: x.InputTokens, OutputTokens: x.OutputTokens,
					CacheReadTokens: x.CacheReadTokens, CacheWriteTokens: x.CacheWriteTokens, Unpriced: x.Unpriced})
			}
			if g == usage.GroupDay {
				rep.ByDay = rows
			} else {
				rep.ByModel = rows
			}
		}
	}
	writeJSON(w, http.StatusOK, rep)
}

// factoryLearning serves the learning dataset of a project: its rows, the failure clusters mined from them, or the
// standings of the prompt experiment.
func (s *server) factoryLearning(w http.ResponseWriter, r *http.Request, c Caller) {
	p, _, ok := s.project(w, r, c, store.RoleViewer)
	if !ok {
		return
	}
	f := s.factory()
	if f.Dataset == nil {
		s.FailAccess(w, errNotFound)
		return
	}
	q := r.URL.Query()
	switch view := q.Get("view"); view {
	case "clusters", "experiment":
		n, _ := strconv.Atoi(q.Get("n"))
		if view == "clusters" {
			n, _ = strconv.Atoi(q.Get("min"))
		}
		v, err := f.LearningView(r.Context(), p.ID, view, n)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, v)
	default:
		w.Header().Set("Content-Type", "application/x-ndjson")
		if err := f.WriteLearningRows(r.Context(), w, p.ID); err != nil {
			fail(w, err)
		}
	}
}
