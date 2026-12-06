package product

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/7ar-chat/harness/adapters/store/memstore"
	"github.com/7ar-chat/harness/adapters/store/teamstore"
	"github.com/7ar-chat/harness/ai/llm/llmtest"
	"github.com/7ar-chat/harness/app/product/mcpserver"
	"github.com/7ar-chat/harness/core/store"
)

// tmSup is a team rig with a bound supervisor, whose tools the tests call directly (the model-driven path is
// covered by supervisor_test.go). alice owns "api", bob is a member, carol a viewer, dave is outside.
type tmSup struct {
	*rig
	tm      *teamstore.Mem
	sv      *Supervisor
	project string
	skew    *atomic.Int64 // nanoseconds the store's clock runs behind
	ctx     context.Context
}

// tmSupModel plays the agents: the assistant (it has list_work) acknowledges; a session answers by what its
// users wrote: "block" never ends, "ask" asks a question, "exec" runs a command (which needs approval), "boom" fails.
func tmSupModel() *llmtest.Model {
	return llmtest.NewFunc(func(c llmtest.Call) llmtest.Turn {
		assistant := false
		for _, tl := range c.Tools {
			if toolName(tl) == "list_work" {
				assistant = true
			}
		}
		if len(c.Tools) == 0 {
			return llmtest.Turn{Chunks: llmtest.Text("A title")}
		}
		if assistant {
			return llmtest.Turn{Chunks: llmtest.Text("ack")}
		}
		if last := c.Messages[len(c.Messages)-1]; last.Role == "tool" {
			return llmtest.Turn{Chunks: llmtest.Text("done")}
		}
		said := ""
		for _, m := range c.Messages {
			if m.Role == "user" {
				said += m.Content + "\n"
			}
		}
		switch {
		case strings.Contains(said, "block"):
			return llmtest.Turn{Chunks: llmtest.Text("working"), Block: true}
		case strings.Contains(said, "ask"):
			return llmtest.Turn{Chunks: []*aiMsg{llmtest.Finish(llmtest.ToolCall(0, "q1", "ask_user", `{"question":"Which colour?"}`), "tool_calls")}}
		case strings.Contains(said, "exec"):
			return llmtest.Turn{Chunks: []*aiMsg{llmtest.Finish(llmtest.ToolCall(0, "e1", "execute_command", `{"command":"echo hi"}`), "tool_calls")}}
		case strings.Contains(said, "boom"):
			return llmtest.Turn{Err: errors.New("400 bad request")}
		}
		return llmtest.Turn{Chunks: llmtest.Text("done")}
	})
}

func newTmSup(t *testing.T) *tmSup { return newTmSupWith(t, Options{}, nil) }

// newTmSupWith is newTmSup with more product options (Team is set) and a hook on the supervisor before it is bound.
func newTmSupWith(t *testing.T, prod Options, pre func(*Supervisor)) *tmSup {
	t.Helper()
	tm := teamstore.NewMem()
	ctx := context.Background()
	for _, l := range []string{"alice", "bob", "carol", "dave"} {
		if _, err := tm.UpsertUser(ctx, store.User{Login: l, Name: strings.ToUpper(l[:1]) + l[1:], Email: l + "@x.io"}); err != nil {
			t.Fatal(err)
		}
	}
	skew := new(atomic.Int64)
	st := memstore.New()
	st.Now = func() time.Time { return time.Now().Add(-time.Duration(skew.Load())) }
	sv := NewSupervisor(tm)
	if pre != nil {
		pre(sv)
	}
	prod.Team = tm
	r := newRig(t, rigOpts{team: true, store: st, model: tmSupModel(), sup: sv, prod: prod})
	p := r.json("POST", "/api/projects", "alice", `{"name":"api"}`, 201)["id"].(string)
	r.json("PUT", "/api/projects/"+p+"/members/bob", "alice", `{"role":"member"}`, 204)
	r.json("PUT", "/api/projects/"+p+"/members/carol", "alice", `{"role":"viewer"}`, 204)
	return &tmSup{rig: r, tm: tm, sv: sv, project: p, skew: skew, ctx: ctx}
}

// thread creates a project thread as user.
func (r *tmSup) thread(user, title string) string {
	r.t.Helper()
	return r.json("POST", "/api/threads", user, `{"projectId":"`+r.project+`","title":`+jsonQuote(title)+`}`, 201)["id"].(string)
}

// run starts a run in thread as user and returns its id; interactive runs pause on risky tools.
func (r *tmSup) run(user, thread, msg string, interactive bool) string {
	r.t.Helper()
	body := `{"message":` + jsonQuote(msg) + `,"interactive":` + map[bool]string{true: "true", false: "false"}[interactive] + `}`
	return r.json("POST", "/api/threads/"+thread+"/runs", user, body, 202)["id"].(string)
}

// settle runs a message to the end of its stream.
func (r *tmSup) settle(user, thread, msg string, interactive bool) {
	r.t.Helper()
	finished(r.t, r.stream(r.run(user, thread, msg, interactive), user))
	r.waitIdle(thread, user)
}

func TestTmClipTruncatesByBytes(t *testing.T) {
	if clip("short", 10) != "short" || clip("exactly10!", 10) != "exactly10!" {
		t.Fatal("text within the limit must be returned as is")
	}
	if got := clip(strings.Repeat("a", 20), 5); got != "aaaaa…" {
		t.Fatalf("clip = %q", got)
	}
}

func TestTmSupervisorSettingsRoutes(t *testing.T) {
	r := newTmSup(t)
	ctx := context.Background()

	// defaults come from the supervisor; bad minutes fall back to them, valid ones are kept
	if got := r.json("GET", "/api/supervisor/settings", "bob", "", 200); got["watch"] != false || got["stuckMinutes"] != float64(10) {
		t.Fatalf("defaults = %v", got)
	}
	for body, want := range map[string]float64{
		`{"watch":true,"stuckMinutes":0}`:    10,
		`{"watch":true,"stuckMinutes":-5}`:   10,
		`{"watch":true,"stuckMinutes":1441}`: 10,
		`{"watch":true,"stuckMinutes":1440}`: 1440,
		`{"watch":false,"stuckMinutes":1}`:   1,
	} {
		if got := r.json("PUT", "/api/supervisor/settings", "bob", body, 200); got["stuckMinutes"] != want {
			t.Errorf("%s: stuckMinutes = %v, want %v", body, got["stuckMinutes"], want)
		}
	}
	r.json("PUT", "/api/supervisor/settings", "bob", `{`, 400)
	r.json("PUT", "/api/supervisor/settings", "bob", `{"watch":true,"stuckMinutes":7}`, 200)
	// stored per user, next to the user's other preferences
	if err := r.tm.SetUserPrefs(ctx, "carol", map[string]any{"theme": "dark"}); err != nil {
		t.Fatal(err)
	}
	r.json("PUT", "/api/supervisor/settings", "carol", `{"watch":true,"stuckMinutes":3}`, 200)
	prefs, _ := r.tm.UserPrefs(ctx, "carol")
	if prefs["theme"] != "dark" || prefs["supervisor"] == nil {
		t.Fatalf("carol's prefs = %v", prefs)
	}
	if got := r.json("GET", "/api/supervisor/settings", "bob", "", 200); got["watch"] != true || got["stuckMinutes"] != float64(7) {
		t.Fatalf("bob = %v", got)
	}
	if got := r.json("GET", "/api/supervisor/settings", "alice", "", 200); got["watch"] != false {
		t.Fatalf("alice inherited %v", got)
	}

	// the settings reader accepts ints (in-memory) as well as floats (JSON round trip) and ignores nonsense
	for name, tc := range map[string]struct {
		prefs map[string]any
		want  supervisorSettings
	}{
		"int":            {map[string]any{"supervisor": map[string]any{"watch": true, "stuckMinutes": 4}}, defSettings(true, 4)},
		"float":          {map[string]any{"supervisor": map[string]any{"watch": true, "stuckMinutes": float64(6)}}, defSettings(true, 6)},
		"zero minutes":   {map[string]any{"supervisor": map[string]any{"stuckMinutes": 0}}, defSettings(false, 10)},
		"wrong type":     {map[string]any{"supervisor": map[string]any{"watch": "yes", "stuckMinutes": "9"}}, defSettings(false, 10)},
		"not an object":  {map[string]any{"supervisor": "on"}, defSettings(false, 10)},
		"no preferences": {nil, defSettings(false, 10)},
	} {
		if err := r.tm.SetUserPrefs(ctx, "dave", tc.prefs); err != nil {
			t.Fatal(err)
		}
		if got := r.sv.settings(ctx, "dave"); got != tc.want {
			t.Errorf("%s: settings = %+v, want %+v", name, got, tc.want)
		}
	}
}

func TestTmSupervisorThreadIsRepairedAndRenamed(t *testing.T) {
	r := newTmSup(t)
	ctx := context.Background()
	id := supervisorThread(r.rig, "bob")

	// an assistant created under its former name is renamed on next use
	old := "Global agent"
	if _, err := r.h.Store.UpdateThread(ctx, "bob", id, store.ThreadPatch{Title: &old}); err != nil {
		t.Fatal(err)
	}
	if again := supervisorThread(r.rig, "bob"); again != id {
		t.Fatalf("thread changed: %s -> %s", id, again)
	}
	if got := r.json("GET", "/api/threads/"+id, "bob", "", 200)["title"]; got != assistantTitle {
		t.Fatalf("title = %v", got)
	}

	// if the thread itself vanished (the link survives), a fresh one is created and linked
	if _, err := r.h.Store.DeleteThread(ctx, "bob", id); err != nil {
		t.Fatal(err)
	}
	fresh := supervisorThread(r.rig, "bob")
	if fresh == id {
		t.Fatal("the assistant thread was not recreated")
	}
	if m, err := r.tm.SupervisorThread(ctx, "bob"); err != nil || m.ThreadID != fresh {
		t.Fatalf("link = %+v, %v", m, err)
	}
	if !r.sv.isSupervisorThread(ctx, fresh) || r.sv.isSupervisorThread(ctx, "unknown") || (&Supervisor{}).isSupervisorThread(ctx, fresh) {
		t.Fatal("isSupervisorThread")
	}
}

func TestTmSupervisorToolsAreOfferedOnSupervisorThreadsOnly(t *testing.T) {
	r := newTmSup(t)
	sup := supervisorThread(r.rig, "bob")
	plain := r.thread("bob", "plain")
	list := func(thread, login string) []string {
		tl, cleanup, err := r.sv.Tools().Tools(r.ctx, tmRunContext(thread, login))
		if err != nil {
			t.Fatal(err)
		}
		cleanup()
		var names []string
		for _, x := range tl {
			info, err := x.Info(r.ctx)
			if err != nil {
				t.Fatal(err)
			}
			names = append(names, info.Name)
		}
		return names
	}

	// exactly the MCP server's tools, in their order: one definition list for both
	got := list(sup, "bob")
	var want []string
	for _, tl := range mcpserver.Tools() {
		want = append(want, tl.Name)
	}
	if strings.Join(got, ",") != strings.Join(want, ",") || len(want) != 7 {
		t.Fatalf("supervisor tools = %v, want %v", got, want)
	}
	for _, old := range []string{"list_sessions", "read_session", "session_send", "session_approve", "session_answer", "session_cancel", "session_spawn"} {
		if strings.Contains(","+strings.Join(got, ",")+",", ","+old+",") {
			t.Fatalf("the session-only tool %s is still offered", old)
		}
	}
	if got := list(plain, "bob"); len(got) != 0 {
		t.Fatalf("an ordinary thread got %v", got)
	}
	if got := list(sup, "bob"); len(got) == 0 {
		t.Fatal("tools vanished")
	}
	if r.sv.Tools().Name() != "assistant" {
		t.Fatal("provider name")
	}
	// unbound: nothing, rather than a crash
	if tl, _, err := (&Supervisor{team: r.tm}).Tools().Tools(r.ctx, tmRunContext(sup, "bob")); err != nil || len(tl) != 0 {
		t.Fatalf("unbound supervisor offered %v, %v", tl, err)
	}
}

func TestTmAttentionEventsAndRecipients(t *testing.T) {
	for _, tc := range []struct {
		ev   FeedEvent
		what string
		ok   bool
	}{
		{FeedEvent{Type: "run.finished", Status: "waiting_approval"}, "waits for an approval", true},
		{FeedEvent{Type: "run.finished", Status: "waiting_input"}, "asks a question", true},
		{FeedEvent{Type: "run.finished", Status: "failed"}, "failed", true},
		{FeedEvent{Type: "run.finished", Status: "interrupted"}, "failed", true},
		{FeedEvent{Type: "run.finished", Status: "completed"}, "", false},
		{FeedEvent{Type: "run.finished", Status: "cancelled"}, "", false},
		{FeedEvent{Type: "run.started", Status: "failed"}, "", false},
		{FeedEvent{Type: "thread.created"}, "", false},
	} {
		what, ok := attentionEvent(tc.ev)
		if what != tc.what || ok != tc.ok {
			t.Errorf("attentionEvent(%s/%s) = %q, %v", tc.ev.Type, tc.ev.Status, what, ok)
		}
	}

	r := newTmSup(t)
	got := func(project, owner string) string {
		l := r.sv.recipients(r.ctx, project, owner)
		return strings.Join(l, ",")
	}
	if got("", "bob") != "bob" {
		t.Fatalf("personal = %q", got("", "bob"))
	}
	// a project's event goes to the members who can act (viewers cannot answer, so are not nagged)
	if g := got(r.project, "alice"); !strings.Contains(g, "alice") || !strings.Contains(g, "bob") || strings.Contains(g, "carol") {
		t.Fatalf("project recipients = %q", g)
	}
	if got("unknown-project", "alice") != "" {
		t.Fatalf("recipients of an unknown project = %q", got("unknown-project", "alice"))
	}
}

// watch turns the watcher on for the logins.
func (r *tmSup) watch(logins ...string) {
	r.t.Helper()
	for _, l := range logins {
		if err := r.tm.SetUserPrefs(r.ctx, l, map[string]any{"supervisor": map[string]any{"watch": true, "stuckMinutes": 1}}); err != nil {
			r.t.Fatal(err)
		}
	}
}

// defSettings are the default watcher settings with watch and stuckMinutes set.
func defSettings(watch bool, stuck int) supervisorSettings {
	return supervisorSettings{Watch: watch, StuckMinutes: stuck, Digest: digestImmediate, DigestHour: 9}
}

// pending renders the user's queued events as the assistant thread would read them.
func (r *tmSup) pending(login string) []string {
	r.sv.mu.Lock()
	defer r.sv.mu.Unlock()
	var out []string
	for _, e := range r.sv.pending[login] {
		out = append(out, renderLine(e, styleAssistant))
	}
	return out
}

func TestTmWatcherQueuesAttentionForWatchingMembersOnly(t *testing.T) {
	// Arrange: alice and carol (a viewer) watch; bob does not
	r := newTmSup(t)
	r.watch("alice", "carol")
	th := r.thread("bob", "Fix the build")

	// Act
	r.sv.onEvent(r.ctx, FeedEvent{Type: "run.finished", Status: "waiting_approval", ProjectID: r.project, ThreadID: th, owner: "bob"})
	r.sv.onEvent(r.ctx, FeedEvent{Type: "run.finished", Status: "completed", ProjectID: r.project, ThreadID: th, owner: "bob"}) // not attention
	r.sv.onEvent(r.ctx, FeedEvent{Type: "run.finished", Status: "failed", ProjectID: r.project, owner: "bob"})                  // no thread
	r.sv.onEvent(r.ctx, FeedEvent{Type: "run.finished", Status: "failed", ThreadID: supervisorThread(r.rig, "alice"), owner: "alice"})

	// Assert
	lines := r.pending("alice")
	if len(lines) != 1 || !strings.Contains(lines[0], `"Fix the build"`) || !strings.Contains(lines[0], th) || !strings.Contains(lines[0], "waits for an approval") {
		t.Fatalf("alice's attention = %v", lines)
	}
	if len(r.pending("bob")) != 0 {
		t.Fatalf("bob does not watch: %v", r.pending("bob"))
	}
	if len(r.pending("carol")) != 0 {
		t.Fatalf("a viewer cannot act on the session, so is not nagged: %v", r.pending("carol"))
	}
}

func TestTmWatcherFlushStartsOneBatchedRunPerUserAndHonoursTheCooldown(t *testing.T) {
	// Arrange
	r := newTmSup(t)
	r.watch("alice")
	t1, t2 := r.thread("bob", "First"), r.thread("bob", "Second")
	for _, th := range []string{t1, t2, t1} {
		r.sv.onEvent(r.ctx, FeedEvent{Type: "run.finished", Status: "failed", ProjectID: r.project, ThreadID: th, RunID: "r-" + th, owner: "bob"})
	}
	sup := supervisorThread(r.rig, "alice")

	// Act
	r.sv.flush(r.ctx)
	r.waitIdle(sup, "alice")

	// Assert: one run on alice's assistant thread, one line per distinct session, authored by the system
	msgs := r.json("GET", "/api/threads/"+sup, "alice", "", 200)["messages"].([]any)
	first := msgs[0].(map[string]any)
	content := first["content"].(string)
	if !strings.HasPrefix(content, "[watcher] These need attention:") || strings.Count(content, "\n- ") != 2 {
		t.Fatalf("watcher message = %q", content)
	}
	if a := first["author"].(map[string]any); a["kind"] != "system" || a["onBehalfOf"] != "alice" {
		t.Fatalf("author = %v", a)
	}
	if len(r.pending("alice")) != 0 {
		t.Fatalf("delivered lines still pending: %v", r.pending("alice"))
	}

	// New attention inside the cooldown waits for a later flush instead of starting another run
	r.sv.onEvent(r.ctx, FeedEvent{Type: "run.finished", Status: "failed", ProjectID: r.project, ThreadID: t1, RunID: "r-again", owner: "bob"})
	r.sv.flush(r.ctx)
	if len(r.pending("alice")) != 1 {
		t.Fatalf("cooldown: pending = %v", r.pending("alice"))
	}
	if n := len(r.json("GET", "/api/threads/"+sup, "alice", "", 200)["messages"].([]any)); n != len(msgs) {
		t.Fatalf("a second run started inside the cooldown: %d messages", n)
	}
	r.sv.Cooldown = 0
	r.sv.flush(r.ctx)
	r.waitIdle(sup, "alice")
	if len(r.pending("alice")) != 0 {
		t.Fatalf("pending after the cooldown = %v", r.pending("alice"))
	}
	if n := len(r.json("GET", "/api/threads/"+sup, "alice", "", 200)["messages"].([]any)); n <= len(msgs) {
		t.Fatalf("no new run after the cooldown: %d messages", n)
	}
	r.sv.flush(r.ctx) // nothing queued: nothing happens
}

func TestTmScanStuckReportsQuietRunsOnce(t *testing.T) {
	// Arrange: the store's clock runs two hours behind, so a running thread looks silent
	r := newTmSup(t)
	r.watch("alice")
	r.skew.Store(int64(2 * time.Hour))
	quiet := r.thread("alice", "Quiet one")
	run := r.run("alice", quiet, "block", false)
	r.skew.Store(0)
	fresh := r.thread("alice", "Fresh one")
	r.run("alice", fresh, "block", false)

	// Act
	r.sv.scanStuck(r.ctx)
	r.sv.scanStuck(r.ctx) // the same run is not reported twice

	// Assert
	lines := r.pending("alice")
	if len(lines) != 1 || !strings.Contains(lines[0], "Quiet one") || !strings.Contains(lines[0], "without activity for over 1 minutes") {
		t.Fatalf("stuck report = %v", lines)
	}
	if r.sv.stuck[quiet] != run {
		t.Fatalf("stuck map = %v", r.sv.stuck)
	}
	// users who do not watch are not scanned
	if len(r.pending("bob")) != 0 {
		t.Fatalf("bob = %v", r.pending("bob"))
	}
}

func TestTmScanStuckClaimsOnTheBusSoOneReplicaReports(t *testing.T) {
	// Arrange: two supervisors (replicas) sharing a bus and a store, both seeing the same quiet run
	bus := NewMemBus()
	r := newTmSup(t)
	r.watch("alice")
	r.skew.Store(int64(2 * time.Hour))
	quiet := r.thread("alice", "Quiet one")
	r.run("alice", quiet, "block", false)
	r.skew.Store(0)
	other := NewSupervisor(r.tm)
	other.s = r.sv.s
	r.sv.s.hub.bus = bus
	other.s = &server{Server: r.sv.s.Server, team: r.tm, hub: &hub{subs: map[*subscriber]struct{}{}, bus: bus}, sup: other}

	// Act
	r.sv.scanStuck(r.ctx)
	other.scanStuck(r.ctx)

	// Assert: exactly one of them queued it
	mine, theirs := r.pending("alice"), 0
	other.mu.Lock()
	theirs = len(other.pending["alice"])
	other.mu.Unlock()
	if len(mine)+theirs != 1 {
		t.Fatalf("replicas reported %d + %d times, want once", len(mine), theirs)
	}
	r.sv.s.hub.bus = nil
}

func TestTmWatchStopsWithItsContext(t *testing.T) {
	r := newTmSup(t)
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan struct{})

	go func() { r.sv.watch(ctx); close(done) }()
	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not stop")
	}
}

func TestTmWatchDeliversLocalFeedEventsAndIgnoresRemoteOnes(t *testing.T) {
	// Arrange
	r := newTmSup(t)
	r.watch("alice")
	th := r.thread("bob", "Broken")

	// Act: a remote event (from another replica) and a local one
	r.sv.s.hub.deliver(FeedEvent{Type: "run.finished", Status: "failed", ProjectID: r.project, ThreadID: th, owner: "bob", remote: true})
	r.sv.s.hub.publish(FeedEvent{Type: "run.finished", Status: "failed", ProjectID: r.project, ThreadID: th, owner: "bob"})

	// Assert: queued once, from the local one only
	deadline := time.After(5 * time.Second)
	for len(r.pending("alice")) == 0 {
		select {
		case <-deadline:
			t.Fatal("the watcher never queued the local event")
		case <-time.After(10 * time.Millisecond):
		}
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(r.pending("alice")); n != 1 {
		t.Fatalf("queued %d times: %v", n, r.pending("alice"))
	}
}
