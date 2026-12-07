package product

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/7ar-chat/harness/core/factory"
	"github.com/7ar-chat/harness/core/requirements"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/work"
	"github.com/7ar-chat/harness/core/workflows"
	"github.com/7ar-chat/harness/hosts/client"
	"github.com/7ar-chat/harness/hosts/inproc"
	"github.com/7ar-chat/harness/sdk"
)

// The work layer: core/work's Service over the product's carriers. A session is a store thread linked to a project
// (team store), a task is a factory task, a requirement comes from core/requirements and a run from core/workflows;
// each maps onto one work.Item with a normalised State and, when it waits for a person, a Need. Every surface (the web
// below /api/work, the MCP server, the assistant, the triggers and intake) reads and changes work through it, so the
// visibility rules are those of the web handlers and creating work always goes through Check (see work_check.go).
//
// Visibility: a project item is seen by the project's members (viewers included) and acted on by members and owners
// (a viewer acting gets ErrForbidden, a non-member ErrNotFound); a personal session is its owner's alone.

// workService implements work.Service for a team server.
type workService struct{ s *server }

var _ work.Service = (*workService)(nil)

const (
	workDefaultLimit = 50
	workMaxLimit     = 200
	// workScan bounds what is read per project and carrier.
	workScan = 500
)

// workEntry is an item with the carrier it came from (exactly one of task, req, run, thread is set).
type workEntry struct {
	item work.Item
	// spec is what was asked (a task's spec, a requirement's body), for the check and the detail.
	spec   string
	task   *factory.Task
	req    *requirements.Requirement
	run    *workflows.Run
	thread *store.Thread
	meta   store.ThreadMeta
	// role is the actor's role in the item's project ("" for a personal session of the actor).
	role string
}

// ---- URLs ----

// workPath is the web route of an item (the app uses hash routing).
func workPath(kind work.Kind, projectID, id string) string {
	switch kind {
	case work.KindSession:
		return "/t/" + id
	case work.KindTask:
		return "/p/" + projectID + "?tab=tasks&task=" + id
	case work.KindRequirement:
		return "/p/" + projectID + "?tab=requirements&req=" + id
	case work.KindRun:
		return "/p/" + projectID + "?tab=workflows&run=" + id
	}
	return ""
}

// workURL is the item's page: absolute when the server knows its public address.
func (s *server) workURL(kind work.Kind, projectID, id string) string {
	p := workPath(kind, projectID, id)
	if base := s.configuredBase(); base != "" {
		return base + "/#" + p
	}
	return p
}

// ---- state mapping ----

// readyToMerge is the block reason of a task whose pull request is green and approved and waits for a human to merge
// it (features/factory/forge.ReadyReason; product does not import the features, a test keeps the two equal).
const readyToMerge = "ready to merge: awaiting a human"

// taskNeed maps a blocked task's reason onto what it waits for.
func taskNeed(t factory.Task) *work.Need {
	r := t.BlockedReason
	low := strings.ToLower(r)
	switch {
	case r == readyToMerge:
		return &work.Need{Kind: work.NeedMerge, Reason: r}
	case strings.Contains(low, "budget exhausted"):
		return &work.Need{Kind: work.NeedBudget, Reason: r}
	case strings.Contains(low, "the same way"):
		return &work.Need{Kind: work.NeedRepeatedFailure, Reason: r}
	}
	return &work.Need{Kind: work.NeedBlocked, Reason: r}
}

// threadNeed is what a thread waits for: a tool approval or an answer (nil when neither).
func threadNeed(th *store.Thread) *work.Need {
	if th == nil {
		return nil
	}
	if a := th.PendingApproval; a != nil {
		return &work.Need{Kind: work.NeedApproval, Tool: a.ToolName, Input: clip(a.ToolInputPreview, 2000), Reason: "approve or deny " + a.ToolName}
	}
	if q := th.PendingQuestion; q != nil {
		return &work.Need{Kind: work.NeedAnswer, Question: q.Question, Reason: "the agent asked a question"}
	}
	return nil
}

// taskState maps a task (and the thread of its current attempt, which may wait for an approval) onto work.State.
func taskState(t factory.Task, th *store.Thread) (work.State, *work.Need) {
	switch t.State {
	case factory.StatePending, factory.StateReady:
		return work.StateQueued, nil
	case factory.StateRunning, factory.StateReview:
		if n := threadNeed(th); n != nil {
			return work.StateNeedsYou, n
		}
		if t.State == factory.StateReview {
			return work.StateInReview, nil
		}
		return work.StateRunning, nil
	case factory.StateBlocked:
		return work.StateNeedsYou, taskNeed(t)
	case factory.StateDone:
		return work.StateDone, nil
	case factory.StateFailed:
		return work.StateFailed, nil
	case factory.StateCancelled:
		return work.StateCancelled, nil
	}
	return work.StateQueued, nil
}

// sessionState maps a thread (statusOf) onto work.State. A session never ends: a failed last run waits for a person.
func sessionState(th *store.Thread) (work.State, *work.Need) {
	switch st := statusOf(th); st {
	case "waiting_approval", "waiting_input":
		return work.StateNeedsYou, threadNeed(th)
	case "failed":
		return work.StateNeedsYou, &work.Need{Kind: work.NeedBlocked, Reason: "the last run failed"}
	case store.StatusQueued:
		return work.StateQueued, nil
	case store.StatusRunning:
		return work.StateRunning, nil
	default:
		return work.StateIdle, nil // anything else is not a live run: never "running"
	}
}

// requirementState maps a requirement onto work.State; a flag (a failed or blocked task) is a reason to look.
func requirementState(r requirements.Requirement) (work.State, *work.Need) {
	switch r.Status {
	case requirements.StatusBacklog, requirements.StatusReady:
		return work.StateQueued, nil
	case requirements.StatusInProgress, requirements.StatusInReview:
		if r.Flag != "" {
			return work.StateNeedsYou, &work.Need{Kind: work.NeedBlocked, Reason: r.Flag}
		}
		if r.Status == requirements.StatusInReview {
			return work.StateInReview, nil
		}
		return work.StateRunning, nil
	case requirements.StatusDone:
		return work.StateDone, nil
	case requirements.StatusRejected:
		return work.StateCancelled, nil
	}
	return work.StateQueued, nil
}

// waitingGate is the first step of a run that waits for a person (a gate, or a command waiting for approval).
func waitingGate(r workflows.Run) (workflows.Node, *workflows.NodeRun, bool) {
	for i := range r.Steps {
		if r.Steps[i].State != workflows.NodeWaiting {
			continue
		}
		if n, ok := r.Node(r.Steps[i].NodeID); ok {
			return n, &r.Steps[i], true
		}
	}
	return workflows.Node{}, nil, false
}

// runState maps a workflow run onto work.State.
func runState(r workflows.Run) (work.State, *work.Need) {
	switch r.State {
	case workflows.RunRunning:
		if n, _, ok := waitingGate(r); ok {
			return work.StateNeedsYou, &work.Need{Kind: work.NeedGate, Reason: gateTitle(n)}
		}
		return work.StateRunning, nil
	case workflows.RunPaused:
		if n, _, ok := waitingGate(r); ok {
			return work.StateNeedsYou, &work.Need{Kind: work.NeedGate, Reason: gateTitle(n)}
		}
		return work.StateNeedsYou, &work.Need{Kind: work.NeedBlocked, Reason: "the run is paused"}
	case workflows.RunDone:
		return work.StateDone, nil
	case workflows.RunFailed:
		return work.StateFailed, nil
	case workflows.RunCancelled:
		return work.StateCancelled, nil
	}
	return work.StateRunning, nil
}

// viaOfSource says where a task came from, in the words of work.Item.Via.
func viaOfSource(kind string) string {
	switch kind {
	case factory.SourceManual, factory.SourceSession, "":
		return string(work.ChannelWeb)
	case factory.SourceGitHub, factory.SourceCron:
		return string(work.ChannelTrigger)
	case factory.SourceSupervisor:
		return string(work.ChannelAssistant)
	case factory.SourceWorkflow:
		return "workflow"
	case factory.SourceDelegate:
		return "agent"
	}
	return kind
}

// sourceOfChannel is the Source.Kind a task created from a channel records (read back by viaOfSource).
func sourceOfChannel(c work.Channel) string {
	switch c {
	case work.ChannelWeb, "":
		return factory.SourceManual
	case work.ChannelAssistant:
		return factory.SourceSupervisor
	}
	return string(c)
}

// ---- items ----

func (s *server) taskEntry(t factory.Task, projectName, role string, th *store.Thread) workEntry {
	st, need := taskState(t, th)
	it := work.Item{Kind: work.KindTask, ID: t.ID, ProjectID: t.ProjectID, ProjectName: projectName, Title: t.Title, Owner: t.Owner,
		Via: viaOfSource(t.Source.Kind), State: st, RawState: string(t.State), Need: need, ParentID: t.ParentID,
		URL: s.workURL(work.KindTask, t.ProjectID, t.ID), CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt}
	if t.PR.Number > 0 {
		pr := &work.PR{Number: t.PR.Number, URL: t.PR.URL, State: "open"}
		switch t.State {
		case factory.StateDone:
			pr.State = "merged"
		case factory.StateFailed, factory.StateCancelled:
			pr.State = "closed"
		}
		it.PR = pr
	}
	switch {
	case t.State == factory.StateBlocked:
		it.Summary = t.BlockedReason
	case t.State == factory.StateFailed:
		it.Summary = t.Error
	case need != nil:
		it.Summary = need.Reason
	case t.Result != "":
		it.Summary = t.Result
	}
	it.Summary = oneLine(it.Summary, 300)
	if t.Attempts > 0 {
		it.Progress = fmt.Sprintf("attempt %d", t.Attempts)
		if t.MaxAttempts > 0 {
			it.Progress += fmt.Sprintf(" of %d", t.MaxAttempts)
		}
	}
	return workEntry{item: it, spec: t.Spec, task: &t, role: role}
}

func (s *server) sessionEntry(th *store.Thread, meta store.ThreadMeta, projectName, role string) workEntry {
	st, need := sessionState(th)
	it := work.Item{Kind: work.KindSession, ID: th.ID, ProjectID: meta.ProjectID, ProjectName: projectName, Title: th.Title,
		Owner: firstNonEmpty(meta.CreatedBy, meta.Owner), State: st, RawState: statusOf(th), Need: need,
		URL: s.workURL(work.KindSession, meta.ProjectID, th.ID), CreatedAt: th.CreatedAt, UpdatedAt: th.UpdatedAt}
	if need != nil {
		it.Summary = need.Reason
		if need.Question != "" {
			it.Summary = oneLine(need.Question, 300)
		}
	}
	return workEntry{item: it, thread: th, meta: meta, role: role}
}

func (s *server) requirementEntry(r requirements.Requirement, projectName, role string) workEntry {
	st, need := requirementState(r)
	it := work.Item{Kind: work.KindRequirement, ID: r.ID, ProjectID: r.ProjectID, ProjectName: projectName, Title: r.Title, Owner: r.Author,
		Via: string(work.ChannelWeb), State: st, RawState: string(r.Status), Need: need,
		URL: s.workURL(work.KindRequirement, r.ProjectID, r.ID), CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, Summary: oneLine(r.Flag, 300)}
	if r.Source.Kind != "" && r.Source.Kind != requirements.SourceManual {
		it.Via = string(work.ChannelIntake)
	}
	if r.PR.Number > 0 {
		it.PR = &work.PR{Number: r.PR.Number, URL: r.PR.URL, State: firstNonEmpty(r.PR.State, "open")}
	}
	return workEntry{item: it, spec: r.Body, req: &r, role: role}
}

func (s *server) runEntry(r workflows.Run, projectName, role string) workEntry {
	st, need := runState(r)
	it := work.Item{Kind: work.KindRun, ID: r.ID, ProjectID: r.ProjectID, ProjectName: projectName, Title: r.WorkflowName, Owner: r.Owner,
		Via: "workflow", State: st, RawState: string(r.State), Need: need, ParentID: firstNonEmpty(r.ParentRunID, r.RequirementID),
		URL: s.workURL(work.KindRun, r.ProjectID, r.ID), CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	switch {
	case need != nil:
		it.Summary = need.Reason
	case r.State == workflows.RunFailed:
		it.Summary = oneLine(r.Error, 300)
	}
	return workEntry{item: it, run: &r, role: role}
}

// oneLine is s on one line, cut to n runes.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// ---- reading a project ----

type scanOpts struct {
	kinds  map[work.Kind]bool // nil: every kind
	closed bool               // keep done, failed and cancelled items (and sessions idle for long)
}

func (o scanOpts) want(k work.Kind) bool { return o.kinds == nil || o.kinds[k] }

// projectEntries reads the work of one project. A thread that carries a task (its current attempt, or a session that
// opened a pull request) is the task's: it is not listed again as a session.
func (s *server) projectEntries(ctx context.Context, p store.ProjectRole, o scanOpts) ([]workEntry, error) {
	var out []workEntry
	byThread := map[string]bool{}
	threads := map[string]*store.Thread{}
	f := s.factory()
	var tasks []factory.Task
	if f != nil {
		ts, err := f.Tasks.List(ctx, factory.Filter{ProjectID: p.ID, Limit: workScan})
		if err != nil {
			return nil, err
		}
		tasks = ts
		for _, t := range ts {
			if t.ThreadID != "" {
				byThread[t.ThreadID] = true
			}
		}
	}
	metas, err := s.team.ListProjectThreads(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	reqOf := map[string]string{} // thread or task id -> requirement id
	var reqs []requirements.Requirement
	if s.opt.Requirements != nil {
		reqs, err = s.opt.Requirements.List(ctx, requirements.Filter{ProjectID: p.ID, Limit: workScan})
		if err != nil {
			return nil, err
		}
		for _, r := range reqs {
			for _, id := range r.ThreadIDs {
				reqOf[id] = r.ID
			}
			for _, id := range r.TaskIDs {
				reqOf[id] = r.ID
			}
		}
	}
	for _, m := range metas {
		if m.Kind == store.ThreadSupervisor {
			continue
		}
		th, err := s.H.Store.GetThread(ctx, m.Owner, m.ThreadID)
		if err != nil {
			continue // deleted behind our back
		}
		threads[th.ID] = th
		if byThread[th.ID] || !o.want(work.KindSession) {
			continue
		}
		if !o.closed && statusOf(th) == "idle" && now.Sub(th.UpdatedAt) >= idleWindow {
			continue // an idle session nobody touched for weeks drops off, as on the board
		}
		if f != nil {
			// The thread of an earlier attempt of a task (or of a delegated run) is the task's too.
			if ti, err := f.Store.GetThreadInfo(ctx, th.ID); err == nil && ti.TaskID != "" {
				continue
			}
		}
		e := s.sessionEntry(th, m, p.Name, p.Role)
		e.item.ParentID = reqOf[th.ID]
		out = append(out, e)
	}
	if o.want(work.KindTask) {
		for _, t := range tasks {
			if t.Source.Kind == factory.SourceDelegate {
				continue // a sub-run of another task's agent, not work someone handed over
			}
			e := s.taskEntry(t, p.Name, p.Role, threads[t.ThreadID])
			if e.item.ParentID == "" {
				e.item.ParentID = reqOf[t.ID]
			}
			out = append(out, e)
		}
	}
	if o.want(work.KindRequirement) {
		for _, r := range reqs {
			out = append(out, s.requirementEntry(r, p.Name, p.Role))
		}
	}
	if o.want(work.KindRun) && s.opt.Workflows != nil {
		runs, err := s.opt.Workflows.ListRuns(ctx, workflows.RunFilter{ProjectID: p.ID, Limit: workScan})
		if err != nil {
			return nil, err
		}
		for _, r := range runs {
			out = append(out, s.runEntry(r, p.Name, p.Role))
		}
	}
	if !o.closed {
		out = slices.DeleteFunc(out, func(e workEntry) bool { return !e.item.State.Open() })
	}
	return out, nil
}

// personalEntries are the actor's sessions outside any project.
func (s *server) personalEntries(ctx context.Context, login string, o scanOpts) ([]workEntry, error) {
	if !o.want(work.KindSession) {
		return nil, nil
	}
	ths, err := s.H.Store.ListThreads(ctx, login, workScan, nil)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	var out []workEntry
	for _, t := range ths {
		m := store.ThreadMeta{ThreadID: t.ID, Owner: login, CreatedBy: login, Kind: store.ThreadChat}
		if meta, err := s.team.GetThreadMeta(ctx, t.ID); err == nil {
			if meta.ProjectID != "" || meta.Kind == store.ThreadSupervisor {
				continue
			}
			m = *meta
		}
		if !o.closed && statusOf(t) == "idle" && now.Sub(t.UpdatedAt) >= idleWindow {
			continue
		}
		out = append(out, s.sessionEntry(t, m, "", ""))
	}
	return out, nil
}

// ---- access ----

// workRole is the actor's role in a project: ErrNotFound for a non-member.
func (s *server) workRole(ctx context.Context, projectID, login string) (string, error) {
	role, err := s.team.MemberRole(ctx, projectID, login)
	if errors.Is(err, store.ErrNotFound) {
		return "", work.ErrNotFound
	}
	return role, err
}

func (s *server) projectName(ctx context.Context, id string) string {
	if p, err := s.team.GetProject(ctx, id); err == nil {
		return p.Name
	}
	return ""
}

// ---- the Service ----

// List implements work.Service.
func (w *workService) List(ctx context.Context, actor work.Actor, f work.Filter) ([]work.Item, error) {
	s := w.s
	if actor.Login == "" {
		return nil, work.ErrForbidden
	}
	o := scanOpts{closed: f.IncludeClosed}
	for _, st := range f.States {
		if !st.Open() {
			o.closed = true
		}
	}
	if len(f.Kinds) > 0 {
		o.kinds = map[work.Kind]bool{}
		for _, k := range f.Kinds {
			o.kinds[k] = true
		}
	}
	var entries []workEntry
	if f.ProjectID != "" {
		role, err := s.workRole(ctx, f.ProjectID, actor.Login)
		if err != nil {
			return nil, err
		}
		p, err := s.team.GetProject(ctx, f.ProjectID)
		if err != nil {
			return nil, work.ErrNotFound
		}
		entries, err = s.projectEntries(ctx, store.ProjectRole{Project: *p, Role: role}, o)
		if err != nil {
			return nil, err
		}
	} else {
		ps, err := s.team.ListProjects(ctx, actor.Login)
		if err != nil {
			return nil, err
		}
		for _, p := range ps {
			es, err := s.projectEntries(ctx, p, o)
			if err != nil {
				slog.Warn("work: reading a project failed", "project", p.ID, "error", err)
				continue // one project's failure must not hide the rest
			}
			entries = append(entries, es...)
		}
		mine, err := s.personalEntries(ctx, actor.Login, o)
		if err != nil {
			return nil, err
		}
		entries = append(entries, mine...)
	}
	var q *queryMatcher
	if strings.TrimSpace(f.Query) != "" {
		q = s.newQueryMatcher(ctx, f.Query, entries)
	}
	items := make([]work.Item, 0, len(entries))
	for i, e := range entries {
		switch {
		case len(f.States) > 0 && !slices.Contains(f.States, e.item.State):
			continue
		case f.Owner != "" && !strings.EqualFold(f.Owner, e.item.Owner):
			continue
		case q != nil && !q.match(i):
			continue
		}
		items = append(items, e.item)
	}
	sortItems(items)
	limit := f.Limit
	if limit <= 0 {
		limit = workDefaultLimit
	}
	limit = min(limit, workMaxLimit)
	if len(items) > limit {
		items = items[:limit]
	}
	w.fillRemote(ctx, actor, items)
	return items, nil
}

// sortItems puts what needs a person first, then the most recently updated.
func sortItems(items []work.Item) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i].State == work.StateNeedsYou, items[j].State == work.StateNeedsYou
		if a != b {
			return a
		}
		return items[i].UpdatedAt.After(items[j].UpdatedAt)
	})
}

// load reads one item, checking that the actor may see it.
func (w *workService) load(ctx context.Context, actor work.Actor, ref work.Ref) (*workEntry, error) {
	s := w.s
	if actor.Login == "" || ref.ID == "" {
		return nil, work.ErrNotFound
	}
	project := func(id string) (string, string, error) { // role, name
		role, err := s.workRole(ctx, id, actor.Login)
		if err != nil {
			return "", "", err
		}
		return role, s.projectName(ctx, id), nil
	}
	switch ref.Kind {
	case work.KindSession:
		meta, err := s.team.GetThreadMeta(ctx, ref.ID)
		if errors.Is(err, store.ErrNotFound) {
			meta = &store.ThreadMeta{ThreadID: ref.ID, Owner: actor.Login, CreatedBy: actor.Login, Kind: store.ThreadChat}
		} else if err != nil {
			return nil, err
		}
		if meta.Kind == store.ThreadSupervisor {
			return nil, work.ErrNotFound
		}
		role, name := "", ""
		if meta.ProjectID == "" {
			if meta.Owner != actor.Login {
				return nil, work.ErrNotFound
			}
		} else if role, name, err = project(meta.ProjectID); err != nil {
			return nil, err
		}
		th, err := s.H.Store.GetThread(ctx, meta.Owner, ref.ID)
		if err != nil {
			return nil, work.ErrNotFound
		}
		e := s.sessionEntry(th, *meta, name, role)
		return &e, nil
	case work.KindTask:
		f := s.factory()
		if f == nil {
			return nil, work.ErrNotFound
		}
		t, err := f.Tasks.Get(ctx, ref.ID)
		if errors.Is(err, factory.ErrNotFound) {
			return nil, work.ErrNotFound
		} else if err != nil {
			return nil, err
		}
		role, name := "", ""
		if t.ProjectID == "" {
			if t.Owner != actor.Login {
				return nil, work.ErrNotFound
			}
		} else if role, name, err = project(t.ProjectID); err != nil {
			return nil, err
		}
		var th *store.Thread
		if t.ThreadID != "" {
			if meta, err := s.team.GetThreadMeta(ctx, t.ThreadID); err == nil {
				th, _ = s.H.Store.GetThread(ctx, meta.Owner, t.ThreadID)
			}
		}
		e := s.taskEntry(*t, name, role, th)
		if s.opt.Requirements != nil && e.item.ParentID == "" {
			if rs, err := s.opt.Requirements.List(ctx, requirements.Filter{ProjectID: t.ProjectID, TaskID: t.ID, Limit: 1}); err == nil && len(rs) > 0 {
				e.item.ParentID = rs[0].ID
			}
		}
		return &e, nil
	case work.KindRequirement:
		if s.opt.Requirements == nil {
			return nil, work.ErrNotFound
		}
		r, err := s.opt.Requirements.Get(ctx, ref.ID)
		if errors.Is(err, requirements.ErrNotFound) {
			return nil, work.ErrNotFound
		} else if err != nil {
			return nil, err
		}
		role, name, err := project(r.ProjectID)
		if err != nil {
			return nil, err
		}
		e := s.requirementEntry(*r, name, role)
		return &e, nil
	case work.KindRun:
		if s.opt.Workflows == nil {
			return nil, work.ErrNotFound
		}
		r, err := s.opt.Workflows.GetRun(ctx, ref.ID)
		if errors.Is(err, workflows.ErrNotFound) {
			return nil, work.ErrNotFound
		} else if err != nil {
			return nil, err
		}
		role, name, err := project(r.ProjectID)
		if err != nil {
			return nil, err
		}
		e := s.runEntry(*r, name, role)
		return &e, nil
	}
	return nil, work.ErrNotFound
}

// canChange reports whether the actor may act on an entry: a member of its project, or the owner of a personal one.
func canChange(e *workEntry) bool {
	return e.item.ProjectID == "" || store.RoleAtLeast(e.role, store.RoleMember)
}

// Get implements work.Service.
func (w *workService) Get(ctx context.Context, actor work.Actor, ref work.Ref) (work.Detail, error) {
	e, err := w.load(ctx, actor, ref)
	if err != nil {
		return work.Detail{}, err
	}
	d := w.detail(ctx, e)
	d.Actions = w.actions(ctx, actor, e, d)
	if d.Need != nil {
		w.remoteNeed(ctx, actor, d, d.Need)
	}
	return d, nil
}

// detail is the item with its spec, its latest activity and its children; Actions are left to the caller.
func (w *workService) detail(ctx context.Context, e *workEntry) work.Detail {
	s := w.s
	d := work.Detail{Item: e.item, Spec: e.spec, Actions: []work.ActionKind{}}
	switch {
	case e.thread != nil:
		d.Recent = s.threadRecent(ctx, e.meta.Owner, e.thread.ID, 10)
	case e.task != nil:
		if ev, err := s.factory().Tasks.Events(ctx, e.task.ID, 10); err == nil {
			for _, x := range ev {
				d.Recent = append(d.Recent, x.At.UTC().Format("Jan 2 15:04")+" "+x.Kind+": "+oneLine(x.Text, 300))
			}
		}
		if e.task.ThreadID != "" {
			if meta, err := s.team.GetThreadMeta(ctx, e.task.ThreadID); err == nil {
				d.Recent = append(d.Recent, s.threadRecent(ctx, meta.Owner, e.task.ThreadID, 4)...)
			}
		}
		if f := s.factory(); f != nil {
			if subs, err := f.Tasks.List(ctx, factory.Filter{ParentID: e.task.ID, Limit: 50}); err == nil {
				for _, t := range subs {
					d.Children = append(d.Children, s.taskEntry(t, e.item.ProjectName, e.role, nil).item)
				}
			}
		}
	case e.req != nil:
		if f := s.factory(); f != nil {
			for _, id := range e.req.TaskIDs {
				if t, err := f.Tasks.Get(ctx, id); err == nil && t.ProjectID == e.req.ProjectID {
					d.Children = append(d.Children, s.taskEntry(*t, e.item.ProjectName, e.role, nil).item)
				}
			}
		}
		for _, id := range e.req.ThreadIDs {
			meta, err := s.team.GetThreadMeta(ctx, id)
			if err != nil || meta.ProjectID != e.req.ProjectID {
				continue
			}
			if th, err := s.H.Store.GetThread(ctx, meta.Owner, id); err == nil {
				d.Children = append(d.Children, s.sessionEntry(th, *meta, e.item.ProjectName, e.role).item)
			}
		}
	case e.run != nil:
		evs := e.run.Events
		if len(evs) > 10 {
			evs = evs[len(evs)-10:]
		}
		for _, x := range evs {
			line := x.At.UTC().Format("Jan 2 15:04") + " "
			if x.Actor != "" {
				line += x.Actor + ": "
			}
			d.Recent = append(d.Recent, line+oneLine(x.Text, 300))
		}
		if n, _, ok := waitingGate(*e.run); ok {
			summary := ""
			for _, dep := range n.DependsOn {
				if ds := e.run.Step(dep); ds != nil && ds.Result != "" {
					summary = ds.Result
					break
				}
			}
			d.Spec = "Gate: " + gateTitle(n)
			if summary != "" {
				d.Spec += "\n\n" + clip(summary, 1500)
			}
		}
	}
	return d
}

// threadRecent is the last n messages of a thread in plain lines, newest last.
func (s *server) threadRecent(ctx context.Context, owner, threadID string, n int) []string {
	cl := inproc.New(s.H, owner, inproc.WithModels(s.O.Models, s.O.DefaultModel))
	th, err := cl.GetThread(ctx, threadID)
	if err != nil {
		return nil
	}
	var out []string
	for _, m := range th.Messages {
		if m.Role == store.RoleReasoning {
			continue
		}
		line := m.Role
		if a := m.Author; a != nil && a.Login != "" {
			line = a.Login
		}
		text := m.Content
		for _, tc := range m.ToolCalls {
			text += " [" + tc.Function.Name + "]"
		}
		if m.Error != "" {
			text += " (error: " + m.Error + ")"
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		out = append(out, line+": "+oneLine(text, 300))
	}
	if len(out) > n {
		out = out[len(out)-n:]
	}
	return out
}

// ---- actions ----

// possible lists the actions an entry's state allows, before roles and channels.
func (w *workService) possible(e *workEntry) []work.ActionKind {
	var out []work.ActionKind
	need := e.item.Need
	if need != nil {
		switch need.Kind {
		case work.NeedApproval:
			out = append(out, work.ActApprove, work.ActDeny)
		case work.NeedAnswer:
			out = append(out, work.ActAnswer)
		case work.NeedGate:
			out = append(out, work.ActGateApprove, work.ActGateReject)
		case work.NeedMerge:
			if w.s.forge() != nil {
				out = append(out, work.ActMerge)
			}
			out = append(out, work.ActRetry)
		case work.NeedBudget:
			out = append(out, work.ActRaiseBudget, work.ActRetry)
		case work.NeedRepeatedFailure, work.NeedBlocked:
			if e.task != nil || e.run != nil {
				out = append(out, work.ActRetry)
			}
		}
	}
	switch {
	case e.thread != nil:
		if need == nil || need.Kind == work.NeedBlocked {
			out = append(out, work.ActSteer)
		}
		if e.thread.ActiveRun != nil {
			out = append(out, work.ActCancel)
		}
	case e.task != nil:
		if e.task.State == factory.StateRunning && need == nil {
			out = append(out, work.ActSteer)
		}
		if !e.task.State.Terminal() {
			out = append(out, work.ActCancel)
		}
	case e.req != nil:
		if !e.req.Status.Closed() {
			out = append(out, work.ActCancel)
		}
	case e.run != nil:
		if e.run.State == workflows.RunFailed {
			out = append(out, work.ActRetry)
		}
		if !e.run.State.Terminal() {
			out = append(out, work.ActCancel)
		}
	}
	var uniq []work.ActionKind
	for _, a := range out {
		if !slices.Contains(uniq, a) {
			uniq = append(uniq, a)
		}
	}
	return uniq
}

// actions are the actions the actor may take now on e from where they are.
func (w *workService) actions(ctx context.Context, actor work.Actor, e *workEntry, d work.Detail) []work.ActionKind {
	out := []work.ActionKind{}
	if !canChange(e) {
		return out
	}
	for _, a := range w.possible(e) {
		if err := w.mayAct(ctx, actor, e, a); err != nil {
			continue
		}
		if actor.Channel.Remote() && w.allowRemote(ctx, actor, d, work.Action{Kind: a}) != nil {
			continue
		}
		out = append(out, a)
	}
	return out
}

// mayAct applies the per-action rules of the web handlers (who may change a budget, decide a gate).
func (w *workService) mayAct(_ context.Context, actor work.Actor, e *workEntry, a work.ActionKind) error {
	switch a {
	case work.ActRaiseBudget:
		if e.task == nil || e.task.Owner != actor.Login && !store.RoleAtLeast(e.role, store.RoleOwner) {
			return fmt.Errorf("%w: only the task's creator or a project owner can change its budget", work.ErrForbidden)
		}
	case work.ActGateApprove, work.ActGateReject:
		if e.run == nil {
			return work.ErrInvalid
		}
		n, _, ok := waitingGate(*e.run)
		if !ok {
			return fmt.Errorf("%w: no gate is waiting", work.ErrInvalid)
		}
		if !mayDecide(n, actor.Login, e.role) {
			return fmt.Errorf("%w: you are not an approver of this gate", work.ErrForbidden)
		}
	}
	return nil
}

// remoteRestricted are the actions a nil Gatekeeper refuses from a chat.
var remoteRestricted = []work.ActionKind{work.ActApprove, work.ActDeny, work.ActGateApprove, work.ActGateReject, work.ActMerge, work.ActRaiseBudget}

// allowRemote asks the Gatekeeper whether a remote actor may take the action.
func (w *workService) allowRemote(ctx context.Context, actor work.Actor, d work.Detail, a work.Action) error {
	gk := w.s.opt.WorkGatekeeper
	if gk == nil {
		if slices.Contains(remoteRestricted, a.Kind) {
			return fmt.Errorf("%w: this server has no remote approvals; open %s", work.ErrWebOnly, d.URL)
		}
		return nil
	}
	return gk.AllowRemote(ctx, actor, d, a)
}

// needAction is the action that answers a need.
func needAction(n work.NeedKind) work.ActionKind {
	switch n {
	case work.NeedApproval:
		return work.ActApprove
	case work.NeedAnswer:
		return work.ActAnswer
	case work.NeedGate:
		return work.ActGateApprove
	case work.NeedMerge:
		return work.ActMerge
	case work.NeedBudget:
		return work.ActRaiseBudget
	}
	return work.ActRetry
}

// remoteNeed fills Need.Remote and RemoteWhy with a dry run of the Gatekeeper (as a chat would ask).
func (w *workService) remoteNeed(ctx context.Context, actor work.Actor, d work.Detail, n *work.Need) {
	if !actor.Channel.Remote() {
		actor.Channel = work.ChannelMCP
	}
	err := w.allowRemote(ctx, actor, d, work.Action{Kind: needAction(n.Kind)})
	n.Remote = err == nil
	if err != nil {
		n.RemoteWhy = err.Error()
	}
}

// fillRemote fills the remote verdict of the needs of listed items.
func (w *workService) fillRemote(ctx context.Context, actor work.Actor, items []work.Item) {
	for i := range items {
		if items[i].Need != nil {
			w.remoteNeed(ctx, actor, work.Detail{Item: items[i]}, items[i].Need)
		}
	}
}

// forge is the code host of the factory's pull request loop (nil without one).
func (s *server) forge() factory.Forge {
	if f := s.factory(); f != nil && f.Loop != nil {
		return f.Loop.Forge
	}
	return nil
}

// threadClient is a client on a thread stored under owner, writing as the actor (as the supervisor when the
// assistant acts for them).
func (s *server) threadClient(owner string, actor work.Actor) client.Client {
	author := harness.Author{Login: actor.Login, Kind: store.AuthorUser}
	if actor.Assistant {
		author = harness.Author{Kind: store.AuthorSupervisor, OnBehalfOf: actor.Login}
	}
	return inproc.New(s.H, owner, inproc.WithModels(s.O.Models, s.O.DefaultModel), inproc.WithAuthor(author))
}

// Act implements work.Service.
func (w *workService) Act(ctx context.Context, actor work.Actor, ref work.Ref, a work.Action) (work.Item, error) {
	e, err := w.load(ctx, actor, ref)
	if err != nil {
		return work.Item{}, err
	}
	if !canChange(e) {
		return work.Item{}, work.ErrForbidden
	}
	if !slices.Contains(w.possible(e), a.Kind) {
		return work.Item{}, fmt.Errorf("%w: %s is not possible on this %s now (it is %s)", work.ErrInvalid, a.Kind, e.item.Kind, e.item.State)
	}
	if err := w.mayAct(ctx, actor, e, a.Kind); err != nil {
		return work.Item{}, err
	}
	if actor.Channel.Remote() {
		if a.Always {
			return work.Item{}, fmt.Errorf("%w: an \"always\" approval is given in the web app (%s)", work.ErrWebOnly, e.item.URL)
		}
		if err := w.allowRemote(ctx, actor, w.detail(ctx, e), a); err != nil {
			return work.Item{}, err
		}
	}
	if err := w.act(ctx, actor, e, a); err != nil {
		return work.Item{}, err
	}
	if out, err := w.load(ctx, actor, ref); err == nil {
		w.fillRemote(ctx, actor, []work.Item{out.item})
		return out.item, nil
	}
	return e.item, nil
}

// caller is the Caller of the audit log and the feed for an action on e.
func (e *workEntry) caller(actor work.Actor) Caller {
	c := Caller{Login: actor.Login, Actor: actor.Login, ProjectID: e.item.ProjectID, Role: e.role}
	if e.thread != nil {
		c.Login = e.meta.Owner
	}
	return c
}

func (w *workService) act(ctx context.Context, actor work.Actor, e *workEntry, a work.Action) error {
	s := w.s
	c := e.caller(actor)
	detail := map[string]any{"kind": string(e.item.Kind), "id": e.item.ID, "via": string(actor.Channel)}
	if actor.Assistant {
		detail["assistant"] = true
	}
	audit := func(action string) {
		s.note(c, threadOf(e), "work."+action, detail, FeedEvent{Type: feedTypeOf(e), Title: e.item.Title})
	}
	text := strings.TrimSpace(a.Text)
	switch a.Kind {
	case work.ActApprove, work.ActDeny, work.ActAnswer:
		th := e.thread
		owner := e.meta.Owner
		if e.task != nil {
			th, owner = w.taskThread(ctx, e.task)
		}
		if th == nil {
			return fmt.Errorf("%w: nothing is waiting", work.ErrInvalid)
		}
		cl := s.threadClient(owner, actor)
		req := client.ResumeRequest{Interactive: true}
		if a.Kind == work.ActAnswer {
			if th.PendingQuestion == nil {
				return fmt.Errorf("%w: the agent asked nothing", work.ErrInvalid)
			}
			if text == "" {
				return fmt.Errorf("%w: an answer needs text", work.ErrInvalid)
			}
			req.InterruptID, req.Reason, req.Text = th.PendingQuestion.InterruptID, "ask_user", text
		} else {
			if th.PendingApproval == nil {
				return fmt.Errorf("%w: no tool call is waiting", work.ErrInvalid)
			}
			req.InterruptID, req.Reason, req.Decision, req.Always = th.PendingApproval.ID, client.ReasonToolApproval, client.DecisionApprove, a.Always
			if a.Kind == work.ActDeny {
				req.Decision, req.Always = client.DecisionDeny, false
			}
			detail["tool"], detail["decision"], detail["always"] = th.PendingApproval.ToolName, req.Decision, req.Always
		}
		run, err := cl.Resume(ctx, th.ID, req)
		if err != nil {
			return threadErr(err)
		}
		tc := Caller{Login: owner, Actor: actor.Login, ProjectID: e.item.ProjectID}
		s.AfterRun(tc, run, "work."+string(a.Kind), detail)
		return nil
	case work.ActSteer:
		if text == "" {
			return fmt.Errorf("%w: a message needs text", work.ErrInvalid)
		}
		th, owner := e.thread, e.meta.Owner
		if e.task != nil {
			th, owner = w.taskThread(ctx, e.task)
		}
		if th == nil {
			return fmt.Errorf("%w: the task has no running agent", work.ErrInvalid)
		}
		cl := s.threadClient(owner, actor)
		if th.ActiveRun != nil {
			if err := cl.Steer(ctx, th.ActiveRun.ID, text); err != nil {
				return threadErr(err)
			}
			audit("steer")
			return nil
		}
		if e.task != nil {
			return fmt.Errorf("%w: the task's agent is not running", work.ErrInvalid)
		}
		if th.PendingApproval != nil || th.PendingQuestion != nil {
			return fmt.Errorf("%w: the session waits for an approval or an answer", work.ErrInvalid)
		}
		run, err := cl.Send(ctx, th.ID, text, client.SendOptions{})
		if err != nil {
			return threadErr(err)
		}
		s.AfterRun(Caller{Login: owner, Actor: actor.Login, ProjectID: e.item.ProjectID}, run, "work.steer", detail)
		return nil
	case work.ActRetry:
		switch {
		case e.task != nil:
			f := s.factory()
			if err := f.Tasks.Resume(ctx, e.task.ID, humanFeedback(text)); err != nil {
				return taskErr(err)
			}
			f.Tasks.Kick()
			audit("retry")
			return nil
		case e.run != nil:
			eng := s.opt.WorkflowEngine
			if eng == nil {
				return fmt.Errorf("%w: workflow runs need the agent factory", work.ErrInvalid)
			}
			var err error
			if e.run.State == workflows.RunPaused {
				_, err = eng.Resume(ctx, e.run.ID, actor.Login)
			} else {
				node := ""
				for _, st := range e.run.Steps {
					if st.State == workflows.NodeFailed || st.State == workflows.NodeCancelled {
						node = st.NodeID
						break
					}
				}
				if node == "" {
					return fmt.Errorf("%w: no step failed", work.ErrInvalid)
				}
				_, err = eng.Retry(ctx, e.run.ID, node, actor.Login)
			}
			if err != nil {
				return workflowErr(err)
			}
			audit("retry")
			return nil
		}
	case work.ActRaiseBudget:
		if a.Budget == nil {
			return fmt.Errorf("%w: give the new budget", work.ErrInvalid)
		}
		if err := s.applyBudget(ctx, actor.Login, e.role, e.task, factory.Budget{MaxUSD: a.Budget.MaxUSD, MaxTokens: a.Budget.MaxTokens}); err != nil {
			return dispatchErr(err)
		}
		f := s.factory()
		if err := f.Tasks.Resume(ctx, e.task.ID, humanFeedback(text)); err != nil {
			return taskErr(err)
		}
		f.Tasks.Kick()
		audit("raise_budget")
		return nil
	case work.ActGateApprove, work.ActGateReject:
		eng := s.opt.WorkflowEngine
		if eng == nil {
			return fmt.Errorf("%w: workflow runs need the agent factory", work.ErrInvalid)
		}
		n, _, _ := waitingGate(*e.run)
		var err error
		if a.Kind == work.ActGateApprove {
			_, err = eng.Approve(ctx, e.run.ID, n.ID, actor.Login, text)
		} else {
			if text == "" {
				return fmt.Errorf("%w: say what must change", work.ErrInvalid)
			}
			_, err = eng.SendBack(ctx, e.run.ID, n.ID, actor.Login, text)
		}
		if err != nil {
			return workflowErr(err)
		}
		detail["node"] = n.ID
		audit(string(a.Kind))
		return nil
	case work.ActMerge:
		return w.merge(ctx, actor, e, audit)
	case work.ActCancel:
		switch {
		case e.thread != nil:
			if e.thread.ActiveRun == nil {
				return fmt.Errorf("%w: nothing is running", work.ErrInvalid)
			}
			if err := s.threadClient(e.meta.Owner, actor).Cancel(ctx, e.thread.ActiveRun.ID); err != nil {
				return threadErr(err)
			}
		case e.task != nil:
			if err := s.factory().Tasks.Cancel(ctx, e.task.ID); err != nil {
				return taskErr(err)
			}
		case e.req != nil:
			st := requirements.StatusRejected
			if _, err := s.opt.Requirements.Update(ctx, e.req.ID, requirements.Patch{Status: &st}); err != nil {
				return err
			}
		case e.run != nil:
			eng := s.opt.WorkflowEngine
			if eng == nil {
				return fmt.Errorf("%w: workflow runs need the agent factory", work.ErrInvalid)
			}
			if _, err := eng.Cancel(ctx, e.run.ID, actor.Login); err != nil {
				return workflowErr(err)
			}
		}
		audit("cancel")
		return nil
	}
	return fmt.Errorf("%w: unknown action %q", work.ErrInvalid, a.Kind)
}

// merge merges the reviewed pull request of a task that waits for a human, then completes the task.
func (w *workService) merge(ctx context.Context, actor work.Actor, e *workEntry, audit func(string)) error {
	s := w.s
	f := s.factory()
	t := e.task
	fg := s.forge()
	if fg == nil || f.Loop == nil {
		return fmt.Errorf("%w: this server has no code host to merge with", work.ErrInvalid)
	}
	if t.BlockedReason != readyToMerge || t.PR.Number == 0 || t.Repo == "" {
		return fmt.Errorf("%w: the pull request is not ready to merge", work.ErrInvalid)
	}
	method := f.Loop.MergeMethod
	if method == "" {
		method = factory.MergeSquash
	}
	if err := fg.Merge(ctx, t.Repo, t.PR.Number, t.PR.HeadSHA, method); err != nil {
		return fmt.Errorf("%w: the code host refused the merge: %s", work.ErrInvalid, harness.RedactSecrets(err.Error()))
	}
	if err := f.Tasks.Complete(ctx, t.ID, fmt.Sprintf("Pull request #%d merged by %s: %s", t.PR.Number, actor.Login, t.PR.URL)); err != nil {
		return taskErr(err)
	}
	audit("merge")
	return nil
}

// taskThread is the thread of a task's current attempt and its owner (nil when it has none).
func (w *workService) taskThread(ctx context.Context, t *factory.Task) (*store.Thread, string) {
	if t.ThreadID == "" {
		return nil, ""
	}
	meta, err := w.s.team.GetThreadMeta(ctx, t.ThreadID)
	if err != nil {
		return nil, ""
	}
	th, err := w.s.H.Store.GetThread(ctx, meta.Owner, t.ThreadID)
	if err != nil {
		return nil, ""
	}
	return th, meta.Owner
}

func threadOf(e *workEntry) string {
	switch {
	case e.thread != nil:
		return e.thread.ID
	case e.task != nil:
		return e.task.ThreadID
	}
	return ""
}

func feedTypeOf(e *workEntry) string {
	switch {
	case e.task != nil:
		return "task.updated"
	case e.req != nil:
		return "requirement.changed"
	case e.run != nil:
		return "workflow.run"
	}
	return "message.sent"
}

func humanFeedback(text string) string {
	if text == "" {
		return "A human unblocked this task. Continue."
	}
	return "A human says: " + text
}

// threadErr maps what the session client answers onto the work errors: a decision, a steer or a cancel that lost the
// race against another one (a conflict, a run that already ended) is a refusal the caller can read, not an internal error.
func threadErr(err error) error {
	var ce *client.Error
	if !errors.As(err, &ce) {
		return err
	}
	switch ce.Status {
	case http.StatusConflict:
		return fmt.Errorf("%w: the session moved on meanwhile (someone else already acted on it)", work.ErrInvalid)
	case http.StatusNotFound:
		return work.ErrNotFound
	case http.StatusBadRequest, http.StatusPaymentRequired, http.StatusTooManyRequests:
		return fmt.Errorf("%w: %s", work.ErrInvalid, ce.Message)
	}
	return err
}

func taskErr(err error) error {
	switch {
	case errors.Is(err, factory.ErrConflict):
		return fmt.Errorf("%w: the task moved on meanwhile", work.ErrInvalid)
	case errors.Is(err, factory.ErrNotFound):
		return work.ErrNotFound
	case errors.Is(err, factory.ErrInvalid):
		return fmt.Errorf("%w: %s", work.ErrInvalid, err.Error())
	}
	return err
}

func workflowErr(err error) error {
	switch {
	case errors.Is(err, workflows.ErrNotFound):
		return work.ErrNotFound
	case errors.Is(err, workflows.ErrForbidden):
		return work.ErrForbidden
	case errors.Is(err, workflows.ErrState), errors.Is(err, workflows.ErrInvalid), errors.Is(err, workflows.ErrStale):
		return fmt.Errorf("%w: %s", work.ErrInvalid, err.Error())
	}
	return err
}

// dispatchErr maps the refusals of the shared handlers (dispatchError) onto the work errors.
func dispatchErr(err error) error {
	var de *dispatchError
	if !errors.As(err, &de) {
		return err
	}
	switch de.status {
	case 403:
		return fmt.Errorf("%w: %s", work.ErrForbidden, de.msg)
	case 404:
		return work.ErrNotFound
	}
	return fmt.Errorf("%w: %s", work.ErrInvalid, de.msg)
}
