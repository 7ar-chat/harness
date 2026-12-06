// Package work is the one model of "an agent works on something" that every surface shares: the web, the MCP server,
// the assistant (in the web, Telegram or Slack) and the triggers. A session, a factory task, a requirement and a workflow
// run are all Items with one normalised State, so a person (or the assistant) can ask "what needs me", "is anyone on it",
// "was it already done" without knowing which machinery runs it.
//
// The Service is the only way the MCP server and the assistant read or change work. Creating work always goes through
// Check first: duplicates, work already done and decisions against it are found on the server, for every entry point,
// not left to a prompt.
package work

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Kind is what machinery carries an item.
type Kind string

const (
	KindSession     Kind = "session"     // a conversation with an agent (store thread)
	KindTask        Kind = "task"        // an unattended factory task that ends in a pull request
	KindRequirement Kind = "requirement" // a goal that groups tasks and sessions
	KindRun         Kind = "run"         // a workflow run
)

// State is the one lifecycle every kind maps onto.
type State string

const (
	StateQueued    State = "queued"    // waiting to start (pending, ready, queued)
	StateRunning   State = "running"   // an agent is working
	StateNeedsYou  State = "needs_you" // waits for a person: an approval, an answer, a gate, a merge, a budget, a repeated failure
	StateInReview  State = "in_review" // a pull request is open and CI or the reviewer is judging it
	StateIdle      State = "idle"      // a session with nothing running and nothing asked
	StateDone      State = "done"
	StateFailed    State = "failed"
	StateCancelled State = "cancelled"
)

// Open reports whether work can still happen on an item in s.
func (s State) Open() bool { return s != StateDone && s != StateFailed && s != StateCancelled }

// NeedKind says what an item in StateNeedsYou waits for.
type NeedKind string

const (
	NeedApproval        NeedKind = "approval"         // a tool call waits to be approved or denied
	NeedAnswer          NeedKind = "answer"           // the agent asked a question
	NeedGate            NeedKind = "gate"             // a workflow gate waits for a yes or no
	NeedMerge           NeedKind = "merge"            // a reviewed pull request waits for a human to merge it
	NeedBudget          NeedKind = "budget"           // the task reached its spending cap
	NeedRepeatedFailure NeedKind = "repeated_failure" // the task failed the same way several times
	NeedBlocked         NeedKind = "blocked"          // blocked for another reason (see Reason)
)

// Need is what an item waits for, with enough detail to decide without opening the web.
type Need struct {
	Kind   NeedKind `json:"kind"`
	Reason string   `json:"reason,omitempty"`
	// Tool and Input describe a pending approval.
	Tool  string `json:"tool,omitempty"`
	Input string `json:"input,omitempty"`
	// Question is the agent's question for NeedAnswer.
	Question string `json:"question,omitempty"`
	// Remote reports whether this need may be answered from a chat (MCP, Telegram, Slack) under the project's
	// remote-approval setting; when false, RemoteWhy says why and the person must use the web (Item.URL).
	Remote    bool   `json:"remote"`
	RemoteWhy string `json:"remoteWhy,omitempty"`
}

// PR is the pull request an item produced.
type PR struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	State  string `json:"state"` // open, closed, merged
}

// Item is one piece of work, whatever carries it.
type Item struct {
	Kind        Kind   `json:"kind"`
	ID          string `json:"id"`
	ProjectID   string `json:"projectId,omitempty"` // empty: personal
	ProjectName string `json:"projectName,omitempty"`
	Title       string `json:"title"`
	// Owner is who started it ("who's on it"); Via is where it was started from (web, mcp, assistant, telegram, slack,
	// trigger, intake, workflow).
	Owner    string `json:"owner"`
	Via      string `json:"via,omitempty"`
	State    State  `json:"state"`
	RawState string `json:"rawState"` // the carrier's own state, for the detail view
	Need     *Need  `json:"need,omitempty"`
	PR       *PR    `json:"pr,omitempty"`
	// ParentID links a task or session to its requirement (or a task to its parent task).
	ParentID string `json:"parentId,omitempty"`
	// Summary is one line on where it stands: the last report, the blocked reason, the error.
	Summary string `json:"summary,omitempty"`
	// Progress is where a task is in its attempts, for a person deciding whether to stop it: "attempt 2 of 3".
	Progress string `json:"progress,omitempty"`
	// URL is the item's page in the web app (absolute when the server knows its public address).
	URL       string    `json:"url"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Ref names one item.
type Ref struct {
	Kind Kind   `json:"kind"`
	ID   string `json:"id"`
}

// Filter selects items. The zero Filter lists the open items the actor can see.
type Filter struct {
	ProjectID string  `json:"projectId,omitempty"`
	Kinds     []Kind  `json:"kinds,omitempty"`
	States    []State `json:"states,omitempty"`
	Owner     string  `json:"owner,omitempty"`
	// Query matches title, summary and spec (words; by meaning when the server has an embedder).
	Query string `json:"query,omitempty"`
	// IncludeClosed adds done, failed and cancelled items (needed for "was it already done").
	IncludeClosed bool `json:"includeClosed,omitempty"`
	Limit         int  `json:"limit,omitempty"` // default 50, max 200
}

// Detail is an item with what a person needs to act on it from a chat.
type Detail struct {
	Item
	Spec string `json:"spec,omitempty"` // what was asked
	// Recent is the latest activity, newest last: messages, tool calls, state changes, in plain lines.
	Recent []string `json:"recent,omitempty"`
	// Children are the items under a requirement (or a task's sub-tasks).
	Children []Item `json:"children,omitempty"`
	// Actions are the actions the actor may take now, from where they are (a chat or the web).
	Actions []ActionKind `json:"actions"`
}

// Draft is work someone wants to start.
type Draft struct {
	ProjectID string `json:"projectId"` // required: shared work lives in a project
	Kind      Kind   `json:"kind"`      // KindTask (default), KindSession or KindRequirement
	Title     string `json:"title"`
	Body      string `json:"body"` // the spec: what to do, in the words the agent will read
	Role      string `json:"role,omitempty"`
	ParentID  string `json:"parentId,omitempty"` // a requirement
	// Policy is a task's autonomy policy: "supervised" (every command, write and network call asks a person, who
	// approves it in the web app or from a chat the project allows) or "sandboxed" (free inside the sandbox). Empty is
	// the server's default (sandboxed, in which nothing inside the workspace asks).
	Policy string `json:"policy,omitempty"`
	// Acknowledged carries the CheckResult.Token the person saw: creating goes ahead despite the related work it listed.
	Acknowledged string `json:"acknowledged,omitempty"`
}

// Relation is how existing work relates to a draft.
type Relation string

const (
	RelationInProgress     Relation = "in_progress"     // someone is already on it (an open item)
	RelationDone           Relation = "done"            // it was done (a done item, a merged pull request)
	RelationDecidedAgainst Relation = "decided_against" // project memory holds a decision against it
	RelationSimilar        Relation = "similar"         // related, not the same
)

// Related is one piece of existing work or knowledge a draft touches.
type Related struct {
	Relation Relation `json:"relation"`
	Score    float64  `json:"score"` // 0..1, how sure the match is
	// Why is one line for the person: "Alice's task, running for 2h", "merged in #112 last week", "decided on 3 March: …".
	Why  string `json:"why"`
	Item *Item  `json:"item,omitempty"` // for in_progress, done, similar
	// Memory is the decision or fact for decided_against (and similar memory hits).
	Memory *MemoryRef `json:"memory,omitempty"`
}

// MemoryRef points at a project memory entry.
type MemoryRef struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// Verdict sums up a check.
type Verdict string

const (
	VerdictClear          Verdict = "clear"           // nothing related enough to stop
	VerdictDuplicate      Verdict = "duplicate"       // in progress elsewhere
	VerdictAlreadyDone    Verdict = "already_done"    // done before
	VerdictDecidedAgainst Verdict = "decided_against" // the team decided against it
	VerdictRelated        Verdict = "related"         // related work worth a look, not blocking
)

// CheckResult is what the server found before creating a draft.
type CheckResult struct {
	Verdict Verdict   `json:"verdict"`
	Related []Related `json:"related"`
	// Token acknowledges this result: pass it as Draft.Acknowledged to create anyway. It binds the draft's project and
	// text, so it cannot acknowledge a different draft.
	Token string `json:"token,omitempty"`
}

// Blocking reports whether creating needs the person's acknowledgement.
func (c CheckResult) Blocking() bool {
	return c.Verdict == VerdictDuplicate || c.Verdict == VerdictAlreadyDone || c.Verdict == VerdictDecidedAgainst
}

// RelatedError is returned by Create when the check is blocking and the draft does not acknowledge it.
type RelatedError struct{ Result CheckResult }

func (e *RelatedError) Error() string {
	return fmt.Sprintf("related work found (%s): acknowledge it to create anyway", e.Result.Verdict)
}

// ActionKind is something a person can do to an item.
type ActionKind string

const (
	ActApprove     ActionKind = "approve"      // a pending tool call (Always: for the rest of the run)
	ActDeny        ActionKind = "deny"         // a pending tool call
	ActAnswer      ActionKind = "answer"       // the agent's question (Text)
	ActSteer       ActionKind = "steer"        // a message to a running or idle item (Text)
	ActRetry       ActionKind = "retry"        // resume a blocked or failed task, with Text as the hint
	ActRaiseBudget ActionKind = "raise_budget" // resume a task blocked on budget with Budget
	ActGateApprove ActionKind = "gate_approve" // a workflow gate
	ActGateReject  ActionKind = "gate_reject"  // a workflow gate: send back with Text
	ActMerge       ActionKind = "merge"        // a reviewed pull request
	ActCancel      ActionKind = "cancel"
)

// Action is one act on an item.
type Action struct {
	Kind   ActionKind `json:"kind"`
	Text   string     `json:"text,omitempty"`
	Always bool       `json:"always,omitempty"`
	Budget *Budget    `json:"budget,omitempty"`
}

// Budget is a task's new cap.
type Budget struct {
	MaxUSD    float64 `json:"maxUsd,omitempty"`
	MaxTokens int64   `json:"maxTokens,omitempty"`
}

// Channel is where a request comes from. Every channel but ChannelWeb is remote: the person may not see the diff, the
// command or the pull request, so remote actions are limited by the project's RemoteApprovals.
type Channel string

const (
	ChannelWeb       Channel = "web"
	ChannelMCP       Channel = "mcp"
	ChannelAssistant Channel = "assistant" // the assistant in the web app: still a chat, still remote
	ChannelTelegram  Channel = "telegram"
	ChannelSlack     Channel = "slack"
	ChannelTrigger   Channel = "trigger"
	ChannelIntake    Channel = "intake"
)

// Remote reports whether c is a chat-like channel.
func (c Channel) Remote() bool { return c != ChannelWeb && c != "" }

// Actor is who acts, and from where.
type Actor struct {
	Login   string  `json:"login"`
	Channel Channel `json:"channel"`
	// OnBehalfOf is set when the assistant acts for Login (recorded in the audit and the message author).
	Assistant bool `json:"assistant,omitempty"`
}

// RemoteApprovals is a project's setting for actions taken from a chat.
type RemoteApprovals string

const (
	// RemoteNone: from a chat you can read, create work, steer, answer, deny and cancel; every approval, gate, merge and budget goes to the web.
	RemoteNone RemoteApprovals = "none"
	// RemoteSafe (default): from a chat you may approve what the project's policy classifies as safe (reads, workspace
	// writes, commands inside the workspace), answer questions, pass gates, retry and cancel. Never from a chat: "always"
	// approvals, merges, raising a budget, a tool call that touches protected paths, secrets, pushes or anything destructive.
	RemoteSafe RemoteApprovals = "safe"
	// RemoteAll: everything but "always" approvals and merges, which stay web-only in every setting.
	RemoteAll RemoteApprovals = "all"
)

// Gatekeeper decides whether an action may be taken from a remote channel. The Service calls it for every Act whose
// Actor.Channel is remote; a nil Gatekeeper denies every remote approval, gate, merge and budget action.
type Gatekeeper interface {
	AllowRemote(ctx context.Context, actor Actor, item Detail, action Action) error
}

// ErrWebOnly wraps a refusal from the Gatekeeper: the person must act in the web app (Detail.URL).
var ErrWebOnly = errors.New("this action must be taken in the web app")

// Errors the Service returns. The HTTP and MCP layers map them to 404, 403 and 400.
var (
	ErrNotFound  = errors.New("no such work item")
	ErrForbidden = errors.New("not allowed")
	ErrInvalid   = errors.New("invalid request")
)

// Service is the work API every surface uses. Every method checks that the actor can see (or change) the item, exactly
// as the web layer does for projects: a non-member gets ErrNotFound, a viewer acting gets ErrForbidden.
type Service interface {
	// List returns the items the actor can see that match f, needs-you first, then most recently updated.
	List(ctx context.Context, actor Actor, f Filter) ([]Item, error)
	// Get returns one item with what is needed to act on it from where the actor is.
	Get(ctx context.Context, actor Actor, ref Ref) (Detail, error)
	// Check looks for work in progress, work done and decisions against a draft, in the draft's project.
	Check(ctx context.Context, actor Actor, d Draft) (CheckResult, error)
	// Create checks the draft and creates it, unless the check is blocking and d.Acknowledged does not carry its token:
	// then it returns a *RelatedError and creates nothing.
	Create(ctx context.Context, actor Actor, d Draft) (Item, error)
	// Act takes one action on an item. From a remote channel it first asks the Gatekeeper.
	Act(ctx context.Context, actor Actor, ref Ref, a Action) (Item, error)
}
