package product

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/7ar-chat/harness/ai"
	"github.com/7ar-chat/harness/app/product/mcpserver"
	"github.com/7ar-chat/harness/core/factory"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/work"
	"github.com/7ar-chat/harness/engine/agent"
	"github.com/7ar-chat/harness/engine/approvals"
	"github.com/7ar-chat/harness/engine/tools"
)

// The assistant's tools, the channel it acts from, and the confirmation of what it does.
//
// Tools: the assistant runs on the MCP server's tools (mcpserver.HarnessTools), one definition list for both, as the
// thread's owner. Their Actor carries the channel the run came from, so the project's remote-approval setting is
// applied as for any chat: a message the person sent from Telegram or Slack is recorded with its channel ("via" in
// the message metadata, set by the bridges' clients), and a run acts from the channel of the latest message the
// person wrote in the thread (ChannelTelegram, ChannelSlack); otherwise (the web page, a [watcher] batch) from
// ChannelAssistant. Every one of them is remote.
//
// Confirmation: what the server allows from a chat is the gatekeeper's call; on top of it, the assistant does not act
// on work without the person's yes. confirmHook pauses these act_on_work calls for an approval the person answers in
// the chat (with buttons in Telegram and Slack): approve, deny, retry, raise_budget, gate_approve, gate_reject, merge
// and cancel, and steer on someone else's work; also create_work that acknowledges related work. Reads, check_work,
// a create_work the check found clear, steering the person's own work and answer are not asked again. A call the
// server would refuse from this channel anyway is not asked: it fails with the web link. The confirmation is per
// call: an "always" decision (approve this tool for the run) is ignored for these tools and refused by BeforeResume,
// and the hook is asked whatever the run's interaction mode, so switching the run to automatic does not skip it.

// assistantTools offers the work tools on supervisor threads.
type assistantTools struct{ sv *Supervisor }

func (assistantTools) Name() string { return "assistant" }

func (p assistantTools) Tools(ctx context.Context, rc tools.RunContext) ([]ai.BaseTool, func(), error) {
	sv := p.sv
	if sv.s == nil || !sv.isSupervisorThread(ctx, rc.ThreadID) {
		return nil, func() {}, nil
	}
	return mcpserver.HarnessTools(sv.s.assistantDeps(), sv.assistantActor).Tools(ctx, rc)
}

// assistantDeps are what the assistant's tools run on: the same as the MCP server's.
func (s *server) assistantDeps() mcpserver.Deps {
	return mcpserver.Deps{Work: s.workService(), Projects: mcpserver.ProjectsFunc(s.mcpProjects)}
}

// assistantActor is who an assistant run acts as: the thread's owner, as the assistant, from the run's channel.
func (sv *Supervisor) assistantActor(ctx context.Context, rc tools.RunContext) (work.Actor, bool) {
	if rc.Login == "" || sv.s == nil || !sv.isSupervisorThread(ctx, rc.ThreadID) {
		return work.Actor{}, false
	}
	return work.Actor{Login: rc.Login, Channel: sv.s.assistantChannel(ctx, rc.ThreadID), Assistant: true}, true
}

// Channels the bridges record on the messages they send to the assistant (harness.Author.Via).
const (
	viaTelegram = "telegram"
	viaSlack    = "slack"
)

// assistantChannel is the channel an assistant thread's run acts from: the one of the latest message the person wrote
// (a [watcher] batch, written by the system, is ChannelAssistant; a failed read too).
func (s *server) assistantChannel(ctx context.Context, threadID string) work.Channel {
	msgs, err := s.H.Store.ListMessages(ctx, threadID)
	if err != nil {
		return work.ChannelAssistant
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Role != store.RoleUser {
			continue
		}
		if m.AuthorKind == store.AuthorSystem {
			return work.ChannelAssistant
		}
		switch via, _ := m.Metadata["via"].(string); via {
		case viaTelegram:
			return work.ChannelTelegram
		case viaSlack:
			return work.ChannelSlack
		}
		return work.ChannelAssistant
	}
	return work.ChannelAssistant
}

// confirmHook is the BeforeToolHook of the assistant's acting tools (see the top of this file).
type confirmHook struct{ sv *Supervisor }

var (
	_ agent.BeforeToolHook = confirmHook{}
	_ agent.RiskJudge      = confirmHook{}
)

// NeedsApproval implements agent.BeforeToolHook. It ignores the run's mode and its "approved for the run" tools.
func (h confirmHook) NeedsApproval(ctx context.Context, run *store.Run, toolName, arguments string) bool {
	return h.sv.needsConfirm(ctx, run, toolName, arguments)
}

// Risky implements agent.RiskJudge.
func (h confirmHook) Risky(ctx context.Context, run *store.Run, toolName, arguments string) bool {
	return h.sv.needsConfirm(ctx, run, toolName, arguments)
}

// Pause implements agent.BeforeToolHook: it records the pending approval as the interactive gate does (its preview is
// the call's exact arguments, which the decision is matched against).
func (h confirmHook) Pause(ctx context.Context, run *store.Run, tc ai.ToolCall) (*tools.Interrupt, error) {
	if h.sv.s == nil {
		return nil, fmt.Errorf("the assistant is not connected to a server")
	}
	g := approvals.Gate{Store: h.sv.s.H.Store}
	return g.Pause(ctx, run, tc)
}

// confirmedActions are the act_on_work actions the person confirms whoever's work it is.
var confirmedActions = []work.ActionKind{work.ActApprove, work.ActDeny, work.ActRetry, work.ActRaiseBudget, work.ActGateApprove,
	work.ActGateReject, work.ActMerge, work.ActCancel}

type confirmArgs struct {
	Kind         work.Kind       `json:"kind"`
	ID           string          `json:"id"`
	Action       work.ActionKind `json:"action"`
	Text         string          `json:"text"`
	BudgetUSD    float64         `json:"budget_usd"`
	BudgetTokens int64           `json:"budget_tokens"`
	// create_work
	ProjectID    string    `json:"project_id"`
	Title        string    `json:"title"`
	Body         string    `json:"body"`
	DraftKind    work.Kind `json:"-"`
	Role         string    `json:"role"`
	ParentID     string    `json:"parent_id"`
	Policy       string    `json:"policy"`
	Acknowledged string    `json:"acknowledged"`
}

// needsConfirm reports whether an assistant's call waits for the person's confirmation.
func (sv *Supervisor) needsConfirm(ctx context.Context, run *store.Run, toolName, arguments string) bool {
	if toolName != "act_on_work" && toolName != "create_work" {
		return false
	}
	if sv.s == nil || run == nil || !sv.isSupervisorThread(ctx, run.ThreadID) {
		return false
	}
	var in confirmArgs
	if err := json.Unmarshal([]byte(arguments), &in); err != nil {
		return false // invalid arguments: the tool refuses the call without doing anything
	}
	if toolName == "create_work" {
		if strings.TrimSpace(in.Acknowledged) != "" {
			return true
		}
		// Clear work is started on the person's button, like everything else the assistant does; work the check
		// blocks is not asked about: the tool answers NOT CREATED with the related work, which is what the person needs.
		svc := sv.s.workService()
		if svc == nil {
			return false
		}
		var raw struct {
			Kind work.Kind `json:"kind"`
		}
		_ = json.Unmarshal([]byte(arguments), &raw)
		actor := work.Actor{Login: run.UserLogin, Channel: sv.s.assistantChannel(ctx, run.ThreadID), Assistant: true}
		res, err := svc.Check(ctx, actor, work.Draft{ProjectID: in.ProjectID, Kind: raw.Kind, Title: in.Title, Body: in.Body,
			Role: in.Role, ParentID: in.ParentID})
		return err == nil && !res.Blocking()
	}
	confirmed := slices.Contains(confirmedActions, in.Action)
	if !confirmed && in.Action != work.ActSteer {
		return false // answer: the person's words, passed on
	}
	svc := sv.s.workService()
	if svc == nil {
		return confirmed
	}
	actor := work.Actor{Login: run.UserLogin, Channel: sv.s.assistantChannel(ctx, run.ThreadID), Assistant: true}
	d, err := svc.Get(ctx, actor, work.Ref{Kind: in.Kind, ID: in.ID})
	if err != nil {
		return false // the call fails the same way without doing anything
	}
	if !slices.Contains(d.Actions, in.Action) {
		return false // not possible from here (the gatekeeper, the role, the state): the call fails with the web link
	}
	if !confirmed { // steer
		return d.Owner != run.UserLogin
	}
	return true
}

// confirmText says in a few words what a pending assistant call will do, for the person who confirms it (Telegram,
// Slack): "Approve on Bob's task “Fix login” (api): it runs execute_command {…}". ok is false for another tool.
func (s *server) confirmText(ctx context.Context, login, toolName, preview string) (string, bool) {
	if toolName != "act_on_work" && toolName != "create_work" {
		return "", false
	}
	var in confirmArgs
	if json.Unmarshal([]byte(preview), &in) != nil {
		return "", false
	}
	if toolName == "create_work" {
		where := in.ProjectID
		if s.team != nil {
			if p, err := s.team.GetProject(ctx, in.ProjectID); err == nil {
				where = p.Name
			}
		}
		if strings.TrimSpace(in.Acknowledged) != "" {
			return fmt.Sprintf("Start “%s” in %s, despite the related work found?", oneLine(in.Title, 120), where), true
		}
		how := "It runs unattended in a sandbox and will not ask before each command."
		if in.Policy == factory.PolicySupervised {
			how = "Every command, file write and network call of the agent will wait for your approval."
		}
		return fmt.Sprintf("Start “%s” in %s? %s", oneLine(in.Title, 120), where, how), true
	}
	what := fmt.Sprintf("%s %s", in.Kind, in.ID)
	var d work.Detail
	if svc := s.workService(); svc != nil {
		if got, err := svc.Get(ctx, work.Actor{Login: login, Channel: work.ChannelAssistant, Assistant: true}, work.Ref{Kind: in.Kind, ID: in.ID}); err == nil {
			d = got
			owner := d.Owner
			if owner == login {
				owner = "your"
			} else if owner != "" {
				owner += "'s"
			}
			what = strings.TrimSpace(fmt.Sprintf("%s %s “%s”", owner, in.Kind, oneLine(d.Title, 120)))
			if d.ProjectName != "" {
				what += " (" + d.ProjectName + ")"
			}
		}
	}
	var b strings.Builder
	switch in.Action {
	case work.ActApprove, work.ActDeny:
		verb := "Approve"
		if in.Action == work.ActDeny {
			verb = "Deny"
		}
		fmt.Fprintf(&b, "%s the request of %s", verb, what)
		if n := d.Need; n != nil && n.Tool != "" {
			fmt.Fprintf(&b, ": it runs %s %s", n.Tool, oneLine(n.Input, 600))
		}
	case work.ActRetry:
		fmt.Fprintf(&b, "Retry %s", what)
	case work.ActRaiseBudget:
		var caps []string
		if in.BudgetUSD > 0 {
			caps = append(caps, fmt.Sprintf("$%.2f", in.BudgetUSD))
		}
		if in.BudgetTokens > 0 {
			caps = append(caps, fmt.Sprintf("%d tokens", in.BudgetTokens))
		}
		fmt.Fprintf(&b, "Raise the budget of %s to %s", what, strings.Join(caps, " and "))
	case work.ActGateApprove:
		fmt.Fprintf(&b, "Pass the gate of %s", what)
	case work.ActGateReject:
		fmt.Fprintf(&b, "Send back the gate of %s", what)
	case work.ActMerge:
		fmt.Fprintf(&b, "Merge the pull request of %s", what)
	case work.ActCancel:
		fmt.Fprintf(&b, "Cancel %s", what)
		if st := itemProgress(d); st != "" {
			fmt.Fprintf(&b, "\nNow: %s", st)
		}
	case work.ActSteer:
		fmt.Fprintf(&b, "Tell %s", what)
	case work.ActAnswer:
		fmt.Fprintf(&b, "Answer %s", what)
	default:
		fmt.Fprintf(&b, "%s on %s", in.Action, what)
	}
	if t := strings.TrimSpace(in.Text); t != "" {
		fmt.Fprintf(&b, "\n“%s”", oneLine(t, 600))
	}
	if d.URL != "" {
		b.WriteString("\n" + d.URL)
	}
	return b.String(), true
}

// approvalText is how a bridge asks the person about an assistant's pending call.
func (s *server) approvalText(ctx context.Context, login, tool, preview string) string {
	if t, ok := s.confirmText(ctx, login, tool, preview); ok {
		return t
	}
	return fmt.Sprintf("I want to run %s:\n%s", tool, clip(preview, 1500))
}

// clip cuts s to n bytes, marking the cut.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// itemProgress is where an item stands, in a line, for a person deciding whether to stop it: its state, how far along
// its attempts are, and what it last said ("running · attempt 2 of 3 · CI failing on the e2e job").
func itemProgress(d work.Detail) string {
	if d.ID == "" {
		return ""
	}
	parts := []string{string(d.State)}
	if d.RawState != "" && d.RawState != string(d.State) {
		parts[0] = d.RawState
	}
	if d.Progress != "" {
		parts = append(parts, d.Progress)
	}
	if d.Summary != "" {
		parts = append(parts, oneLine(d.Summary, 200))
	}
	return strings.Join(parts, " · ")
}
