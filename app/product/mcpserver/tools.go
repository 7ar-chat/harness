// Package mcpserver is the product's API for work, for a chat: the tools a model uses to see what agents are doing,
// what waits for the person, to start work (after checking it is not already done or in progress) and to act on it.
//
// The tools are defined once (Tools) and exposed through two adapters:
//
//   - NewHandler serves them as an MCP server over Streamable HTTP (harness-web mounts it at /mcp), authenticated by
//     personal access tokens (core/apitoken), for any MCP client: Claude Desktop, Claude Code, Cursor...
//   - HarnessTools offers the same tools to an in-process agent (the built-in assistant) as a tools.Provider.
//
// Every call goes through work.Service as the person, from a remote channel: what may be approved from a chat is
// decided by the service and each project's remote-approval setting, never here.
package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/7ar-chat/harness/core/work"
)

// Project is a project the person belongs to.
type Project struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Role        string `json:"role"` // owner, member or viewer
	Description string `json:"description,omitempty"`
	URL         string `json:"url,omitempty"`
}

// Projects lists the projects a person belongs to.
type Projects interface {
	ListProjects(ctx context.Context, login string) ([]Project, error)
}

// ProjectsFunc adapts a function to Projects.
type ProjectsFunc func(ctx context.Context, login string) ([]Project, error)

// ListProjects implements Projects.
func (f ProjectsFunc) ListProjects(ctx context.Context, login string) ([]Project, error) {
	return f(ctx, login)
}

// Deps is what the tools run on.
type Deps struct {
	Work work.Service
	// Projects serves list_projects (nil: the tool answers that projects cannot be listed here).
	Projects Projects
}

// Tool is one tool, as both adapters expose it.
type Tool struct {
	Name        string
	Title       string
	Description string
	Input       *jsonschema.Schema
	// ReadOnly tools do not change anything (an MCP annotation, so clients may skip confirming them).
	ReadOnly bool
	// Destructive tools may undo or stop work (an MCP annotation).
	Destructive bool
	run         func(ctx context.Context, d Deps, a work.Actor, args json.RawMessage) (Result, error)
	resolved    *jsonschema.Resolved
}

// Result is what a tool call returns to the model: plain text, and whether the call failed (a failed call is still a
// result the model reads, so it can correct itself or tell the person).
type Result struct {
	Text    string
	IsError bool
}

// Call runs the tool named name with the JSON arguments args as actor. Unknown tools, invalid arguments and every
// error of the service come back as a Result with IsError set, in words a model can act on.
func Call(ctx context.Context, d Deps, actor work.Actor, name string, args json.RawMessage) Result {
	t, ok := byName[name]
	if !ok {
		return Result{Text: fmt.Sprintf("Unknown tool %q.", name), IsError: true}
	}
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage("{}")
	}
	var inst any
	if err := json.Unmarshal(args, &inst); err != nil {
		return Result{Text: "Invalid arguments: not a JSON object.", IsError: true}
	}
	if err := t.resolved.Validate(inst); err != nil {
		return Result{Text: "Invalid arguments: " + err.Error(), IsError: true}
	}
	if d.Work == nil {
		return Result{Text: "Work is not available on this server.", IsError: true}
	}
	res, err := t.run(ctx, d, actor, args)
	if err != nil {
		return errorResult(name, actor, err)
	}
	return res
}

// errorResult turns a service error into words for the model.
func errorResult(tool string, actor work.Actor, err error) Result {
	var msg string
	switch {
	case errors.Is(err, work.ErrNotFound):
		msg = "Not found: no such work item, or the person cannot see it. Check the kind and id (list_work shows them)."
	case errors.Is(err, work.ErrForbidden):
		msg = "Not allowed: the person's role in this project does not permit this (viewers can only read)."
	case errors.Is(err, work.ErrInvalid):
		msg = "Invalid request: " + err.Error() + ". Fix the arguments and try again."
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		msg = "The request was cancelled or timed out. Try again."
	default:
		slog.Error("mcp: tool failed", "tool", tool, "login", actor.Login, "error", err)
		msg = "The server failed to do this (an internal error was logged). Try again later, or use the web app."
	}
	return Result{Text: msg, IsError: true}
}

// decode reads args into v (already validated against the schema).
func decode[T any](args json.RawMessage) (T, error) {
	var v T
	if err := json.Unmarshal(args, &v); err != nil {
		return v, fmt.Errorf("%w: %v", work.ErrInvalid, err)
	}
	return v, nil
}

var (
	kinds      = []work.Kind{work.KindSession, work.KindTask, work.KindRequirement, work.KindRun}
	states     = []work.State{work.StateQueued, work.StateRunning, work.StateNeedsYou, work.StateInReview, work.StateIdle, work.StateDone, work.StateFailed, work.StateCancelled}
	draftKinds = []work.Kind{work.KindTask, work.KindSession, work.KindRequirement}
	actions    = []work.ActionKind{work.ActApprove, work.ActDeny, work.ActAnswer, work.ActSteer, work.ActRetry, work.ActRaiseBudget, work.ActGateApprove, work.ActGateReject, work.ActMerge, work.ActCancel}
)

func refProps() map[string]*jsonschema.Schema {
	return map[string]*jsonschema.Schema{
		"kind": enum("The item's kind, as list_work shows it.", kinds...),
		"id":   nonEmpty("The item's id, as list_work shows it.", 200),
	}
}

func draftProps() map[string]*jsonschema.Schema {
	return map[string]*jsonschema.Schema{
		"project_id": nonEmpty("The project the work belongs to (list_projects gives the ids).", 200),
		"kind":       enum("What to start: task (default) an unattended agent that ends in a pull request; session a conversation with an agent; requirement a goal that groups tasks.", draftKinds...),
		"title":      nonEmpty("A short title, as a person would name the work.", 200),
		"body":       nonEmpty("The spec: what to do, self-contained, in the words the agent will read. The agent does not see this conversation.", 20000),
		"role":       str("Optional agent role of the project to run it with.", 100),
		"parent_id":  str("Optional requirement id this work belongs to.", 200),
		"policy": enum("Tasks only. sandboxed (default): the agent runs unattended and runs commands inside its sandbox WITHOUT asking anyone. "+
			"supervised: every command that is not read-only, file write and network call of the task waits for a person's approval (it shows up as work that needs the person). "+
			"Use supervised only when the person asks to approve what the agent does.", "sandboxed", "supervised"),
	}
}

// definitions is the one list both adapters expose. Names and schemas here are the API: change them deliberately.
func definitions() []*Tool {
	return []*Tool{
		{
			Name:  "list_work",
			Title: "List work",
			Description: "List the work items (agent sessions, factory tasks, requirements, workflow runs) the person can see, as compact lines: " +
				"items that need the person come first, and each line shows its state, who is on it (the owner), the project and its web URL. " +
				"Without a filter it lists open items across every project. Set include_closed to also see done, failed and cancelled work " +
				"(to answer \"was this already done?\"). Use get_work for the detail of one item.",
			ReadOnly: true,
			Input: object(nil, map[string]*jsonschema.Schema{
				"project_id":     str("Only this project (list_projects gives the ids).", 200),
				"kinds":          list("Only these kinds.", enum("", kinds...), len(kinds)),
				"states":         list("Only these states. needs_you means waiting for a person (an approval, an answer, a gate, a merge, a budget).", enum("", states...), len(states)),
				"owner":          str("Only work started by this login.", 200),
				"query":          str("Words to match in the title, summary and spec.", 500),
				"include_closed": boolean("Include done, failed and cancelled items (default false)."),
				"limit":          integer("At most this many items (default 50).", 1, 200),
			}),
			run: listWork,
		},
		{
			Name:  "get_work",
			Title: "Get a work item",
			Description: "Get one work item in detail: its state and what it waits for (the pending tool call, the question, the gate...), " +
				"what was asked, the recent activity, its sub-items, its pull request, and the actions the person may take on it from this chat. " +
				"Read it before acting on an item.",
			ReadOnly: true,
			Input:    object([]string{"kind", "id"}, refProps()),
			run:      getWork,
		},
		{
			Name:  "check_work",
			Title: "Check work before starting it",
			Description: "Check a draft before starting it: finds work already in progress, work already done and team decisions against it, " +
				"in the draft's project. Returns a verdict (clear, related, duplicate, already_done, decided_against) and the related work. " +
				"Nothing is created. create_work runs the same check itself.",
			ReadOnly: true,
			Input:    object([]string{"project_id", "title", "body"}, draftProps()),
			run:      checkWork,
		},
		{
			Name:  "create_work",
			Title: "Start work",
			Description: "Start work in a project: an unattended task (default), a session or a requirement. The server first checks for work " +
				"in progress, work already done and decisions against it. When that check blocks, NOTHING is created: the result lists the " +
				"related work and an acknowledgement token. Then you MUST show the related work to the person and ask whether to go ahead; " +
				"only after the person explicitly confirms, call create_work again with the same fields and acknowledged set to that token. " +
				"Never acknowledge on your own. A task is unattended: by default (policy sandboxed) its agent runs commands inside its sandbox " +
				"without asking anyone; set policy supervised when the person wants to approve what it does.",
			Input: func() *jsonschema.Schema {
				p := draftProps()
				p["acknowledged"] = str("The token from a blocked create_work, only after the person confirmed they want this despite the related work.", 1000)
				return object([]string{"project_id", "title", "body"}, p)
			}(),
			run: createWork,
		},
		{
			Name:  "act_on_work",
			Title: "Act on a work item",
			Description: "Act on a work item as the person. Actions: approve or deny the pending tool call (once: approving a tool for " +
				"the rest of a run is only possible in the web app), answer the agent's question (text), steer a running or idle item with a message (text), retry a blocked " +
				"or failed task (text: an optional hint), raise_budget of a task stopped by its cap (budget_usd and/or budget_tokens), " +
				"gate_approve or gate_reject a workflow gate (text: why, for a reject), merge a reviewed pull request, cancel. " +
				"get_work lists the actions available. Many approvals, merges and budget changes are only allowed in the web app, by the " +
				"project's remote-approval setting: then the result says so and gives the link to send the person to. Show the person what " +
				"they approve (the tool and its input) before approving.",
			Input: func() *jsonschema.Schema {
				p := refProps()
				p["action"] = enum("What to do.", actions...)
				p["text"] = str("The answer, the steering message, the retry hint or the reason of a gate rejection.", 20000)
				p["budget_usd"] = number("With raise_budget: the task's new spending cap in US dollars.", 0, 100000)
				p["budget_tokens"] = integer("With raise_budget: the task's new token cap.", 1, 1e12)
				return object([]string{"kind", "id", "action"}, p)
			}(),
			Destructive: true,
			run:         actOnWork,
		},
		{
			Name:        "list_projects",
			Title:       "List projects",
			Description: "List the projects the person is a member of, with their role (owner, member, viewer: viewers can only read) and ids for the other tools.",
			ReadOnly:    true,
			Input:       object(nil, map[string]*jsonschema.Schema{}),
			run:         listProjects,
		},
		{
			Name:  "whats_waiting",
			Title: "What's waiting for me",
			Description: "A digest of everything waiting for a person (approvals, questions, gates, merges, budgets, repeated failures), grouped " +
				"by project, with who is on each item and its link. Use it for \"what needs me?\" or a morning summary.",
			ReadOnly: true,
			Input: object(nil, map[string]*jsonschema.Schema{
				"project_id": str("Only this project.", 200),
				"mine_only":  boolean("Only work the person started (default: everything waiting that they can see)."),
			}),
			run: whatsWaiting,
		},
	}
}

var (
	toolList []*Tool
	byName   = map[string]*Tool{}
)

func init() {
	toolList = definitions()
	for _, t := range toolList {
		r, err := t.Input.Resolve(nil)
		if err != nil {
			panic(fmt.Sprintf("mcpserver: tool %s: schema: %v", t.Name, err))
		}
		t.resolved = r
		byName[t.Name] = t
	}
}

// Tools returns the tool definitions, in a stable order. The returned values are shared: do not modify them.
func Tools() []*Tool { return toolList }

// ---- list_work ----

type listArgs struct {
	ProjectID     string       `json:"project_id"`
	Kinds         []work.Kind  `json:"kinds"`
	States        []work.State `json:"states"`
	Owner         string       `json:"owner"`
	Query         string       `json:"query"`
	IncludeClosed bool         `json:"include_closed"`
	Limit         int          `json:"limit"`
}

func listWork(ctx context.Context, d Deps, a work.Actor, args json.RawMessage) (Result, error) {
	in, err := decode[listArgs](args)
	if err != nil {
		return Result{}, err
	}
	closed := in.IncludeClosed
	for _, s := range in.States {
		closed = closed || !s.Open()
	}
	items, err := d.Work.List(ctx, a, work.Filter{ProjectID: in.ProjectID, Kinds: in.Kinds, States: in.States, Owner: in.Owner,
		Query: in.Query, IncludeClosed: closed, Limit: in.Limit})
	if err != nil {
		return Result{}, err
	}
	needsYouFirst(items)
	if len(items) == 0 {
		return Result{Text: "No work matches."}, nil
	}
	var b strings.Builder
	n := 0
	counts := map[work.State]int{}
	for _, it := range items {
		counts[it.State]++
		if it.State == work.StateNeedsYou {
			n++
		}
	}
	fmt.Fprintf(&b, "%d item(s), %d waiting for a person (%s):\n", len(items), n, stateCounts(counts))
	for _, it := range items {
		b.WriteString(line(it, true))
		b.WriteByte('\n')
	}
	return Result{Text: strings.TrimRight(b.String(), "\n")}, nil
}

// stateCounts is "2 running, 1 queued, 3 idle": how many items are in each state, the busiest first, so a reader (the
// assistant) never has to count the lines, nor call an idle session running.
func stateCounts(c map[work.State]int) string {
	states := make([]work.State, 0, len(c))
	for st := range c {
		states = append(states, st)
	}
	sort.Slice(states, func(i, j int) bool {
		if c[states[i]] != c[states[j]] {
			return c[states[i]] > c[states[j]]
		}
		return states[i] < states[j]
	})
	parts := make([]string, 0, len(states))
	for _, st := range states {
		parts = append(parts, fmt.Sprintf("%d %s", c[st], st))
	}
	return strings.Join(parts, ", ")
}

// needsYouFirst moves the items waiting for a person to the front, keeping the service's order otherwise.
func needsYouFirst(items []work.Item) {
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].State == work.StateNeedsYou && items[j].State != work.StateNeedsYou
	})
}

// line is one item in a list:
//
//   - task t1 [needs_you: approval] Fix login · api · on it: alice (via mcp) · started 2h ago · PR #12 open · wants to run bash npm test · <url>
//
// The web's assistant page reads these lines back into cards (web/src/chat/work.ts): keep the two in step.
func line(it work.Item, withProject bool) string {
	state := string(it.State)
	if it.Need != nil {
		state += ": " + string(it.Need.Kind)
	}
	parts := []string{fmt.Sprintf("- %s %s [%s] %s", it.Kind, it.ID, state, oneLine(it.Title, 120))}
	if withProject {
		parts = append(parts, projectName(it))
	}
	who := "on it: " + orDash(it.Owner)
	if it.Via != "" {
		who += " (via " + it.Via + ")"
	}
	parts = append(parts, who)
	if s := timing(it); s != "" {
		parts = append(parts, s)
	}
	if it.PR != nil {
		parts = append(parts, fmt.Sprintf("PR #%d %s", it.PR.Number, it.PR.State))
	}
	if s := needLine(it.Need); s != "" {
		parts = append(parts, s)
	} else if it.Summary != "" {
		parts = append(parts, oneLine(it.Summary, 160))
	}
	if it.URL != "" {
		parts = append(parts, it.URL)
	}
	return strings.Join(parts, " · ")
}

// now is the clock of the ages the tools show (tests set it).
var now = time.Now

// age is how long ago t was, in the coarsest unit that is still useful on a phone: "just now", "25m ago", "5h ago", "3d ago".
func age(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := now().Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d/time.Hour))
	}
	return fmt.Sprintf("%dd ago", int(d/(24*time.Hour)))
}

// timing says how long an item has been going ("started 2h ago") or when it ended ("done 3d ago"), so "is anyone on
// it?" can be answered with how far along it is.
func timing(it work.Item) string {
	if it.State.Open() {
		if a := age(it.CreatedAt); a != "" {
			return "started " + a
		}
		return ""
	}
	if a := age(it.UpdatedAt); a != "" {
		return string(it.State) + " " + a
	}
	return ""
}

func needLine(n *work.Need) string {
	if n == nil {
		return ""
	}
	var s string
	switch {
	case n.Tool != "":
		s = "wants to run " + n.Tool
		if n.Input != "" {
			s += " " + oneLine(n.Input, 120)
		}
	case n.Question != "":
		s = "asks: " + oneLine(n.Question, 160)
	case n.Reason != "":
		s = oneLine(n.Reason, 160)
	}
	if !n.Remote {
		if s != "" {
			s += " "
		}
		s += "(web only)"
	}
	return s
}

func projectName(it work.Item) string {
	switch {
	case it.ProjectName != "":
		return it.ProjectName
	case it.ProjectID != "":
		return it.ProjectID
	}
	return "personal"
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		return string(r[:max-1]) + "…"
	}
	return s
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// ---- get_work ----

type refArgs struct {
	Kind work.Kind `json:"kind"`
	ID   string    `json:"id"`
}

func getWork(ctx context.Context, d Deps, a work.Actor, args json.RawMessage) (Result, error) {
	in, err := decode[refArgs](args)
	if err != nil {
		return Result{}, err
	}
	det, err := d.Work.Get(ctx, a, work.Ref{Kind: in.Kind, ID: in.ID})
	if err != nil {
		return Result{}, err
	}
	return Result{Text: detailText(det)}, nil
}

func detailText(det work.Detail) string {
	var b strings.Builder
	it := det.Item
	fmt.Fprintf(&b, "%s %s: %s\n", it.Kind, it.ID, it.Title)
	fmt.Fprintf(&b, "Project: %s\n", projectName(it))
	state := string(it.State)
	if it.RawState != "" && it.RawState != state {
		state += " (" + it.RawState + ")"
	}
	fmt.Fprintf(&b, "State: %s\n", state)
	who := orDash(it.Owner)
	if it.Via != "" {
		who += " (via " + it.Via + ")"
	}
	fmt.Fprintf(&b, "On it: %s\n", who)
	if s := timing(it); s != "" {
		fmt.Fprintf(&b, "When: %s", s)
		if it.State.Open() {
			if u := age(it.UpdatedAt); u != "" {
				fmt.Fprintf(&b, ", last activity %s", u)
			}
		}
		b.WriteByte('\n')
	}
	if it.ParentID != "" {
		fmt.Fprintf(&b, "Part of: %s\n", it.ParentID)
	}
	if it.PR != nil {
		fmt.Fprintf(&b, "Pull request: #%d (%s) %s\n", it.PR.Number, it.PR.State, it.PR.URL)
	}
	if it.Summary != "" {
		fmt.Fprintf(&b, "Summary: %s\n", it.Summary)
	}
	if it.URL != "" {
		fmt.Fprintf(&b, "Link: %s\n", it.URL)
	}
	if n := it.Need; n != nil {
		fmt.Fprintf(&b, "\nWaiting for: %s\n", n.Kind)
		if n.Tool != "" {
			fmt.Fprintf(&b, "  Tool: %s\n", n.Tool)
			if n.Input != "" {
				fmt.Fprintf(&b, "  Input: %s\n", n.Input)
			}
		}
		if n.Question != "" {
			fmt.Fprintf(&b, "  Question: %s\n", n.Question)
		}
		if n.Reason != "" {
			fmt.Fprintf(&b, "  Reason: %s\n", n.Reason)
		}
		if n.Remote {
			b.WriteString("  Can be answered from this chat.\n")
		} else {
			why := n.RemoteWhy
			if why == "" {
				why = "the project's remote-approval setting"
			}
			fmt.Fprintf(&b, "  Must be answered in the web app (%s): %s\n", why, orDash(it.URL))
		}
	}
	if det.Spec != "" {
		fmt.Fprintf(&b, "\nAsked:\n%s\n", det.Spec)
	}
	if len(det.Recent) > 0 {
		b.WriteString("\nRecent activity (newest last):\n")
		for _, r := range det.Recent {
			fmt.Fprintf(&b, "- %s\n", oneLine(r, 400))
		}
	}
	if len(det.Children) > 0 {
		b.WriteString("\nSub-items:\n")
		for _, c := range det.Children {
			b.WriteString(line(c, false))
			b.WriteByte('\n')
		}
	}
	b.WriteString("\nActions available from here: ")
	if len(det.Actions) == 0 {
		b.WriteString("none")
	} else {
		names := make([]string, len(det.Actions))
		for i, a := range det.Actions {
			names[i] = string(a)
		}
		b.WriteString(strings.Join(names, ", "))
	}
	return b.String()
}

// ---- check_work and create_work ----

type draftArgs struct {
	ProjectID    string    `json:"project_id"`
	Kind         work.Kind `json:"kind"`
	Title        string    `json:"title"`
	Body         string    `json:"body"`
	Role         string    `json:"role"`
	ParentID     string    `json:"parent_id"`
	Policy       string    `json:"policy"`
	Acknowledged string    `json:"acknowledged"`
}

func (in draftArgs) draft() work.Draft {
	k := in.Kind
	if k == "" {
		k = work.KindTask
	}
	return work.Draft{ProjectID: in.ProjectID, Kind: k, Title: strings.TrimSpace(in.Title), Body: in.Body, Role: in.Role,
		ParentID: in.ParentID, Policy: in.Policy, Acknowledged: in.Acknowledged}
}

func checkWork(ctx context.Context, d Deps, a work.Actor, args json.RawMessage) (Result, error) {
	in, err := decode[draftArgs](args)
	if err != nil {
		return Result{}, err
	}
	res, err := d.Work.Check(ctx, a, in.draft())
	if err != nil {
		return Result{}, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Verdict: %s", res.Verdict)
	if res.Blocking() {
		b.WriteString(" (blocking: create_work will ask for the person's acknowledgement)")
	}
	b.WriteByte('\n')
	writeRelated(&b, res.Related)
	return Result{Text: strings.TrimRight(b.String(), "\n")}, nil
}

func writeRelated(b *strings.Builder, rel []work.Related) {
	if len(rel) == 0 {
		b.WriteString("No related work found.\n")
		return
	}
	b.WriteString("Related work:\n")
	for _, r := range rel {
		fmt.Fprintf(b, "- [%s %.0f%%] %s", r.Relation, r.Score*100, r.Why)
		if r.Item != nil {
			fmt.Fprintf(b, " — %s %s %q (%s, on it: %s)", r.Item.Kind, r.Item.ID, r.Item.Title, r.Item.State, orDash(r.Item.Owner))
			if r.Item.URL != "" {
				b.WriteString(" " + r.Item.URL)
			}
		}
		if r.Memory != nil {
			fmt.Fprintf(b, " — decision: %s", oneLine(r.Memory.Text, 300))
		}
		b.WriteByte('\n')
	}
}

func createWork(ctx context.Context, d Deps, a work.Actor, args json.RawMessage) (Result, error) {
	in, err := decode[draftArgs](args)
	if err != nil {
		return Result{}, err
	}
	it, err := d.Work.Create(ctx, a, in.draft())
	var rel *work.RelatedError
	if errors.As(err, &rel) {
		var b strings.Builder
		fmt.Fprintf(&b, "NOT CREATED: related work found (verdict: %s).\n", rel.Result.Verdict)
		writeRelated(&b, rel.Result.Related)
		b.WriteString("\nShow this related work to the person and ask whether to start it anyway. Only if they explicitly confirm, " +
			"call create_work again with the same fields and acknowledged set to this token:\n")
		b.WriteString(rel.Result.Token)
		return Result{Text: b.String()}, nil
	}
	if err != nil {
		return Result{}, err
	}
	return Result{Text: fmt.Sprintf("Created %s %s: %s\nState: %s\nLink: %s", it.Kind, it.ID, it.Title, it.State, orDash(it.URL))}, nil
}

// ---- act_on_work ----

type actArgs struct {
	Kind         work.Kind       `json:"kind"`
	ID           string          `json:"id"`
	Action       work.ActionKind `json:"action"`
	Text         string          `json:"text"`
	BudgetUSD    float64         `json:"budget_usd"`
	BudgetTokens int64           `json:"budget_tokens"`
}

func actOnWork(ctx context.Context, d Deps, a work.Actor, args json.RawMessage) (Result, error) {
	in, err := decode[actArgs](args)
	if err != nil {
		return Result{}, err
	}
	switch in.Action {
	case work.ActAnswer, work.ActSteer, work.ActGateReject:
		if strings.TrimSpace(in.Text) == "" {
			return Result{}, fmt.Errorf("%w: %s needs text", work.ErrInvalid, in.Action)
		}
	case work.ActRaiseBudget:
		if in.BudgetUSD <= 0 && in.BudgetTokens <= 0 {
			return Result{}, fmt.Errorf("%w: raise_budget needs budget_usd or budget_tokens", work.ErrInvalid)
		}
	}
	act := work.Action{Kind: in.Action, Text: in.Text}
	if in.Action == work.ActRaiseBudget {
		act.Budget = &work.Budget{MaxUSD: in.BudgetUSD, MaxTokens: in.BudgetTokens}
	}
	ref := work.Ref{Kind: in.Kind, ID: in.ID}
	it, err := d.Work.Act(ctx, a, ref, act)
	if errors.Is(err, work.ErrWebOnly) {
		link := it.URL
		if link == "" {
			if det, gerr := d.Work.Get(ctx, a, ref); gerr == nil {
				link = det.URL
				if link == "" && d.Projects != nil && det.ProjectID != "" {
					if ps, perr := d.Projects.ListProjects(ctx, a.Login); perr == nil {
						for _, pr := range ps {
							if pr.ID == det.ProjectID {
								link = pr.URL
							}
						}
					}
				}
			}
		}
		why := strings.TrimSuffix(strings.TrimPrefix(err.Error(), work.ErrWebOnly.Error()), work.ErrWebOnly.Error())
		why = strings.TrimSpace(strings.Trim(strings.TrimSpace(why), ":"))
		if why == "" {
			why = "the project's remote-approval setting"
		}
		return Result{Text: fmt.Sprintf("NOT DONE: %s on %s %s must be taken in the web app (%s). Send the person this link to do it there: %s",
			in.Action, in.Kind, in.ID, why, orDash(link))}, nil
	}
	if err != nil {
		return Result{}, err
	}
	return Result{Text: fmt.Sprintf("Done: %s on %s %s.\nNow: %s", in.Action, in.Kind, in.ID, strings.TrimPrefix(line(it, true), "- "))}, nil
}

// ---- list_projects ----

func listProjects(ctx context.Context, d Deps, a work.Actor, _ json.RawMessage) (Result, error) {
	if d.Projects == nil {
		return Result{Text: "Projects cannot be listed on this server.", IsError: true}, nil
	}
	ps, err := d.Projects.ListProjects(ctx, a.Login)
	if err != nil {
		return Result{}, err
	}
	if len(ps) == 0 {
		return Result{Text: "The person is not a member of any project."}, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d project(s):\n", len(ps))
	for _, p := range ps {
		fmt.Fprintf(&b, "- %s (id %s) · role: %s", p.Name, p.ID, p.Role)
		if p.Description != "" {
			b.WriteString(" · " + oneLine(p.Description, 160))
		}
		if p.URL != "" {
			b.WriteString(" · " + p.URL)
		}
		b.WriteByte('\n')
	}
	return Result{Text: strings.TrimRight(b.String(), "\n")}, nil
}

// ---- whats_waiting ----

type waitingArgs struct {
	ProjectID string `json:"project_id"`
	MineOnly  bool   `json:"mine_only"`
}

func whatsWaiting(ctx context.Context, d Deps, a work.Actor, args json.RawMessage) (Result, error) {
	in, err := decode[waitingArgs](args)
	if err != nil {
		return Result{}, err
	}
	f := work.Filter{ProjectID: in.ProjectID, States: []work.State{work.StateNeedsYou}, Limit: 200}
	if in.MineOnly {
		f.Owner = a.Login
	}
	items, err := d.Work.List(ctx, a, f)
	if err != nil {
		return Result{}, err
	}
	var groups []string
	byProject := map[string][]work.Item{}
	for _, it := range items {
		if it.State != work.StateNeedsYou {
			continue
		}
		p := projectName(it)
		if _, ok := byProject[p]; !ok {
			groups = append(groups, p)
		}
		byProject[p] = append(byProject[p], it)
	}
	if len(groups) == 0 {
		return Result{Text: "Nothing is waiting for a person."}, nil
	}
	sort.Strings(groups)
	var b strings.Builder
	total := 0
	for _, g := range groups {
		total += len(byProject[g])
	}
	fmt.Fprintf(&b, "%d item(s) waiting, in %d project(s).\n", total, len(groups))
	for _, g := range groups {
		fmt.Fprintf(&b, "\n%s (%d):\n", g, len(byProject[g]))
		for _, it := range byProject[g] {
			b.WriteString(line(it, false))
			b.WriteByte('\n')
		}
	}
	return Result{Text: strings.TrimRight(b.String(), "\n")}, nil
}
