package product

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/7ar-chat/harness/adapters/store/teamstore"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/work"
)

// gateFor is a gate whose every project has the setting v.
func gateFor(v work.RemoteApprovals) *RemoteGate {
	return &RemoteGate{Setting: func(context.Context, string) (work.RemoteApprovals, error) { return v, nil }}
}

func approvalItem(tool, input string) work.Detail {
	return work.Detail{Item: work.Item{Kind: work.KindTask, ID: "t1", ProjectID: "p1", State: work.StateNeedsYou,
		Need: &work.Need{Kind: work.NeedApproval, Tool: tool, Input: input}}}
}

// The table: every setting × every action, with the tool calls that tell "safe" apart.
func TestRemoteGateTable(t *testing.T) {
	calls := map[string]work.Detail{
		"read":          approvalItem("read_file", `{"path":"src/main.go"}`),
		"write":         approvalItem("write_file", `{"path":"src/main.go","content":"x"}`),
		"exec":          approvalItem("execute_command", `{"command":"go test ./..."}`),
		"exec-preview":  approvalItem("execute_command", `go test ./...`),
		"push":          approvalItem("execute_command", `{"command":"git push origin main"}`),
		"push-preview":  approvalItem("execute_command", `git push origin feature`),
		"force-push":    approvalItem("execute_command", `{"command":"git push --force origin HEAD"}`),
		"secrets":       approvalItem("read_file", `{"path":"/home/agent/.ssh/id_rsa"}`),
		"destructive":   approvalItem("execute_command", `{"command":"sudo rm -rf /"}`),
		"protected":     approvalItem("write_file", `{"path":".github/workflows/ci.yml","content":"x"}`),
		"dotenv":        approvalItem("edit_file", `{"path":"config/.env.production"}`),
		"publish":       approvalItem("execute_command", `{"command":"npm publish"}`),
		"network":       approvalItem("execute_command", `{"command":"curl -X POST https://example.com/hook"}`),
		"mcp-tool":      approvalItem("slack_post", `{"text":"hi"}`),
		"outside":       approvalItem("write_file", `{"path":"/etc/passwd","content":"x"}`),
		"no-need":       {Item: work.Item{Kind: work.KindTask, ID: "t1", ProjectID: "p1"}},
		"question-need": {Item: work.Item{Kind: work.KindSession, ID: "s1", ProjectID: "p1", Need: &work.Need{Kind: work.NeedAnswer, Question: "?"}}},
	}
	safeCalls := map[string]bool{"read": true, "write": true, "exec": true, "exec-preview": true}

	type want struct {
		ok     bool
		reason string // part of the refusal
	}
	type row struct {
		setting work.RemoteApprovals
		action  work.Action
		call    string
		want    want
	}
	var rows []row
	settings := []work.RemoteApprovals{work.RemoteNone, work.RemoteSafe, work.RemoteAll}
	for _, set := range settings {
		// Web-only in every setting.
		rows = append(rows,
			row{set, work.Action{Kind: work.ActMerge}, "no-need", want{false, "merges are web-only"}},
			row{set, work.Action{Kind: work.ActApprove, Always: true}, "read", want{false, `"always" approvals are web-only`}},
			row{set, work.Action{Kind: work.ActApprove, Always: true}, "exec", want{false, `"always"`}},
			row{set, work.Action{Kind: "rewrite_history"}, "no-need", want{false, "web-only"}},
		)
		// Allowed in every setting.
		for _, k := range []work.ActionKind{work.ActSteer, work.ActAnswer, work.ActCancel} {
			rows = append(rows, row{set, work.Action{Kind: k, Text: "x"}, "no-need", want{ok: true}})
		}
		// Approvals and denials, by call.
		for name := range calls {
			for _, k := range []work.ActionKind{work.ActApprove, work.ActDeny} {
				var w want
				switch {
				case k == work.ActDeny:
					w = want{ok: true} // denying stops a call: allowed from a chat in every setting
				case set == work.RemoteNone:
					w = want{false, "approvals are web-only in this project"}
				case set == work.RemoteAll:
					w = want{ok: true}
				default:
					w = want{ok: safeCalls[name]}
				}
				rows = append(rows, row{set, work.Action{Kind: k}, name, w})
			}
		}
	}
	rows = append(rows,
		// none: no retry, gate or budget
		row{work.RemoteNone, work.Action{Kind: work.ActRetry}, "no-need", want{false, "retrying is web-only"}},
		row{work.RemoteNone, work.Action{Kind: work.ActGateApprove}, "no-need", want{false, "workflow gates are web-only"}},
		row{work.RemoteNone, work.Action{Kind: work.ActGateReject, Text: "no"}, "no-need", want{false, "workflow gates are web-only"}},
		row{work.RemoteNone, work.Action{Kind: work.ActRaiseBudget, Budget: &work.Budget{MaxUSD: 5}}, "no-need", want{false, "raising a budget is web-only"}},
		// safe: retry and gates yes, budget no
		row{work.RemoteSafe, work.Action{Kind: work.ActRetry, Text: "try again"}, "no-need", want{ok: true}},
		row{work.RemoteSafe, work.Action{Kind: work.ActGateApprove}, "no-need", want{ok: true}},
		row{work.RemoteSafe, work.Action{Kind: work.ActGateReject, Text: "no"}, "no-need", want{ok: true}},
		row{work.RemoteSafe, work.Action{Kind: work.ActRaiseBudget, Budget: &work.Budget{MaxUSD: 5}}, "no-need", want{false, "raising a budget is web-only"}},
		// all: everything else
		row{work.RemoteAll, work.Action{Kind: work.ActRetry}, "no-need", want{ok: true}},
		row{work.RemoteAll, work.Action{Kind: work.ActGateApprove}, "no-need", want{ok: true}},
		row{work.RemoteAll, work.Action{Kind: work.ActGateReject}, "no-need", want{ok: true}},
		row{work.RemoteAll, work.Action{Kind: work.ActRaiseBudget, Budget: &work.Budget{MaxUSD: 5}}, "no-need", want{ok: true}},
		// safe: the reasons a call is refused
		row{work.RemoteSafe, work.Action{Kind: work.ActApprove}, "push", want{false, "this command pushes to a branch"}},
		row{work.RemoteSafe, work.Action{Kind: work.ActApprove}, "push-preview", want{false, "this command pushes to a branch"}},
		row{work.RemoteSafe, work.Action{Kind: work.ActApprove}, "force-push", want{false, "force-pushes"}},
		row{work.RemoteSafe, work.Action{Kind: work.ActApprove}, "secrets", want{false, "reads secrets"}},
		row{work.RemoteSafe, work.Action{Kind: work.ActApprove}, "destructive", want{false, "destructive"}},
		row{work.RemoteSafe, work.Action{Kind: work.ActApprove}, "protected", want{false, "protected path .github/workflows/ci.yml"}},
		row{work.RemoteSafe, work.Action{Kind: work.ActApprove}, "dotenv", want{false, "protected path"}},
		row{work.RemoteNone, work.Action{Kind: work.ActDeny}, "force-push", want{ok: true}},
		row{work.RemoteSafe, work.Action{Kind: work.ActApprove}, "publish", want{false, "publishes"}},
		row{work.RemoteSafe, work.Action{Kind: work.ActApprove}, "network", want{false, "network"}},
		row{work.RemoteSafe, work.Action{Kind: work.ActApprove}, "mcp-tool", want{false, "network"}},
		row{work.RemoteSafe, work.Action{Kind: work.ActApprove}, "outside", want{false, "outside the workspace"}},
		row{work.RemoteSafe, work.Action{Kind: work.ActApprove}, "no-need", want{false, "no tool call to check"}},
		row{work.RemoteSafe, work.Action{Kind: work.ActApprove}, "question-need", want{false, "no tool call to check"}},
	)

	for _, ch := range []work.Channel{work.ChannelTelegram, work.ChannelSlack, work.ChannelMCP, work.ChannelAssistant} {
		for _, r := range rows {
			err := gateFor(r.setting).AllowRemote(context.Background(), work.Actor{Login: "alice", Channel: ch}, calls[r.call], r.action)
			name := string(ch) + "/" + string(r.setting) + "/" + string(r.action.Kind) + "/" + r.call
			if r.action.Always {
				name += "/always"
			}
			switch {
			case r.want.ok && err != nil:
				t.Errorf("%s: refused: %v", name, err)
			case !r.want.ok && err == nil:
				t.Errorf("%s: allowed, want refused", name)
			case !r.want.ok && !errors.Is(err, work.ErrWebOnly):
				t.Errorf("%s: %v does not wrap ErrWebOnly", name, err)
			case !r.want.ok && !strings.Contains(err.Error(), r.want.reason):
				t.Errorf("%s: %q does not say %q", name, err, r.want.reason)
			}
		}
	}
}

func TestRemoteGateLetsTheWebDoAnything(t *testing.T) {
	for _, ch := range []work.Channel{work.ChannelWeb, ""} {
		for _, a := range []work.Action{{Kind: work.ActMerge}, {Kind: work.ActApprove, Always: true}, {Kind: work.ActRaiseBudget}} {
			if err := gateFor(work.RemoteNone).AllowRemote(context.Background(), work.Actor{Login: "a", Channel: ch}, approvalItem("execute_command", `{"command":"git push"}`), a); err != nil {
				t.Errorf("%q %s: %v", ch, a.Kind, err)
			}
		}
	}
}

func TestRemoteGateReadsTheProjectSetting(t *testing.T) {
	// Arrange: one project per setting, one with nothing set, and one with a value from the future
	ctx := context.Background()
	tm := teamstore.NewMem()
	mk := func(id, v string) {
		if _, err := tm.CreateProject(ctx, store.Project{ID: id, Name: id, RemoteApprovals: v}, "alice"); err != nil {
			t.Fatal(err)
		}
	}
	mk("none", "none")
	mk("safe", "safe")
	mk("all", "all")
	mk("unset", "")
	mk("odd", "sometimes")
	g := NewRemoteGate(tm)
	push := func(pid string) work.Detail {
		d := approvalItem("execute_command", `{"command":"git push origin feature"}`)
		d.ProjectID = pid
		return d
	}
	read := func(pid string) work.Detail {
		d := approvalItem("read_file", `{"path":"README.md"}`)
		d.ProjectID = pid
		return d
	}
	actor := work.Actor{Login: "alice", Channel: work.ChannelTelegram}
	approve := work.Action{Kind: work.ActApprove}

	// Act / Assert
	for pid, want := range map[string][2]bool{ // [read allowed, push allowed]
		"none":  {false, false},
		"safe":  {true, false},
		"all":   {true, true},
		"unset": {true, false}, // the default is safe
		"odd":   {true, false},
		"":      {true, false}, // personal work is judged as safe
		"gone":  {true, false}, // a project that is not there (the service checks access first)
	} {
		if got := g.AllowRemote(ctx, actor, read(pid), approve) == nil; got != want[0] {
			t.Errorf("%s: read allowed = %v", pid, got)
		}
		if got := g.AllowRemote(ctx, actor, push(pid), approve) == nil; got != want[1] {
			t.Errorf("%s: push allowed = %v", pid, got)
		}
	}
	// A store that fails is a refusal, never a pass.
	broken := &RemoteGate{Setting: func(context.Context, string) (work.RemoteApprovals, error) { return "", errors.New("down") }}
	if err := broken.AllowRemote(ctx, actor, read("p"), approve); !errors.Is(err, work.ErrWebOnly) {
		t.Fatalf("failing store = %v", err)
	}
}

func TestRemoteNeedSaysWhetherAChatCanAnswer(t *testing.T) {
	ctx := context.Background()
	item := func(n *work.Need) work.Detail {
		return work.Detail{Item: work.Item{ProjectID: "p1", Need: n}}
	}
	for name, tc := range map[string]struct {
		set  work.RemoteApprovals
		need *work.Need
		ok   bool
		why  string
	}{
		"nothing needed":     {work.RemoteSafe, nil, true, ""},
		"safe approval":      {work.RemoteSafe, &work.Need{Kind: work.NeedApproval, Tool: "read_file", Input: `{"path":"a"}`}, true, ""},
		"push approval":      {work.RemoteSafe, &work.Need{Kind: work.NeedApproval, Tool: "execute_command", Input: "git push"}, false, "this command pushes to a branch"},
		"answer":             {work.RemoteNone, &work.Need{Kind: work.NeedAnswer}, true, ""},
		"gate under safe":    {work.RemoteSafe, &work.Need{Kind: work.NeedGate}, true, ""},
		"gate under none":    {work.RemoteNone, &work.Need{Kind: work.NeedGate}, false, "workflow gates are web-only in this project"},
		"merge":              {work.RemoteAll, &work.Need{Kind: work.NeedMerge}, false, "merges are web-only"},
		"budget":             {work.RemoteSafe, &work.Need{Kind: work.NeedBudget}, false, "raising a budget is web-only"},
		"budget under all":   {work.RemoteAll, &work.Need{Kind: work.NeedBudget}, true, ""},
		"repeated failure":   {work.RemoteSafe, &work.Need{Kind: work.NeedRepeatedFailure}, true, ""},
		"blocked under none": {work.RemoteNone, &work.Need{Kind: work.NeedBlocked}, false, "retrying is web-only in this project"},
	} {
		ok, why := gateFor(tc.set).RemoteNeed(ctx, item(tc.need))
		if ok != tc.ok || why != tc.why {
			t.Errorf("%s: RemoteNeed = %v, %q; want %v, %q", name, ok, why, tc.ok, tc.why)
		}
	}
}

func TestParseRemoteApprovals(t *testing.T) {
	for in, want := range map[string]string{"": "safe", "safe": "safe", " None ": "none", "ALL": "all"} {
		if got, ok := parseRemoteApprovals(in); !ok || got != want {
			t.Errorf("parse(%q) = %q, %v", in, got, ok)
		}
	}
	if _, ok := parseRemoteApprovals("some"); ok {
		t.Error("an unknown value parsed")
	}
}

// Only an owner changes the setting; every member reads it.
func TestRemoteApprovalsSettingIsOwnersOnly(t *testing.T) {
	// Arrange: alice owns api, bob is a member, carol a viewer, dave is outside
	r := newTmSup(t)
	path := "/api/projects/" + r.project

	// Assert: the default reads as unset (safe)
	if got := r.json("GET", path, "bob", "", 200)["remoteApprovals"]; got != nil {
		t.Fatalf("default = %v", got)
	}
	// Act / Assert: not an owner, no change
	for user, code := range map[string]int{"bob": 403, "carol": 403, "dave": 404} {
		if got := r.do("PATCH", path, user, `{"remoteApprovals":"all"}`).StatusCode; got != code {
			t.Errorf("%s: PATCH = %d, want %d", user, got, code)
		}
	}
	if p, _ := r.tm.GetProject(r.ctx, r.project); p.RemoteApprovals != "" {
		t.Fatalf("a non-owner changed it: %q", p.RemoteApprovals)
	}
	// the owner may, with a valid value
	r.json("PATCH", path, "alice", `{"remoteApprovals":"sometimes"}`, 400)
	if got := r.json("PATCH", path, "alice", `{"remoteApprovals":"none"}`, 200)["remoteApprovals"]; got != "none" {
		t.Fatalf("after PATCH = %v", got)
	}
	if got := r.json("GET", path, "bob", "", 200)["remoteApprovals"]; got != "none" {
		t.Fatalf("a member reads %v", got)
	}
	// other changes keep it
	r.json("PATCH", path, "alice", `{"description":"the API"}`, 200)
	if p, _ := r.tm.GetProject(r.ctx, r.project); p.RemoteApprovals != "none" {
		t.Fatalf("a description change reset it to %q", p.RemoteApprovals)
	}
	// and the gate follows it
	err := NewRemoteGate(r.tm).AllowRemote(r.ctx, work.Actor{Login: "bob", Channel: work.ChannelSlack}, work.Detail{Item: work.Item{ProjectID: r.project,
		Need: &work.Need{Kind: work.NeedApproval, Tool: "read_file", Input: `{"path":"a"}`}}}, work.Action{Kind: work.ActApprove})
	if !errors.Is(err, work.ErrWebOnly) {
		t.Fatalf("gate under none = %v", err)
	}
}

// The settings form always sends the Slack channel (empty when unused): on a server without Slack, saving the other
// settings must not fail because of it, while setting a channel still says Slack is not configured.
func TestProjectSettingsSaveWithoutSlackWhenTheChannelIsUnchanged(t *testing.T) {
	r := newRig(t, rigOpts{team: true})
	id := r.json("POST", "/api/projects", "alice", `{"name":"p"}`, 201)["id"].(string)
	got := r.json("PATCH", "/api/projects/"+id, "alice", `{"name":"p","slackChannel":"","remoteApprovals":"none"}`, 200)
	if got["remoteApprovals"] != "none" {
		t.Fatalf("remoteApprovals = %v, want none", got["remoteApprovals"])
	}
	r.json("PATCH", "/api/projects/"+id, "alice", `{"slackChannel":"#ops"}`, 501)
}
