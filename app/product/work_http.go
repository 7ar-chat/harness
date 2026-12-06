package product

import (
	"context"
	"crypto/hmac"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/7ar-chat/harness/core/factory"
	"github.com/7ar-chat/harness/core/requirements"
	"github.com/7ar-chat/harness/core/work"
)

// The work layer over HTTP, for the web (Channel web). It mirrors work.Service:
//
//	GET  /api/work?project=&kind=&state=&owner=&q=&closed=1&limit=  → WorkList {items: [WorkItem]}
//	GET  /api/work/{kind}/{id}                                       → WorkDetail
//	POST /api/work/check  WorkDraft                                  → WorkCheckResult
//	POST /api/work        WorkDraft                                  → 201 WorkItem, or 409 WorkConflict when the check blocks
//	POST /api/work/{kind}/{id}/act  WorkAction                       → WorkItem
//
// kind and state take comma-separated values. Every creation route of the web (a new task, a session started with a
// title, a requirement, a requirement's dispatch, Intake's Investigate) answers the same 409 WorkConflict
// {error, related} when related work blocks it and the body's "acknowledged" is not the result's token.

// workList is the answer of GET /api/work.
type workList struct {
	Items []work.Item `json:"items"`
}

// workConflict is the body of a 409: the usual error plus what the check found.
type workConflict struct {
	Error   workConflictError `json:"error"`
	Related work.CheckResult  `json:"related"`
}

type workConflictError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (s *server) routeWork() {
	s.Route("GET /work", s.listWork)
	s.Route("POST /work/check", s.checkWork)
	s.Route("POST /work", s.createWork)
	s.Route("GET /work/{kind}/{id}", s.getWork)
	s.Route("POST /work/{kind}/{id}/act", s.actWork)
}

func webActor(c Caller) work.Actor { return work.Actor{Login: c.Actor, Channel: work.ChannelWeb} }

// splitParam reads a comma-separated query parameter.
func splitParam(v string) []string {
	var out []string
	for _, x := range strings.Split(v, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

func (s *server) listWork(w http.ResponseWriter, r *http.Request, c Caller) {
	q := r.URL.Query()
	f := work.Filter{ProjectID: q.Get("project"), Owner: q.Get("owner"), Query: q.Get("q")}
	f.IncludeClosed, _ = strconv.ParseBool(q.Get("closed"))
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	for _, k := range splitParam(q.Get("kind")) {
		f.Kinds = append(f.Kinds, work.Kind(k))
	}
	for _, st := range splitParam(q.Get("state")) {
		f.States = append(f.States, work.State(st))
	}
	items, err := s.work.List(r.Context(), webActor(c), f)
	if err != nil {
		s.workFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, workList{Items: nonNil(items)})
}

func (s *server) getWork(w http.ResponseWriter, r *http.Request, c Caller) {
	d, err := s.work.Get(r.Context(), webActor(c), work.Ref{Kind: work.Kind(r.PathValue("kind")), ID: r.PathValue("id")})
	if err != nil {
		s.workFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *server) checkWork(w http.ResponseWriter, r *http.Request, c Caller) {
	var d work.Draft
	if !decode(w, r, &d) {
		return
	}
	res, err := s.work.Check(r.Context(), webActor(c), d)
	if err != nil {
		s.workFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *server) createWork(w http.ResponseWriter, r *http.Request, c Caller) {
	var d work.Draft
	if !decode(w, r, &d) {
		return
	}
	it, err := s.work.Create(r.Context(), webActor(c), d)
	if err != nil {
		s.workFail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, it)
}

func (s *server) actWork(w http.ResponseWriter, r *http.Request, c Caller) {
	var a work.Action
	if !decode(w, r, &a) {
		return
	}
	it, err := s.work.Act(r.Context(), webActor(c), work.Ref{Kind: work.Kind(r.PathValue("kind")), ID: r.PathValue("id")}, a)
	if err != nil {
		s.workFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, it)
}

// writeRelated answers 409 with what the check found.
func writeRelated(w http.ResponseWriter, res work.CheckResult) {
	msg := "Related work found: open it, add to it, or create anyway."
	switch res.Verdict {
	case work.VerdictDuplicate:
		msg = "Someone is already on this: open it, add to it, or create anyway."
	case work.VerdictAlreadyDone:
		msg = "This was already done: open it, or create anyway."
	case work.VerdictDecidedAgainst:
		msg = "The team decided against this: read the decision, or create anyway."
	}
	writeJSON(w, http.StatusConflict, workConflict{Error: workConflictError{Code: "related_work", Message: msg}, Related: res})
}

// workFail answers an error of the work layer.
func (s *server) workFail(w http.ResponseWriter, err error) {
	var re *work.RelatedError
	msg := func(base error) string {
		m := strings.TrimPrefix(err.Error(), base.Error())
		m = strings.TrimSpace(strings.TrimPrefix(m, ":"))
		if m == "" {
			return base.Error()
		}
		return m
	}
	switch {
	case errors.As(err, &re):
		writeRelated(w, re.Result)
	case errors.Is(err, work.ErrWebOnly):
		writeError(w, http.StatusForbidden, "web_only", err.Error())
	case errors.Is(err, work.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "Not found.")
	case errors.Is(err, work.ErrForbidden):
		writeError(w, http.StatusForbidden, "forbidden", msg(work.ErrForbidden))
	case errors.Is(err, work.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid_request", msg(work.ErrInvalid))
	default:
		fail(w, err)
	}
}

// guardCreate runs the check before one of the web's own creation routes: it answers 409 and returns false when the
// check blocks and ack is not its token. A check that fails for another reason does not stop the creation (it is
// logged): the route has already checked the caller's access.
//
// When it returns true the caller creates the work and then calls release: until then the project's creations are
// serialized, so two people creating the same work at once do not both pass the check.
func (s *server) guardCreate(ctx context.Context, w http.ResponseWriter, actor string, d work.Draft, ack string, o checkOpts) (release func(), ok bool) {
	ws, isWork := s.work.(*workService)
	if !isWork || s.team == nil {
		return func() {}, true
	}
	unlock, err := s.lockCreations(ctx, d.ProjectID)
	if err != nil {
		http.Error(w, "the request was cancelled", http.StatusServiceUnavailable)
		return func() {}, false
	}
	res, err := ws.check(ctx, work.Actor{Login: actor, Channel: work.ChannelWeb}, d, o)
	if err != nil {
		slog.Warn("work: the check before creating failed; creating anyway", "project", d.ProjectID, "error", err)
		return unlock, true
	}
	if res.Blocking() && !hmac.Equal([]byte(ack), []byte(res.Token)) {
		unlock()
		writeRelated(w, res)
		return func() {}, false
	}
	return unlock, true
}

// CreationLocker is a lock shared by the replicas of the server (see adapters/store/worklock).
type CreationLocker interface {
	// Lock waits for the lock of key and returns the function that releases it; a cancelled ctx stops the wait.
	Lock(ctx context.Context, key string) (unlock func(), err error)
}

// creationLocks serializes the check-then-create of each project in this process (one slot per project, so a waiter
// honours its context); Options.CreationLocker extends it to the other replicas.
var creationLocks sync.Map // project id → chan struct{}

func (s *server) lockCreations(ctx context.Context, projectID string) (func(), error) {
	v, _ := creationLocks.LoadOrStore(projectID, make(chan struct{}, 1))
	ch := v.(chan struct{})
	select {
	case ch <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if s.opt.CreationLocker == nil {
		return func() { <-ch }, nil
	}
	remote, err := s.opt.CreationLocker.Lock(ctx, "work-create:"+projectID)
	if err != nil {
		<-ch
		return nil, err
	}
	return func() { remote(); <-ch }, nil
}

// excludeRequirement leaves a requirement and the work linked to it out of a check (its own dispatch).
func excludeRequirement(r *requirements.Requirement) func(e *workEntry) bool {
	return func(e *workEntry) bool {
		switch e.item.Kind {
		case work.KindRequirement:
			return e.item.ID == r.ID
		case work.KindTask:
			return slices.Contains(r.TaskIDs, e.item.ID)
		case work.KindSession:
			return slices.Contains(r.ThreadIDs, e.item.ID)
		}
		return false
	}
}

// cronTick matches the source key of a cron trigger's tick, "cron:<trigger name>:<RFC 3339 time>".
var cronTick = regexp.MustCompile(`^(cron:.*):\d{4}-\d{2}-\d{2}T[^:]*:\d{2}`)

// LockCreations is harness.FactoryOptions.LockTriggerTask: a trigger's check and creation take the project's creation
// lock, the one the web, MCP and the assistant take (nil before the server is bound: nothing to serialize against).
func (h *FactoryHooks) LockCreations(ctx context.Context, projectID string) (func(), error) {
	h.mu.Lock()
	s := h.s
	h.mu.Unlock()
	if s == nil || s.team == nil || projectID == "" {
		return func() {}, nil
	}
	return s.lockCreations(ctx, projectID)
}

// BeforeTriggerTask is harness.FactoryOptions.BeforeTriggerTask: a trigger's task goes through the same check as any
// new work, as the trigger's owner. When the check blocks (the work is in progress, was done, or the team decided
// against it), nothing is created: the skip is logged and recorded once, as a note on the related task (or in the
// project's audit log when the related work is not a task). A cron trigger's own earlier ticks do not count: running
// again is what it is for. Before the server is bound, and when the check fails, the task is created.
func (h *FactoryHooks) BeforeTriggerTask(ctx context.Context, t factory.Task) bool {
	h.mu.Lock()
	s := h.s
	h.mu.Unlock()
	if s == nil || s.team == nil || t.ProjectID == "" {
		return true
	}
	ws, ok := s.work.(*workService)
	if !ok {
		return true
	}
	o := checkOpts{}
	if m := cronTick.FindStringSubmatch(t.Source.Key); m != nil {
		prefix := m[1] + ":"
		o.exclude = func(e *workEntry) bool { return e.task != nil && strings.HasPrefix(e.task.Source.Key, prefix) }
	}
	actor := work.Actor{Login: t.Owner, Channel: work.ChannelTrigger}
	res, err := ws.check(ctx, actor, work.Draft{ProjectID: t.ProjectID, Kind: work.KindTask, Title: t.Title, Body: t.Spec}, o)
	if err != nil {
		slog.Warn("work: the check of a trigger's task failed; creating it", "project", t.ProjectID, "title", t.Title, "error", err)
		return true
	}
	if !res.Blocking() {
		return true
	}
	top := res.Related[0]
	slog.Info("work: a trigger's task was not created: related work", "project", t.ProjectID, "title", t.Title, "verdict", res.Verdict, "why", top.Why, "source", t.Source.Key)
	s.recordTriggerSkip(ctx, t, res)
	return false
}

// recordTriggerSkip notes, once per trigger delivery (its source key), why a trigger's task was not created.
func (s *server) recordTriggerSkip(ctx context.Context, t factory.Task, res work.CheckResult) {
	top := res.Related[0]
	text := fmt.Sprintf("A trigger wanted to start %q (%s): not created, %s: %s", t.Title, firstNonEmpty(t.Source.URL, t.Source.Key), res.Verdict, top.Why)
	data := map[string]any{"skipped": true, "sourceKey": t.Source.Key, "verdict": string(res.Verdict), "title": t.Title}
	if f := s.factory(); f != nil && top.Item != nil && top.Item.Kind == work.KindTask {
		if t.Source.Key != "" {
			if evs, err := f.Store.ListEvents(ctx, top.Item.ID, 200); err == nil {
				for _, e := range evs {
					if e.Kind == factory.EventNote && e.Data["sourceKey"] == t.Source.Key {
						return // this delivery was already recorded
					}
				}
			}
		}
		if err := f.Store.AppendEvent(ctx, factory.TaskEvent{TaskID: top.Item.ID, Kind: factory.EventNote, Text: text, Data: data, At: time.Now()}); err != nil {
			slog.Warn("work: recording a skipped trigger task failed", "task", top.Item.ID, "error", err)
		}
		s.hub.publish(FeedEvent{Type: "task.updated", ProjectID: t.ProjectID, ThreadID: top.Item.ID, Title: top.Item.Title, owner: t.Owner})
		return
	}
	data["text"] = text
	s.note(Caller{Login: t.Owner, Actor: "trigger", ProjectID: t.ProjectID}, "", "trigger.skipped", data, FeedEvent{Type: "project.changed"})
}
