package permissions

import (
	"context"
	"log/slog"
	"slices"

	"github.com/7ar-chat/harness/ai"
	"github.com/7ar-chat/harness/config"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/engine/approvals"
	"github.com/7ar-chat/harness/engine/tools"
)

// Hook is the agent's BeforeToolHook for the local/coding profile. Calls the
// policy allows run at once; calls it asks about pause the run with a normal
// approval interrupt (resumed by the approval decision); calls it denies are
// refused with a clear tool error (it implements agent.ToolDenier). Tools the
// policy has no opinion on go to Inner, the interactive-mode approval gate.
type Hook struct {
	Policy *Policy
	Inner  *approvals.Gate
	// GateInteractive keeps the gate's approvals in interactive runs for the calls the policy would let run: the
	// user asked to approve risky calls, which a remote sandbox's default mode (yolo) must not override.
	GateInteractive bool
}

// gates reports whether an allowed call still goes to the interactive gate.
func (h *Hook) gates(ctx context.Context, run *store.Run, d Decision) bool {
	return h.GateInteractive && h.Inner != nil && d.Action == Allow && h.Inner.Interactive(ctx, run)
}

// NeedsApproval implements agent.BeforeToolHook.
func (h *Hook) NeedsApproval(ctx context.Context, run *store.Run, toolName, arguments string) bool {
	if approvals.IsTrustMCPTool(toolName) { // no rule or mode approves running a program for the user
		return h.Inner != nil && h.Inner.NeedsApproval(ctx, run, toolName, arguments)
	}
	d, judged := h.Policy.Decide(toolName, arguments)
	if !judged {
		return h.Inner != nil && h.Inner.NeedsApproval(ctx, run, toolName, arguments)
	}
	if h.gates(ctx, run, d) {
		return h.Inner.NeedsApproval(ctx, run, toolName, arguments)
	}
	if d.Action != Ask {
		return false
	}
	// "Approve for the run" covers file edits (their path was shown), never commands.
	if ToolClass(toolName) == classEdit && slices.Contains(run.ApprovedTools, approvals.Kind(toolName)) {
		return false
	}
	if d.Once && slices.Contains(run.ApprovedTools, approvals.Kind(toolName)) {
		return false
	}
	slog.Info("permissions: asking", "tool", toolName, "reason", d.Reason, "run_id", run.ID)
	return true
}

// Risky implements agent.RiskJudge: whether the call would be asked, whatever
// the run's mode, so calls behind a pending approval keep waiting.
func (h *Hook) Risky(ctx context.Context, run *store.Run, toolName, arguments string) bool {
	if approvals.IsTrustMCPTool(toolName) {
		return h.Inner != nil && h.Inner.Risky(ctx, run, toolName, arguments)
	}
	d, judged := h.Policy.Decide(toolName, arguments)
	if !judged {
		return h.Inner != nil && h.Inner.Risky(ctx, run, toolName, arguments)
	}
	if h.gates(ctx, run, d) {
		return h.Inner.Risky(ctx, run, toolName, arguments)
	}
	return d.Action == Ask
}

// Pause implements agent.BeforeToolHook: it records the approval like the
// interactive gate does.
func (h *Hook) Pause(ctx context.Context, run *store.Run, tc ai.ToolCall) (*tools.Interrupt, error) {
	return h.Inner.Pause(ctx, run, tc)
}

// Denial implements agent.ToolDenier: a non-empty text refuses the call.
func (h *Hook) Denial(ctx context.Context, run *store.Run, toolName, arguments string) string {
	if approvals.IsTrustMCPTool(toolName) { // the gate refuses it where nobody can answer
		if h.Inner == nil {
			return approvals.TrustMCPDeniedResult
		}
		return h.Inner.Denial(ctx, run, toolName, arguments)
	}
	d, judged := h.Policy.Decide(toolName, arguments)
	if !judged || d.Action != Deny {
		return ""
	}
	slog.Info("permissions: denied", "tool", toolName, "reason", d.Reason, "run_id", run.ID)
	return DeniedMessage(d)
}

// DeniedMessage is the tool result of a refused call.
func DeniedMessage(d Decision) string {
	return "Error: permission denied: " + d.Reason + ". The action was not run and the permission policy does not let it run; " +
		"do not retry it. Choose another approach, or tell the user what you wanted to do so they can change " + config.DirName + "/permissions.yml."
}
