package product

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/work"
	"github.com/7ar-chat/harness/sdk"
)

// The remote-approval gate: what a person may decide about a project's work from a chat (the assistant, Telegram,
// Slack, MCP), where they may not see the diff, the command or the pull request. Each project chooses (an owner, in
// Settings › General):
//
//   - none: from a chat you read, create work, steer, answer and cancel; every approval, gate, retry, budget and
//     merge goes to the web;
//   - safe (the default): also approve or deny the tool calls the factory policy classifies as inside the workspace
//     (reads, workspace writes, commands that stay in the workspace) and that touch no protected path, plus retry and
//     pass or send back a workflow gate; never a push, a secret, the network, a publish or anything destructive, and
//     never raising a budget;
//   - all: everything but the two that are web-only in every setting: "always" approvals and merges.
//
// RemoteGate implements work.Gatekeeper; every refusal wraps work.ErrWebOnly with the reason.

// parseRemoteApprovals validates a setting ("" is the default, safe).
func parseRemoteApprovals(v string) (string, bool) {
	switch work.RemoteApprovals(strings.ToLower(strings.TrimSpace(v))) {
	case "", work.RemoteSafe:
		return string(work.RemoteSafe), true
	case work.RemoteNone:
		return string(work.RemoteNone), true
	case work.RemoteAll:
		return string(work.RemoteAll), true
	}
	return "", false
}

// projectRemoteApprovals is the effective setting of a stored project value (anything unknown counts as safe).
func projectRemoteApprovals(v string) work.RemoteApprovals {
	out, ok := parseRemoteApprovals(v)
	if !ok {
		return work.RemoteSafe
	}
	return work.RemoteApprovals(out)
}

// RemoteGate is the work.Gatekeeper of the product: it reads each project's RemoteApprovals.
type RemoteGate struct {
	// Setting returns a project's setting; a personal item (no project) is judged as safe.
	Setting func(ctx context.Context, projectID string) (work.RemoteApprovals, error)
	// Protected are the protected path globs (nil: the factory policy's DefaultProtected).
	Protected []string
}

var _ work.Gatekeeper = (*RemoteGate)(nil)

// NewRemoteGate returns the gate over the projects of the team store.
func NewRemoteGate(team store.TeamStore) *RemoteGate {
	return &RemoteGate{Setting: func(ctx context.Context, projectID string) (work.RemoteApprovals, error) {
		p, err := team.GetProject(ctx, projectID)
		if err != nil {
			return "", err
		}
		return projectRemoteApprovals(p.RemoteApprovals), nil
	}}
}

// remoteGate is the server's gate (the one the work service is given).
func (s *server) remoteGate() *RemoteGate { return NewRemoteGate(s.team) }

func webOnly(reason string) error { return fmt.Errorf("%s: %w", reason, work.ErrWebOnly) }

func (g *RemoteGate) setting(ctx context.Context, projectID string) (work.RemoteApprovals, error) {
	if projectID == "" || g.Setting == nil {
		return work.RemoteSafe, nil
	}
	v, err := g.Setting(ctx, projectID)
	if errors.Is(err, store.ErrNotFound) {
		return work.RemoteSafe, nil
	}
	if err != nil {
		return "", webOnly("the project's remote-approval setting could not be read")
	}
	return projectRemoteApprovals(string(v)), nil
}

// AllowRemote implements work.Gatekeeper.
func (g *RemoteGate) AllowRemote(ctx context.Context, actor work.Actor, item work.Detail, a work.Action) error {
	if !actor.Channel.Remote() {
		return nil
	}
	// Web-only in every setting.
	if a.Kind == work.ActMerge {
		return webOnly("merges are web-only")
	}
	if a.Always {
		return webOnly(`"always" approvals are web-only`)
	}
	setting, err := g.setting(ctx, item.ProjectID)
	if err != nil {
		return err
	}
	switch a.Kind {
	case work.ActSteer, work.ActAnswer, work.ActCancel, work.ActDeny:
		return nil // every setting: denying a tool call stops it, like cancelling, so it is safe from anywhere
	case work.ActApprove:
		switch setting {
		case work.RemoteAll:
			return nil
		case work.RemoteNone:
			return webOnly("approvals are web-only in this project")
		}
		return g.safeCall(item.Need)
	case work.ActRetry:
		if setting == work.RemoteNone {
			return webOnly("retrying is web-only in this project")
		}
		return nil
	case work.ActGateApprove, work.ActGateReject:
		if setting == work.RemoteNone {
			return webOnly("workflow gates are web-only in this project")
		}
		return nil
	case work.ActRaiseBudget:
		if setting == work.RemoteAll {
			return nil
		}
		return webOnly("raising a budget is web-only")
	}
	return webOnly(fmt.Sprintf("%q is web-only", a.Kind))
}

// safeCall allows deciding a pending tool call from a chat only when the factory policy classifies it as inside the
// workspace (a read, a workspace write, a command that stays in the workspace) and it touches no protected path.
func (g *RemoteGate) safeCall(n *work.Need) error {
	if n == nil || n.Kind != work.NeedApproval || n.Tool == "" {
		return webOnly("there is no tool call to check")
	}
	ok, why := remoteSafeCall(n.Tool, n.Input, g.Protected)
	if !ok {
		return webOnly(why)
	}
	return nil
}

// remoteSafeCall classifies a tool call with the factory policy and says whether it is safe to decide from a chat,
// and otherwise why not.
func remoteSafeCall(tool, input string, protected []string) (bool, string) {
	a := harness.ClassifyToolCall(tool, toolArgs(tool, input))
	switch a.Kind {
	case "read", "write_workspace", "exec":
		for _, p := range a.Paths {
			if _, hit := harness.ProtectedPath(protected, p); hit {
				return false, "this call touches the protected path " + p
			}
		}
		if f := secretFileIn(tool, input); f != "" {
			return false, "this call reads or touches a file that holds secrets (" + f + "): decide it in the web"
		}
		return true, ""
	case "git_push":
		return false, "this command pushes to a branch"
	case "git_force_push":
		return false, "this command force-pushes"
	case "merge":
		return false, "this command merges"
	case "secrets":
		return false, "this call reads secrets"
	case "destructive":
		return false, "this command is destructive"
	case "outside_workspace":
		return false, "this call acts outside the workspace"
	case "publish":
		return false, "this command publishes"
	case "net":
		return false, "this call reaches the network"
	}
	return false, "this call is not one the policy knows to be safe"
}

// toolArgs is the JSON arguments of a pending call: the input as it is when it is a JSON object, and for a command
// given as plain text (a preview), that command.
func toolArgs(tool, input string) string {
	in := strings.TrimSpace(input)
	var obj map[string]any
	if json.Unmarshal([]byte(in), &obj) == nil {
		return in
	}
	if tool == "execute_command" {
		b, _ := json.Marshal(map[string]string{"command": in})
		return string(b)
	}
	return in
}

// RemoteNeed says whether what an item waits for can be decided from a chat under the project's setting, and why
// not: the main action of each need is checked (approval: approve, answer: answer, gate: pass it, merge: merge,
// budget: raise it, a failure or a block: retry).
func (g *RemoteGate) RemoteNeed(ctx context.Context, item work.Detail) (bool, string) {
	if item.Need == nil {
		return true, ""
	}
	act := work.Action{Kind: work.ActRetry}
	switch item.Need.Kind {
	case work.NeedApproval:
		act.Kind = work.ActApprove
	case work.NeedAnswer:
		act.Kind = work.ActAnswer
	case work.NeedGate:
		act.Kind = work.ActGateApprove
	case work.NeedMerge:
		act.Kind = work.ActMerge
	case work.NeedBudget:
		act.Kind = work.ActRaiseBudget
	}
	err := g.AllowRemote(ctx, work.Actor{Channel: work.ChannelAssistant}, item, act)
	if err == nil {
		return true, ""
	}
	return false, strings.TrimSuffix(err.Error(), ": "+work.ErrWebOnly.Error())
}

// secretFile matches a file name that holds secrets, as a whole path element or word of a command: environment files
// (.env, .env.local; not the .example, .sample and .template ones), private keys and certificates, credential files and
// the directories of a person's keys. It over-matches on purpose: a refusal only sends the decision to the web.
var secretFile = regexp.MustCompile(`(?i)(?:^|[\s/"'=:;|&(<>` + "`" + `])(` +
	`\.env(?:\.[\w.-]+)?|[\w.-]+\.(?:pem|key|p12|pfx|jks|keystore|ppk)|id_(?:rsa|dsa|ecdsa|ed25519)[\w.-]*|` +
	`credentials(?:\.[\w]+)?|secrets?\.(?:ya?ml|json|toml|env|txt)|\.npmrc|\.netrc|\.pgpass|\.git-credentials|\.pypirc|` +
	`\.aws|\.ssh|\.gnupg|\.docker/config\.json|\.kube/config|kubeconfig` +
	`)(?:$|[\s/"'=:;|&)<>` + "`" + `])`)

// secretFileIn returns the first secret-holding file name a pending call mentions ("" when none): in the call's
// arguments for a tool with a JSON input, in the command line for a command.
func secretFileIn(tool, input string) string {
	text := toolArgs(tool, input)
	var obj map[string]any
	if json.Unmarshal([]byte(text), &obj) == nil {
		var parts []string
		for _, v := range obj {
			if s, ok := v.(string); ok {
				parts = append(parts, s)
			}
		}
		text = strings.Join(parts, "\n")
	}
	for _, m := range secretFile.FindAllStringSubmatch(text, -1) {
		name := strings.ToLower(m[1])
		switch name {
		case ".env.example", ".env.sample", ".env.template", ".env.dist":
			continue
		}
		return m[1]
	}
	return ""
}
