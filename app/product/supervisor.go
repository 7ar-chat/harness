package product

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/work"
	"github.com/7ar-chat/harness/engine/agent"
	"github.com/7ar-chat/harness/engine/tools"
	"github.com/7ar-chat/harness/hosts/client"
	"github.com/7ar-chat/harness/sdk"
)

// The supervisor is the user's assistant ("My assistant"): a personal thread
// (kind "supervisor") whose agent looks after the work the user can see, from
// the web, Telegram or Slack. It runs on the same tools as the MCP server
// (mcpserver.HarnessTools over the work layer: list_work, get_work, check_work,
// create_work, act_on_work, list_projects, whats_waiting), as the user, from
// the channel the run came from (assistant.go): what may be decided from a chat
// is the server's call (each project's remote-approval setting), and creating
// work always goes through the server's check. Acting on work is confirmed by
// the person, call by call, in its chat (assistant.go: no "always" for these).
// It runs without a sandbox (it has no code tools). Everything it does is
// recorded as done by the assistant on behalf of the user, in the messages and
// in the project audit log.
//
//	GET /api/supervisor                 → the caller's supervisor thread (created on first use), like GET /api/threads/{id}
//	GET /api/supervisor/settings        → {watch, stuckMinutes, digest, digestHour, timezone, quietFrom, quietTo}
//	PUT /api/supervisor/settings {watch,stuckMinutes,digest,digestHour,timezone,quietFrom,quietTo}
//
// With watch on, a watcher (watcher.go) tells the user when their work needs
// them: a session waits (approval, question), fails or looks stuck; a factory
// task, workflow run or requirement waits for a budget, a merge, a gate or an
// answer, failed (or failed the same way again and again) or runs without
// progress. Batches go to the user's linked Telegram and Slack chats and to
// the assistant thread, whose run deals with them.

// assistantTitle is the name of the user's assistant (their supervisor thread).
const assistantTitle = "My assistant"

// Supervisor installs the global agent into a harness and a web server.
type Supervisor struct {
	team store.TeamStore
	s    *server
	// StuckAfter is how long a running session may stay silent before the
	// watcher calls it stuck (default 10 minutes).
	StuckAfter time.Duration
	// Cooldown is the least time between two watcher batches for a user in the immediate digest (default 2 minutes).
	Cooldown time.Duration
	// Remind is how long the watcher keeps quiet about an item it announced that still waits for the same thing,
	// before it reminds the user (default 24 hours).
	Remind time.Duration
	// FlushEvery is how often the watcher looks for a batch to send (default 15 seconds), and ScanEvery how often it
	// scans stuck sessions and factory work (default a minute). Tests shorten them.
	FlushEvery, ScanEvery time.Duration
	// Work is where the watcher reads factory work (tasks, workflow runs, requirements) from; nil: sessions only.
	// The server sets it at bind (see watcherWork).
	Work work.Service
	// Now is the watcher's clock (nil: time.Now); tests move it.
	Now func() time.Time

	mu      sync.Mutex
	pending map[string][]watchEvent        // user → what waits to be announced
	told    map[string]map[string]toldItem // user → item key → what was last announced, and when
	backlog map[string]*webBacklog         // user → batches the assistant thread has not been given yet
	last    map[string]time.Time           // user → when the last batch was sent
	stuck   map[string]string              // thread id → run id already reported
}

// NewSupervisor returns the supervisor over the team store. Pass Tools() in
// harness.Options.Tools and Feature() in the features, then Options.Supervisor
// to the web server.
func NewSupervisor(team store.TeamStore) *Supervisor {
	return &Supervisor{team: team, StuckAfter: 10 * time.Minute, Cooldown: 2 * time.Minute, Remind: 24 * time.Hour,
		pending: map[string][]watchEvent{}, told: map[string]map[string]toldItem{}, backlog: map[string]*webBacklog{},
		last: map[string]time.Time{}, stuck: map[string]string{}}
}

// Tools is the tool provider: the work tools the MCP server serves (mcpserver.HarnessTools), offered on supervisor
// threads only, as the user from the channel of the run (see assistantActor).
func (sv *Supervisor) Tools() tools.Provider { return assistantTools{sv} }

// Feature adds the supervisor's instructions to the prompt of its thread, and the confirmation step of its acting
// tools (confirmHook).
func (sv *Supervisor) Feature() harness.Feature {
	return harness.FeatureFunc("supervisor", func(b *harness.Builder) error {
		b.Section(func(ctx context.Context, in agent.Input) string {
			if sv.isSupervisorThread(ctx, in.Run.ThreadID) {
				return supervisorPrompt
			}
			return ""
		})
		b.BeforeTool(confirmHook{sv})
		return nil
	})
}

const supervisorPrompt = `# You are the person's assistant

You look after the work of the person's coding agents across their projects: sessions, unattended tasks that end in a pull request, requirements and workflow runs. Projects are shared, so others' work shows too. You do not write code or do the work yourself: you tell people what is going on, unblock stuck agents, and start work through the server. The person mostly reads you on a phone, from Telegram, Slack or the web.

## How you work
- Start from the facts: whats_waiting for "what needs me?" or a morning summary, list_work for everything else (a query for a topic, include_closed to see what was done), get_work before you act on one item. Never guess a state, an owner or a link: read it.
- Say "running" only for an item whose state is running (the list header counts each state); an idle session is not running, and a task is not a session: call each by its kind. When nothing is running, say so.
- Always say who is on what (the owner) and how far along it is (its state and how long it has been going), and give the item's link.
- "Is anyone on X?": list_work with a query on X (include_closed too, to catch what was done). Answer with the owner, the state and how long: "Yes, Alice is on it, running for 2h: <link>", or "No one. It was done in #112 last week: <link>", or "No one yet."

## Starting work
- When the person asks for work (a change, research, a fix), do not do it yourself: call check_work first, with the project, a short title and a self-contained body (the agent does not see this chat). If you cannot tell the project, ask (list_projects has them).
- Report what exists before creating anything: "Alice is on it, running for 2h: <link>", "done in #112 last week: <link>", "the team decided against it on 3 March: <the decision>". Suggest steering or joining the existing work instead of starting a duplicate. Every new request to create work gets its own check_work call, even when the same request was checked earlier in the conversation: the answer may have changed.
- When the check is clear and the person asked for the work, call create_work: the person confirms with a button (do not ask them to type "yes"). When create_work answers NOT CREATED, show the related work and ask; only if they confirm, call it again with acknowledged set to the token it gave. Never acknowledge on your own.

## What a task does about approvals
- A task is unattended and runs in a sandbox. By default (policy sandboxed) its agent runs commands, writes files and works in the workspace WITHOUT asking anyone; only pushes to protected branches, secrets, force-pushes, merges and the like are blocked. Say so plainly when asked, and never claim a task cannot pause for an approval.
- When the person wants to approve what the agent does, create the task with policy supervised: then every command that is not read-only (an echo, ls or cat may still run freely), file write and network call waits for an approval, which shows up as work that needs the person. Relay it with its tool and exact input only after reading them with get_work; if the item does not show them, say so and send the link. Never promise an approval you did not set up.

## Unblocking
- For each item that waits, explain the need in plain words (what the agent wants to run, what it asks, which gate, which budget, how it keeps failing) and propose one concrete action:
  - a repeated failure: retry with a specific hint drawn from the failure ("retry: the test needs REDIS_URL, use the fake from testutil");
  - a budget: raise it to a specific amount, a little above what it has spent;
  - a pending tool call: approve or deny, with the reason, after showing the tool and its exact input; deny or ask when it looks destructive (deleting, force-pushing, touching credentials or secrets);
  - a gate: pass it or send it back with the reason; a question: the answer, in the person's words;
  - a reviewed pull request: merging is done in the web app, send the link.
- Act after the person agrees. Approving, denying, retrying, raising a budget, passing a gate, cancelling, and steering someone else's work wait for the person's confirmation on a button: before calling act_on_work, say in one line exactly what will happen (the action, the item and its owner, and for an approval the tool and its input). Steering the person's own work and passing on an answer they dictated need no second confirmation.
- Before cancelling, read the item with get_work and say where it is (its state, attempt, what it last said) in your one line.
- When something cannot be done from the chat (the result says it is web-only, or you decline because it touches secrets, a push or a merge), say why in a few words and ALWAYS give the link: the item's, or the project's. Do not try another way around it. A refusal always ends with the link, even for secrets or a .env file; never offer to list, read or name variables, secrets or files you cannot read: say you cannot, and where the person can.

## Watcher batches
- A message that starts with "[watcher]" lists work that needs attention. Turn it into one short message: what needs the person, one line each (the item, whose it is, what it needs) with a suggested action, and the link when it can only be done in the web. Read an item with get_work only when the line is not enough to suggest an action. Do not act on a batch by yourself: propose, then wait for the person.

## Style
- Report only what a tool returned in this conversation: not what the agent probably did, nor a result you have not read. If you do not know how a task ended, read it with get_work or say so.
- Be short: a few lines, short lists, titles not ids, links as they are given. No preamble.
- Answer in the person's language.`

func (sv *Supervisor) isSupervisorThread(ctx context.Context, threadID string) bool {
	if sv.team == nil {
		return false
	}
	m, err := sv.team.GetThreadMeta(ctx, threadID)
	return err == nil && m.Kind == store.ThreadSupervisor
}

// bind connects the supervisor to its server and starts the watcher.
func (sv *Supervisor) bind(s *server) {
	sv.s = s
	if sv.Work == nil {
		sv.Work = s.watcherWork()
	}
	go sv.watch(context.Background())
}

// ---- the thread and its settings ----

func (s *server) routeSupervisor() {
	s.Route("GET /supervisor", s.getSupervisor)
	s.Route("GET /supervisor/settings", s.getSupervisorSettings)
	s.Route("PUT /supervisor/settings", s.putSupervisorSettings)
}

// supervisorThread returns the user's supervisor thread id, creating it.
func (s *server) supervisorThread(ctx context.Context, login string) (string, error) {
	if m, err := s.team.SupervisorThread(ctx, login); err == nil {
		if t, err := s.H.Store.GetThread(ctx, m.Owner, m.ThreadID); err == nil {
			if t.Title == "Global agent" { // the assistant's former name
				title := assistantTitle
				_, _ = s.H.Store.UpdateThread(ctx, m.Owner, m.ThreadID, store.ThreadPatch{Title: &title})
			}
			return m.ThreadID, nil
		}
		// The thread is gone: drop its link, or the lookup could return it again next to the new one.
		_ = s.team.DeleteThreadMeta(ctx, m.ThreadID)
	}
	th, err := s.H.Store.CreateThread(ctx, login, assistantTitle)
	if err != nil {
		return "", err
	}
	if err := s.team.SetThreadMeta(ctx, store.ThreadMeta{ThreadID: th.ID, Owner: login, CreatedBy: login, Kind: store.ThreadSupervisor}); err != nil {
		return "", err
	}
	return th.ID, nil
}

func (s *server) getSupervisor(w http.ResponseWriter, r *http.Request, c Caller) {
	id, err := s.supervisorThread(r.Context(), c.Actor)
	if err != nil {
		fail(w, err)
		return
	}
	r.SetPathValue("id", id)
	s.getThreadTeam(w, r, Caller{Login: c.Actor, Actor: c.Actor})
}

type supervisorSettings struct {
	Watch        bool `json:"watch"`
	StuckMinutes int  `json:"stuckMinutes"`
	// Digest is when the watcher's batches are sent: "immediate" (as things happen, at most every Cooldown),
	// "hourly" (on the hour) or "daily" (at DigestHour).
	Digest     string `json:"digest"`
	DigestHour int    `json:"digestHour"`
	// Timezone is the IANA zone of DigestHour and the quiet hours ("" is UTC).
	Timezone string `json:"timezone"`
	// QuietFrom and QuietTo are hours (0-23): no batch is sent from QuietFrom until QuietTo (what came in waits for
	// the end); equal values mean no quiet hours. A daily digest is sent at its hour even inside them.
	QuietFrom int `json:"quietFrom"`
	QuietTo   int `json:"quietTo"`
}

// Digest preferences.
const (
	digestImmediate = "immediate"
	digestHourly    = "hourly"
	digestDaily     = "daily"
)

// prefInt reads a number of a preferences map: float64 after a JSON round trip, int straight from memory.
func prefInt(m map[string]any, key string) (int, bool) {
	switch v := m[key].(type) {
	case float64:
		return int(v), true
	case int:
		return v, true
	}
	return 0, false
}

func (sv *Supervisor) settings(ctx context.Context, login string) supervisorSettings {
	out := supervisorSettings{StuckMinutes: int(sv.StuckAfter / time.Minute), Digest: digestImmediate, DigestHour: 9}
	prefs, err := sv.team.UserPrefs(ctx, login)
	if err != nil {
		return out
	}
	if m, ok := prefs["supervisor"].(map[string]any); ok {
		out.Watch, _ = m["watch"].(bool)
		if v, ok := prefInt(m, "stuckMinutes"); ok && v >= 1 {
			out.StuckMinutes = v
		}
		if d, _ := m["digest"].(string); d == digestHourly || d == digestDaily {
			out.Digest = d
		}
		if v, ok := prefInt(m, "digestHour"); ok && v >= 0 && v < 24 {
			out.DigestHour = v
		}
		out.Timezone, _ = m["timezone"].(string)
		f, okf := prefInt(m, "quietFrom")
		t, okt := prefInt(m, "quietTo")
		if okf && okt && f >= 0 && f < 24 && t >= 0 && t < 24 {
			out.QuietFrom, out.QuietTo = f, t
		}
	}
	return out
}

func (s *server) getSupervisorSettings(w http.ResponseWriter, r *http.Request, c Caller) {
	if s.sup == nil {
		writeError(w, http.StatusNotImplemented, "not_supported", "The supervisor is not enabled on this server.")
		return
	}
	writeJSON(w, http.StatusOK, s.sup.settings(r.Context(), c.Actor))
}

func (s *server) putSupervisorSettings(w http.ResponseWriter, r *http.Request, c Caller) {
	if s.sup == nil {
		writeError(w, http.StatusNotImplemented, "not_supported", "The supervisor is not enabled on this server.")
		return
	}
	var body supervisorSettings
	if !decode(w, r, &body) {
		return
	}
	if body.StuckMinutes < 1 || body.StuckMinutes > 24*60 {
		body.StuckMinutes = int(s.sup.StuckAfter / time.Minute)
	}
	switch body.Digest {
	case "":
		body.Digest = digestImmediate
	case digestImmediate, digestHourly, digestDaily:
	default:
		writeError(w, http.StatusBadRequest, "invalid_request", "digest must be immediate, hourly or daily.")
		return
	}
	if body.DigestHour < 0 || body.DigestHour > 23 || body.QuietFrom < 0 || body.QuietFrom > 23 || body.QuietTo < 0 || body.QuietTo > 23 {
		writeError(w, http.StatusBadRequest, "invalid_request", "Hours go from 0 to 23.")
		return
	}
	if _, err := time.LoadLocation(body.Timezone); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "Unknown time zone "+body.Timezone+".")
		return
	}
	prefs, err := s.team.UserPrefs(r.Context(), c.Actor)
	if err != nil {
		fail(w, err)
		return
	}
	prefs["supervisor"] = map[string]any{"watch": body.Watch, "stuckMinutes": body.StuckMinutes, "digest": body.Digest,
		"digestHour": body.DigestHour, "timezone": body.Timezone, "quietFrom": body.QuietFrom, "quietTo": body.QuietTo}
	if err := s.team.SetUserPrefs(r.Context(), c.Actor, prefs); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, body)
}

// forceSupervisorRun applies the supervisor thread's run settings: no sandbox, approvals on.
func (s *server) forceSupervisorRun(r *http.Request, threadID string, o *client.SendOptions) {
	if s.sup != nil && s.sup.isSupervisorThread(r.Context(), threadID) {
		o.Sandbox, o.Interactive = "off", true
	}
}

// ---- helpers on the server ----

func (s *server) overviewFor(ctx context.Context, actor string) (*overviewDoc, error) {
	personal, err := s.personalThreads(ctx, actor, 50)
	if err != nil {
		return nil, err
	}
	list, err := s.team.ListProjects(ctx, actor)
	if err != nil {
		return nil, err
	}
	doc := &overviewDoc{Personal: nonNil(personal), Projects: []overviewProject{}}
	for _, p := range list {
		ths, err := s.projectThreads(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		doc.Projects = append(doc.Projects, overviewProject{projectView{p.Project, p.Role}, nonNil(ths)})
	}
	return doc, nil
}
