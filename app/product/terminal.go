package product

import (
	"context"
	"net/http"

	"github.com/7ar-chat/harness/core/sandbox"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/workflows"
	"github.com/7ar-chat/harness/hosts/client"
)

// Taking over a workflow step by hand: a terminal in the step's workspace.
//
//	GET /api/workflow-runs/{id}/nodes/{nid}/terminal?cwd=&cols=&rows=   (Upgrade: websocket; project member or owner)
//
// The workspace is that of the step's factory task (its conversation's sandbox) when the step has one, else the run's
// own sandbox, the one its command steps share (the repository checked out on the run's branch). The protocol is
// httpapi's terminal (hosts/httpapi/terminal.go). A viewer is refused (403), someone outside the project gets 404.

func (s *server) routeWorkflowTerminal() {
	s.Route("GET /workflow-runs/{id}/nodes/{nid}/terminal", s.workflowTerminal)
}

func (s *server) workflowTerminal(w http.ResponseWriter, r *http.Request, c Caller) {
	run, _, ok := s.runOf(w, r, c, store.RoleMember)
	if !ok {
		return
	}
	node, found := run.Node(r.PathValue("nid"))
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "No such step.")
		return
	}
	if !s.H.SandboxEnabled() {
		fail(w, client.ErrNoSandbox)
		return
	}
	threadID, owner := s.stepThread(r.Context(), *run, node.ID)
	// Opening a shell in a project's workspace is recorded in its audit trail (not in the live feed: nothing changed yet).
	if err := s.team.Audit(r.Context(), store.AuditEntry{ProjectID: run.ProjectID, ThreadID: threadID, Actor: c.Actor, Action: "workflow.terminal",
		Detail: map[string]any{"run": run.ID, "node": node.ID}}); err != nil {
		fail(w, err)
		return
	}
	s.ServeTerminal(w, r, func(ctx context.Context) (sandbox.Sandbox, error) {
		if threadID != "" {
			return s.H.Sandboxes.Acquire(ctx, threadID, owner)
		}
		repo := workflows.RepoOf(*run, node)
		base := ""
		if repo == run.Repo {
			base = run.BaseBranch
		}
		return s.H.WorkflowSandbox(ctx, run.Owner, run.ID, repo, base, workflows.BranchFor(*run, repo))
	})
}

// stepThread is the conversation of the step's factory task, "" when the step has none (yet).
func (s *server) stepThread(ctx context.Context, run workflows.Run, nodeID string) (threadID, owner string) {
	st := run.Step(nodeID)
	f := s.factory()
	if st == nil || st.TaskID == "" || f == nil {
		return "", ""
	}
	t, err := f.Tasks.Get(ctx, st.TaskID)
	if err != nil || t == nil || t.ThreadID == "" || t.ProjectID != run.ProjectID {
		return "", ""
	}
	return t.ThreadID, t.Owner
}
