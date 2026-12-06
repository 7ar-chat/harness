package product

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/7ar-chat/harness/core/roles"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/work"
	"github.com/7ar-chat/harness/hosts/client"
)

func (s *server) CreateThread(w http.ResponseWriter, r *http.Request, c Caller) bool {
	if s.team == nil {
		return false
	}
	s.createThreadTeam(w, r, c)
	return true
}

func (s *server) createThreadTeam(w http.ResponseWriter, r *http.Request, c Caller) {
	var body struct {
		Title     string `json:"title"`
		ProjectID string `json:"projectId"`
		// Acknowledged is the token of the check's answer the person saw (a 409 related_work): create anyway.
		Acknowledged string `json:"acknowledged"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.ProjectID != "" {
		if _, err := s.requireProject(r.Context(), body.ProjectID, c.Actor, store.RoleMember); err != nil {
			s.FailAccess(w, err)
			return
		}
		// A session started with a title is checked like any new work; the "+" starts an untitled one, which the web
		// checks with its first message (POST /api/work/check) before sending it.
		if strings.TrimSpace(body.Title) != "" {
			release, ok := s.guardCreate(r.Context(), w, c.Actor,
				work.Draft{ProjectID: body.ProjectID, Kind: work.KindSession, Title: body.Title}, body.Acknowledged, checkOpts{})
			if !ok {
				return
			}
			defer release()
		}
	}
	th, err := s.API(c).CreateThread(r.Context(), body.Title)
	if err != nil {
		fail(w, err)
		return
	}
	meta := store.ThreadMeta{ThreadID: th.ID, ProjectID: body.ProjectID, Owner: c.Actor, CreatedBy: c.Actor, Kind: store.ThreadChat}
	if err := s.team.SetThreadMeta(r.Context(), meta); err != nil {
		_, _ = s.H.DeleteThread(r.Context(), c.Actor, th.ID)
		fail(w, err)
		return
	}
	s.note(Caller{Login: c.Actor, Actor: c.Actor, ProjectID: body.ProjectID}, th.ID, "thread.create", nil, FeedEvent{Type: "thread.created", Title: th.Title})
	writeJSON(w, http.StatusCreated, threadView{Thread: *th, ProjectID: body.ProjectID, CreatedBy: c.Actor, Kind: meta.Kind, Status: "idle"})
}

func (s *server) ListThreads(w http.ResponseWriter, r *http.Request, c Caller) bool {
	if s.team == nil {
		return false
	}
	s.listThreadsTeam(w, r, c)
	return true
}

func (s *server) listThreadsTeam(w http.ResponseWriter, r *http.Request, c Caller) {
	if pid := r.URL.Query().Get("project"); pid != "" {
		if _, err := s.requireProject(r.Context(), pid, c.Actor, store.RoleViewer); err != nil {
			s.FailAccess(w, err)
			return
		}
		out, err := s.projectThreads(r.Context(), pid)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, nonNil(out))
		return
	}
	out, err := s.personalThreads(r.Context(), c.Actor, limitParam(r, 50))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, nonNil(out))
}

func (s *server) GetThread(w http.ResponseWriter, r *http.Request, c Caller) bool {
	if s.team == nil {
		return false
	}
	s.getThreadTeam(w, r, c)
	return true
}

func (s *server) getThreadTeam(w http.ResponseWriter, r *http.Request, c Caller) {
	th, err := s.API(c).GetThread(r.Context(), r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	s.withAuthors(r.Context(), th)
	v := threadView{Thread: *th, ProjectID: c.ProjectID, CreatedBy: c.CreatedBy, Role: c.Role, Kind: store.ThreadChat, AgentRole: s.lastRunRole(r.Context(), th)}
	if meta, err := s.team.GetThreadMeta(r.Context(), th.ID); err == nil {
		v.Kind = meta.Kind
	}
	switch {
	case th.PendingApproval != nil:
		v.Status = "waiting_approval"
	case th.PendingQuestion != nil:
		v.Status = "waiting_input"
	case th.ActiveRun != nil && !store.IsTerminal(th.ActiveRun.Status):
		v.Status = th.ActiveRun.Status // the same reading as statusOf: a run that already ended is not running
	default:
		v.Status = "idle"
	}
	writeJSON(w, http.StatusOK, v)
}

// lastRunRole is the name of the role the thread's newest run took on ("" when none did): the role it recorded among
// its requested skills.
func (s *server) lastRunRole(ctx context.Context, th *client.Thread) string {
	for i := len(th.Messages) - 1; i >= 0; i-- {
		id := th.Messages[i].RunID
		if id == "" {
			continue
		}
		names, err := s.H.Store.RunSkills(ctx, id)
		if err != nil {
			return ""
		}
		if ref, ok := roles.RefOfRun(names); ok {
			return ref.Name
		}
		return ""
	}
	return ""
}

// canDeleteThread: the thread's creator, or an owner of its project.
func canDeleteThread(c Caller) bool {
	return c.ProjectID == "" || c.CreatedBy == c.Actor || c.Role == store.RoleOwner
}

func (s *server) DeleteThread(w http.ResponseWriter, r *http.Request, c Caller) bool {
	if s.team == nil {
		return false
	}
	s.deleteThreadTeam(w, r, c)
	return true
}

func (s *server) deleteThreadTeam(w http.ResponseWriter, r *http.Request, c Caller) {
	if !canDeleteThread(c) {
		s.FailAccess(w, errForbidden)
		return
	}
	id := r.PathValue("id")
	if err := s.API(c).DeleteThread(r.Context(), id); err != nil {
		fail(w, err)
		return
	}
	_ = s.team.DeleteThreadMeta(r.Context(), id)
	s.note(c, id, "thread.delete", nil, FeedEvent{Type: "thread.deleted"})
	w.WriteHeader(http.StatusNoContent)
}

// afterRun records a run started by the actor and follows it.
func (s *server) AfterRun(c Caller, run *client.Run, action string, detail map[string]any) {
	if s.team == nil || run == nil {
		return
	}
	if action == "run.resume" {
		detail = s.withRequestTime(detail, run.ID)
	}
	s.note(c, run.ThreadID, action, detail, FeedEvent{Type: "run.started", RunID: run.ID})
	s.follow(c, run)
}

// withRequestTime adds when the approval that the resumed run decided was asked for (requestedAt), so insights can say
// how long the person took. A run that decided nothing leaves the detail as it is.
func (s *server) withRequestTime(detail map[string]any, runID string) map[string]any {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	a, err := s.H.Store.ResumedApproval(ctx, runID)
	if err != nil || a == nil || a.CreatedAt.IsZero() {
		return detail
	}
	out := make(map[string]any, len(detail)+2)
	for k, v := range detail {
		out[k] = v
	}
	out["requestedAt"] = a.CreatedAt.UTC().Format(time.RFC3339Nano)
	out["approval"] = a.ID
	return out
}

// pendingToolName is the tool the thread is waiting for a decision on ("" when none).
func (s *server) pendingToolName(r *http.Request, c Caller, threadID string) string {
	t, err := s.H.Store.GetThread(r.Context(), c.Login, threadID)
	if err != nil || t.PendingApproval == nil {
		return ""
	}
	return t.PendingApproval.ToolName
}

func trimTitle(s string) string { return strings.TrimSpace(s) }
