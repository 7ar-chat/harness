package product

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/work"
)

// fakeWork is a work.Service whose List answers each user with the items the test set.
type fakeWork struct {
	mu      sync.Mutex
	items   map[string][]work.Item
	filters []work.Filter
}

func (f *fakeWork) set(login string, items ...work.Item) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.items == nil {
		f.items = map[string][]work.Item{}
	}
	f.items[login] = items
}

func (f *fakeWork) List(_ context.Context, a work.Actor, fl work.Filter) ([]work.Item, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.filters = append(f.filters, fl)
	if a.Login == "broken" {
		return nil, errors.New("down")
	}
	return append([]work.Item(nil), f.items[a.Login]...), nil
}

func (f *fakeWork) Get(context.Context, work.Actor, work.Ref) (work.Detail, error) {
	return work.Detail{}, work.ErrNotFound
}
func (f *fakeWork) Check(context.Context, work.Actor, work.Draft) (work.CheckResult, error) {
	return work.CheckResult{}, work.ErrInvalid
}
func (f *fakeWork) Create(context.Context, work.Actor, work.Draft) (work.Item, error) {
	return work.Item{}, work.ErrInvalid
}
func (f *fakeWork) Act(context.Context, work.Actor, work.Ref, work.Action) (work.Item, error) {
	return work.Item{}, work.ErrInvalid
}

// clock is a fake clock the watcher reads.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) set(t time.Time) { c.mu.Lock(); defer c.mu.Unlock(); c.t = t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// watchRig is a tmSup whose watcher reads a fake work service on a fake clock.
func watchRig(t *testing.T) (*tmSup, *fakeWork, *clock) { return watchRigWith(t, Options{}) }

func watchRigWith(t *testing.T, prod Options) (*tmSup, *fakeWork, *clock) {
	fw := &fakeWork{}
	c := &clock{t: time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)}
	r := newTmSupWith(t, prod, func(sv *Supervisor) { sv.Work, sv.Now = fw, c.now })
	return r, fw, c
}

func task(id, project, title, owner string, state work.State, need *work.Need, updated time.Time) work.Item {
	return work.Item{Kind: work.KindTask, ID: id, ProjectID: project, ProjectName: "api", Title: title, Owner: owner, State: state, Need: need,
		URL: "/#/p/" + project + "?task=" + id, UpdatedAt: updated}
}

func TestWatcherFactorySources(t *testing.T) {
	// Arrange: alice watches (stuck after 1 minute); she owns "api" and is only a viewer of bob's "web"
	r, fw, c := watchRig(t)
	r.watch("alice")
	web := r.json("POST", "/api/projects", "bob", `{"name":"web"}`, 201)["id"].(string)
	r.json("PUT", "/api/projects/"+web+"/members/alice", "bob", `{"role":"viewer"}`, 204)
	now := c.now()
	pr := task("t3", r.project, "Fix login", "bob", work.StateNeedsYou, &work.Need{Kind: work.NeedMerge, RemoteWhy: "merges are web-only"}, now)
	pr.PR = &work.PR{Number: 12, URL: "https://github.com/acme/api/pull/12"}
	gate := work.Item{Kind: work.KindRun, ID: "r1", ProjectID: r.project, Title: "Release", Owner: "alice", State: work.StateNeedsYou,
		Need: &work.Need{Kind: work.NeedGate, Reason: "approve the deploy", Remote: true}, UpdatedAt: now}
	fw.set("alice",
		task("t1", r.project, "Raise cap", "bob", work.StateNeedsYou, &work.Need{Kind: work.NeedBudget, Reason: "$5.00 spent", RemoteWhy: "raising a budget is web-only"}, now),
		task("t2", r.project, "Flaky", "bob", work.StateNeedsYou, &work.Need{Kind: work.NeedRepeatedFailure, Reason: "go test timed out", Remote: true}, now),
		pr, gate,
		task("t4", r.project, "Slow", "alice", work.StateRunning, nil, now.Add(-2*time.Hour)),
		task("t5", r.project, "Busy", "alice", work.StateRunning, nil, now.Add(-10*time.Second)),
		task("t6", r.project, "Broke", "alice", work.StateFailed, nil, now.Add(-time.Hour)),
		task("t7", r.project, "Broke long ago", "alice", work.StateFailed, nil, now.Add(-72*time.Hour)),
		work.Item{Kind: work.KindSession, ID: "s1", ProjectID: r.project, Title: "A chat", State: work.StateNeedsYou, Need: &work.Need{Kind: work.NeedAnswer}},
		task("t8", web, "Not mine to act on", "bob", work.StateNeedsYou, &work.Need{Kind: work.NeedBudget}, now),
		task("t9", "", "Someone's personal", "bob", work.StateNeedsYou, &work.Need{Kind: work.NeedBudget}, now),
		task("t10", "", "My personal", "alice", work.StateNeedsYou, &work.Need{Kind: work.NeedAnswer, Question: "Which DB?", Remote: true}, now),
	)

	// Act
	r.sv.scanWork(r.ctx)

	// Assert: one line per item that needs her, in the order listed
	lines := r.pending("alice")
	want := []string{
		`Task "Raise cap" (id t1, by bob) is blocked on its budget ($5.00 spent). Web only: raising a budget is web-only.`,
		`Task "Flaky" (id t2, by bob) failed the same way several times (go test timed out). Can be handled from a chat.`,
		`Task "Fix login" (id t3, by bob) has pull request #12 ready to merge. Web only: merges are web-only.`,
		`Workflow run "Release" (id r1, by alice) waits at a workflow gate (approve the deploy). Can be handled from a chat.`,
		`Task "Slow" (id t4, by alice) has been running for over 1 minutes with no progress. Can be handled from a chat.`,
		`Task "Broke" (id t6, by alice) failed. Can be handled from a chat.`,
		`Task "My personal" (id t10, by alice) asks: Which DB?. Can be handled from a chat.`,
	}
	if len(lines) != len(want) {
		t.Fatalf("lines = %q", lines)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Errorf("line %d = %q\nwant      %q", i, lines[i], want[i])
		}
	}
	// what the watcher asked for
	f := fw.filters[0]
	if !f.IncludeClosed || len(f.States) != 3 || len(f.Kinds) != 3 || f.Kinds[0] != work.KindTask {
		t.Fatalf("filter = %+v", f)
	}
	// users who do not watch are not scanned; a failing service is skipped
	r.watch("broken")
	r.sv.scanWork(r.ctx)
	if len(r.pending("bob")) != 0 {
		t.Fatalf("bob = %v", r.pending("bob"))
	}
	// without a work service the scan does nothing
	r.sv.Work = nil
	r.sv.scanWork(r.ctx)
}

func TestWatcherAnnouncesOncePerNeedAndRemindsAfterTheInterval(t *testing.T) {
	// Arrange
	r, fw, c := watchRig(t)
	r.watch("alice")
	budget := func(reason string) []work.Item {
		return []work.Item{task("t1", r.project, "Raise cap", "bob", work.StateNeedsYou, &work.Need{Kind: work.NeedBudget, Reason: reason}, c.now())}
	}
	fw.set("alice", budget("$5 spent")...)
	scanAndSend := func() []string {
		r.sv.scanWork(r.ctx)
		lines := r.pending("alice")
		c.add(5 * time.Minute) // past the cooldown
		r.sv.flushUser(r.ctx, "alice")
		r.waitIdle(supervisorThread(r.rig, "alice"), "alice")
		return lines
	}

	// Act / Assert: the first scan announces it
	if got := scanAndSend(); len(got) != 1 || strings.HasPrefix(got[0], "Reminder") {
		t.Fatalf("first = %q", got)
	}
	// the same need again, within the interval: nothing
	for range 3 {
		c.add(time.Hour)
		if got := scanAndSend(); len(got) != 0 {
			t.Fatalf("announced again: %q", got)
		}
	}
	// two scans before a flush queue it once
	fw.set("alice", budget("$6 spent")...)
	r.sv.scanWork(r.ctx)
	if got := scanAndSend(); len(got) != 1 || !strings.Contains(got[0], "$6 spent") {
		t.Fatalf("a changed need = %q", got)
	}
	// still waiting a day later: a reminder
	c.add(25 * time.Hour)
	if got := scanAndSend(); len(got) != 1 || !strings.HasPrefix(got[0], "Reminder: ") {
		t.Fatalf("reminder = %q", got)
	}
	if got := scanAndSend(); len(got) != 0 {
		t.Fatalf("reminded twice: %q", got)
	}
	// resolved, then blocked the same way again: announced again
	fw.set("alice")
	scanAndSend()
	fw.set("alice", budget("$6 spent")...)
	if got := scanAndSend(); len(got) != 1 || strings.HasPrefix(got[0], "Reminder") {
		t.Fatalf("after it came back = %q", got)
	}
	// the assistant thread got every batch as a [watcher] message
	n := 0
	for _, m := range r.json("GET", "/api/threads/"+supervisorThread(r.rig, "alice"), "alice", "", 200)["messages"].([]any) {
		if strings.HasPrefix(m.(map[string]any)["content"].(string), "[watcher] These need attention:\n- [api] ") {
			n++
		}
	}
	if n != 4 {
		t.Fatalf("watcher messages in the assistant thread = %d, want 4", n)
	}
}

func TestWatcherClaimsWorkEventsOnTheBus(t *testing.T) {
	// Arrange: two replicas over one bus see the same blocked task
	r, fw, _ := watchRig(t)
	r.watch("alice")
	fw.set("alice", task("t1", r.project, "Raise cap", "bob", work.StateNeedsYou, &work.Need{Kind: work.NeedBudget}, r.sv.now()))
	bus := NewMemBus()
	r.sv.s.hub.bus = bus
	defer func() { r.sv.s.hub.bus = nil }()
	other := NewSupervisor(r.tm)
	other.Work, other.Now = fw, r.sv.Now
	other.s = &server{Server: r.sv.s.Server, team: r.tm, hub: &hub{subs: map[*subscriber]struct{}{}, bus: bus}, sup: other}

	// Act
	r.sv.scanWork(r.ctx)
	other.scanWork(r.ctx)

	// Assert: one of them queued it; the other counts it as told
	other.mu.Lock()
	theirs, told := len(other.pending["alice"]), other.told["alice"]["task:t1"].need != ""
	other.mu.Unlock()
	if len(r.pending("alice"))+theirs != 1 || !told {
		t.Fatalf("replicas queued %d + %d (told: %v)", len(r.pending("alice")), theirs, told)
	}
}

func TestWatcherSessionEventsAreDeduplicatedPerRun(t *testing.T) {
	r, _, c := watchRig(t)
	r.watch("alice")
	th := r.thread("bob", "Fix the build")
	fail := func(run string) {
		r.sv.onEvent(r.ctx, FeedEvent{Type: "run.finished", Status: "failed", ProjectID: r.project, ThreadID: th, RunID: run, owner: "bob"})
	}
	fail("r1")
	fail("r1")
	if got := r.pending("alice"); len(got) != 1 || !strings.Contains(got[0], `Session "Fix the build" (thread_id `+th+", by bob) failed.") {
		t.Fatalf("pending = %q", got)
	}
	c.add(time.Hour)
	r.sv.flushUser(r.ctx, "alice")
	r.waitIdle(supervisorThread(r.rig, "alice"), "alice")
	fail("r1") // the same failure, already told
	if got := r.pending("alice"); len(got) != 0 {
		t.Fatalf("told twice: %q", got)
	}
	fail("r2") // a new run failing is news
	if got := r.pending("alice"); len(got) != 1 {
		t.Fatalf("a new failure = %q", got)
	}
}

func TestWatcherSessionApprovalIsJudgedByTheGate(t *testing.T) {
	// Arrange: a session waits for approval of a harmless command
	r, _, _ := watchRig(t)
	r.watch("alice")
	th := r.thread("alice", "Echo")
	r.settle("alice", th, "exec", true)

	// Act
	r.sv.onEvent(r.ctx, FeedEvent{Type: "run.finished", Status: "waiting_approval", ProjectID: r.project, ThreadID: th, RunID: "r1", owner: "alice"})

	// Assert: safe by default, so it can be decided from a chat
	if got := r.pending("alice"); len(got) != 1 || !strings.Contains(got[0], "waits for an approval. Can be handled from a chat.") {
		t.Fatalf("pending = %q", got)
	}
	// under "none" it needs the web
	r.json("PATCH", "/api/projects/"+r.project, "alice", `{"remoteApprovals":"none"}`, 200)
	r.sv.onEvent(r.ctx, FeedEvent{Type: "run.finished", Status: "waiting_approval", ProjectID: r.project, ThreadID: th, RunID: "r2", owner: "alice"})
	if got := r.pending("alice"); len(got) != 1 || !strings.Contains(got[0], "Web only: approvals are web-only in this project.") {
		t.Fatalf("pending under none = %q", got)
	}
}

func TestDigestDue(t *testing.T) {
	paris, _ := time.LoadLocation("Europe/Paris")
	at := func(h, m int) time.Time { return time.Date(2026, 12, 7, h, m, 0, 0, paris) } // Paris is UTC+1 in December
	type tc struct {
		set          supervisorSettings
		oldest, last time.Time
		now          time.Time
		want         bool
	}
	imm := supervisorSettings{Digest: digestImmediate, Timezone: "Europe/Paris"}
	hourly := supervisorSettings{Digest: digestHourly, Timezone: "Europe/Paris"}
	daily := supervisorSettings{Digest: digestDaily, DigestHour: 9, Timezone: "Europe/Paris"}
	quietImm := imm
	quietImm.QuietFrom, quietImm.QuietTo = 22, 7
	quietHourly := hourly
	quietHourly.QuietFrom, quietHourly.QuietTo = 12, 14
	quietDaily := daily
	quietDaily.QuietFrom, quietDaily.QuietTo = 8, 10
	for name, c := range map[string]tc{
		"immediate: first batch":               {imm, at(10, 0), time.Time{}, at(10, 0), true},
		"immediate: inside the cooldown":       {imm, at(10, 0), at(9, 59), at(10, 0), false},
		"immediate: after the cooldown":        {imm, at(10, 0), at(9, 57), at(10, 0), true},
		"hourly: same hour":                    {hourly, at(10, 20), time.Time{}, at(10, 59), false},
		"hourly: next hour":                    {hourly, at(10, 20), time.Time{}, at(11, 0), true},
		"hourly: queued on the hour":           {hourly, at(11, 0), time.Time{}, at(11, 0), false},
		"daily: before the hour":               {daily, at(7, 0), time.Time{}, at(8, 59), false},
		"daily: at the hour":                   {daily, at(7, 0), time.Time{}, at(9, 0), true},
		"daily: after the hour, queued after":  {daily, at(9, 30), time.Time{}, at(18, 0), false},
		"daily: next morning":                  {daily, at(9, 30), time.Time{}, at(9, 0).AddDate(0, 0, 1), true},
		"daily: the hour is in Paris, not UTC": {daily, at(7, 0), time.Time{}, time.Date(2026, 12, 7, 8, 30, 0, 0, time.UTC), true},
		"quiet: across midnight, at night":     {quietImm, at(23, 0), time.Time{}, at(23, 0), false},
		"quiet: across midnight, early":        {quietImm, at(23, 0), time.Time{}, at(6, 59).AddDate(0, 0, 1), false},
		"quiet: over in the morning":           {quietImm, at(23, 0), time.Time{}, at(7, 0).AddDate(0, 0, 1), true},
		"quiet: hourly waits":                  {quietHourly, at(11, 30), time.Time{}, at(13, 0), false},
		"quiet: hourly goes after":             {quietHourly, at(11, 30), time.Time{}, at(14, 0), true},
		"quiet: daily goes at its hour":        {quietDaily, at(7, 0), time.Time{}, at(9, 0), true},
		"bad zone counts as UTC":               {supervisorSettings{Digest: digestDaily, DigestHour: 9, Timezone: "Mars/Olympus"}, at(7, 0), time.Time{}, time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC), true},
	} {
		if got := digestDue(c.set, c.oldest, c.last, c.now, 2*time.Minute); got != c.want {
			t.Errorf("%s: due = %v", name, got)
		}
	}
}

func TestWatcherFlushFollowsTheDigestPreference(t *testing.T) {
	// Arrange: alice wants a daily digest at 9 in UTC; it is 10:00
	r, fw, c := watchRig(t)
	if err := r.tm.SetUserPrefs(r.ctx, "alice", map[string]any{"supervisor": map[string]any{"watch": true, "stuckMinutes": 1, "digest": "daily", "digestHour": 9, "timezone": "UTC"}}); err != nil {
		t.Fatal(err)
	}
	fw.set("alice", task("t1", r.project, "Raise cap", "bob", work.StateNeedsYou, &work.Need{Kind: work.NeedBudget}, c.now()))
	r.sv.scanWork(r.ctx)

	// Act / Assert: held all day
	for _, at := range []time.Time{
		time.Date(2026, 12, 7, 10, 1, 0, 0, time.UTC), time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC), time.Date(2026, 12, 8, 8, 59, 0, 0, time.UTC),
	} {
		c.set(at)
		r.sv.flush(r.ctx)
		if len(r.pending("alice")) != 1 {
			t.Fatalf("sent at %v", at)
		}
	}
	// sent the next morning at 9
	c.set(time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC))
	r.sv.flush(r.ctx)
	if len(r.pending("alice")) != 0 {
		t.Fatalf("not sent at %v", c.now())
	}
	r.waitIdle(supervisorThread(r.rig, "alice"), "alice")
	// turning the watcher off drops what waits
	r.sv.scanWork(r.ctx) // told: nothing new
	r.sv.queueFor("alice", watchEvent{Key: "task:t2", Need: "x", Kind: work.KindTask, ID: "t2"}, false)
	r.watchOff("alice")
	r.sv.flush(r.ctx)
	if len(r.pending("alice")) != 0 {
		t.Fatalf("pending after watch off = %v", r.pending("alice"))
	}
}

func (r *tmSup) watchOff(login string) {
	r.t.Helper()
	if err := r.tm.SetUserPrefs(r.ctx, login, map[string]any{"supervisor": map[string]any{"watch": false}}); err != nil {
		r.t.Fatal(err)
	}
}

func TestRenderBatchGroupsByProject(t *testing.T) {
	evs := []watchEvent{
		{Key: "task:1", Kind: work.KindTask, ID: "1", Project: "api", Title: "A", Owner: "bob", What: "is blocked on its budget", RemoteWhy: "raising a budget is web-only", URL: "https://x/#/p/1"},
		{Key: "task:2", Kind: work.KindTask, ID: "2", Title: "Mine", Owner: "alice", What: "failed", Remote: true},
		{Key: "run:3", Kind: work.KindRun, ID: "3", Project: "web", Title: "Release", What: "waits at a workflow gate", Remote: true, Reminder: true},
		{Key: "session:4", Kind: work.KindSession, ID: "4", Project: "api", Title: "Chat", Owner: "carol", What: "asks a question", Remote: true},
	}
	tg := renderBatch(evs, styleTelegram)
	want := "Needs you:\n\napi\n" +
		`• Task "A" (bob) is blocked on its budget. Web only: raising a budget is web-only. https://x/#/p/1` + "\n" +
		`• Session "Chat" (carol) asks a question. Reply here to handle it.` + "\n\nweb\n" +
		`• Reminder: Workflow run "Release" waits at a workflow gate. Reply here to handle it.` + "\n\nPersonal\n" +
		`• Task "Mine" (alice) failed. Reply here to handle it.`
	if tg != want {
		t.Fatalf("telegram =\n%s\nwant\n%s", tg, want)
	}
	if sk := renderBatch(evs, styleSlack); !strings.Contains(sk, "\n\n*api*\n• ") || !strings.Contains(sk, "\n\n*Personal*\n• ") {
		t.Fatalf("slack = %s", sk)
	}
	as := renderBatch(evs, styleAssistant)
	if !strings.HasPrefix(as, "[watcher] These need attention:\n- [api] Task \"A\" (id 1, by bob)") || !strings.Contains(as, "\n- Task \"Mine\" (id 2, by alice) failed. Can be handled from a chat.") ||
		!strings.Contains(as, `Session "Chat" (thread_id 4, by carol)`) {
		t.Fatalf("assistant = %s", as)
	}
}

// The batches reach the linked chats, as the assistant's own message; the assistant thread gets them too.
func TestWatcherDeliversToLinkedTelegramAndSlack(t *testing.T) {
	// Arrange: alice linked Telegram (chat 111) and Slack (U0ALICE); bob linked Slack only; carol nothing
	tg, sk := newCnTG(t), newFakeSlack(t)
	r, fw, c := watchRigWith(t, Options{PublicURL: "https://7ar.example", SecretKey: cnKey,
		Telegram: &Telegram{Token: cnTGToken, Username: "harness_bot", API: tg.srv.URL, PollSeconds: 1},
		Slack:    &Slack{Token: skToken, SigningSecret: skSecret, API: sk.srv.URL}})
	for _, cn := range []store.Connector{
		{Login: "alice", Kind: store.ConnectorTelegram, Account: "111"},
		{Login: "alice", Kind: connectorSlack, Account: "U0ALICE"},
		{Login: "bob", Kind: connectorSlack, Account: "U0BOB"},
	} {
		if err := r.tm.SetConnector(r.ctx, cn); err != nil {
			t.Fatal(err)
		}
	}
	r.watch("alice", "bob", "carol")
	items := []work.Item{
		task("t1", r.project, "Raise cap", "bob", work.StateNeedsYou, &work.Need{Kind: work.NeedBudget, RemoteWhy: "raising a budget is web-only"}, c.now()),
		task("t2", r.project, "Flaky", "bob", work.StateNeedsYou, &work.Need{Kind: work.NeedRepeatedFailure, Remote: true}, c.now()),
	}
	fw.set("alice", items...)
	fw.set("bob", items...)
	// carol only views the project: she hears about her own work only
	fw.set("carol", append(items, task("t3", "", "Mine", "carol", work.StateNeedsYou, &work.Need{Kind: work.NeedAnswer, Question: "Which DB?", Remote: true}, c.now()))...)

	// Act
	r.sv.scanWork(r.ctx)
	r.sv.flush(r.ctx)

	// Assert: alice's Telegram chat, grouped by project, each line actionable
	msg := tg.waitSent(t, 111, "Needs you:")["text"].(string)
	want := "Needs you:\n\napi\n" +
		`• Task "Raise cap" (bob) is blocked on its budget. Web only: raising a budget is web-only. https://7ar.example/#/p/` + r.project + "?task=t1\n" +
		`• Task "Flaky" (bob) failed the same way several times. Reply here to handle it.`
	if msg != want {
		t.Fatalf("telegram =\n%s\nwant\n%s", msg, want)
	}
	// Slack: a direct message to each linked person, in mrkdwn
	byChannel := map[string]string{}
	for _, p := range sk.posts() {
		byChannel[p["channel"].(string)] = p["text"].(string)
	}
	if !strings.HasPrefix(byChannel["U0ALICE"], "Needs you:\n\n*api*\n• Task \"Raise cap\"") || !strings.HasPrefix(byChannel["U0BOB"], "Needs you:") || len(byChannel) != 2 {
		t.Fatalf("slack posts = %v", byChannel)
	}
	// every watcher's assistant thread has the batch, carol's too (she has no chat)
	for u, line := range map[string]string{"alice": `Task "Raise cap" (id t1, by bob)`, "bob": `Task "Raise cap" (id t1, by bob)`, "carol": `Task "Mine" (id t3, by carol) asks: Which DB?`} {
		sup := supervisorThread(r.rig, u)
		r.waitIdle(sup, u)
		first := r.json("GET", "/api/threads/"+sup, u, "", 200)["messages"].([]any)[0].(map[string]any)
		if c := first["content"].(string); !strings.Contains(c, line) || (u == "carol" && strings.Contains(c, "Raise cap")) {
			t.Fatalf("%s's assistant thread = %v", u, c)
		}
	}
	// The assistant's run on the batch ended with its summary ("ack"): the chats that got the batch are not sent it.
	time.Sleep(300 * time.Millisecond) // the bridges hear the run end
	for _, m := range tg.messagesTo(111) {
		if strings.Contains(m, "ack") {
			t.Fatalf("the summary was relayed to Telegram: %q", tg.messagesTo(111))
		}
	}
	for _, p := range sk.posts() {
		if strings.Contains(p["text"].(string), "ack") {
			t.Fatalf("the summary was relayed to Slack: %v", p)
		}
	}
}

func TestWatchRunsAreQuietOnlyWhenTheChatGotTheBatch(t *testing.T) {
	tg, sk := cnBridge(t, newCnTG(t), nil), skBridge(t, newFakeSlack(t), nil)
	tg.markWatchRun("r1", true)
	tg.markWatchRun("r2", false)
	sk.markWatchRun("r1", slackDest{channel: "U1"}, true)
	sk.markWatchRun("r2", slackDest{channel: "U1"}, false)
	if !tg.takeRun("r1") || !tg.takeQuiet("r1") || !tg.takeRun("r2") || tg.takeQuiet("r2") {
		t.Fatal("telegram: r1 is routed and quiet, r2 routed and not quiet")
	}
	if d, ok := sk.takeRun("r1"); !ok || d.channel != "U1" || !sk.takeQuiet("r1") || sk.takeQuiet("r2") {
		t.Fatal("slack: r1 is routed and quiet, r2 not quiet")
	}
	if _, ok := sk.takeRun("r2"); !ok {
		t.Fatal("slack: r2 is routed")
	}
}

func TestWatcherSettingsRoutesTakeTheDigest(t *testing.T) {
	r := newTmSup(t)
	got := r.json("GET", "/api/supervisor/settings", "bob", "", 200)
	if got["digest"] != "immediate" || got["digestHour"] != float64(9) || got["quietFrom"] != float64(0) || got["quietTo"] != float64(0) {
		t.Fatalf("defaults = %v", got)
	}
	for _, bad := range []string{
		`{"watch":true,"stuckMinutes":5,"digest":"weekly"}`,
		`{"watch":true,"stuckMinutes":5,"digest":"daily","digestHour":24}`,
		`{"watch":true,"stuckMinutes":5,"digest":"daily","timezone":"Mars/Olympus"}`,
		`{"watch":true,"stuckMinutes":5,"quietFrom":-1,"quietTo":7}`,
	} {
		r.json("PUT", "/api/supervisor/settings", "bob", bad, 400)
	}
	r.json("PUT", "/api/supervisor/settings", "bob", `{"watch":true,"stuckMinutes":5,"digest":"daily","digestHour":18,"timezone":"Europe/Paris","quietFrom":22,"quietTo":7}`, 200)
	got = r.json("GET", "/api/supervisor/settings", "bob", "", 200)
	if got["digest"] != "daily" || got["digestHour"] != float64(18) || got["timezone"] != "Europe/Paris" || got["quietFrom"] != float64(22) || got["quietTo"] != float64(7) {
		t.Fatalf("stored = %v", got)
	}
	want := supervisorSettings{Watch: true, StuckMinutes: 5, Digest: digestDaily, DigestHour: 18, Timezone: "Europe/Paris", QuietFrom: 22, QuietTo: 7}
	if s := r.sv.settings(r.ctx, "bob"); s != want {
		t.Fatalf("settings = %+v", s)
	}
}

// What the watcher does about a task that waits for an approval, with a fake clock: it is announced once, as soon as the
// next batch goes out (there is no delay on top of the user's digest: immediate means at once, at most every Cooldown),
// it is not repeated while the need is the same, a reminder comes only after Remind (24 h), and an item that was
// answered is not announced.
func TestWatcherAnnouncesAnApprovalOnceAndRemindsOnlyAfterTheReminderInterval(t *testing.T) {
	// Arrange
	r, fw, c := watchRig(t)
	r.watch("alice")
	approval := func() []work.Item {
		return []work.Item{task("t1", r.project, "Echo a greeting", "alice", work.StateNeedsYou,
			&work.Need{Kind: work.NeedApproval, Reason: "waits for an approval", Tool: "execute_command", Input: "echo hi"}, c.now())}
	}
	fw.set("alice", approval()...)

	// Act: one scan queues it; the very next flush sends it, with no extra delay
	r.sv.scanWork(r.ctx)
	if got := r.pending("alice"); len(got) != 1 {
		t.Fatalf("queued = %q", got)
	}
	r.sv.flushUser(r.ctx, "alice")
	r.waitIdle(supervisorThread(r.rig, "alice"), "alice")
	if got := r.pending("alice"); len(got) != 0 {
		t.Fatalf("not sent at the first flush: %q", got)
	}

	// Assert: a scan every minute for just under a day queues nothing and sends nothing
	for range 23 * 60 {
		c.add(time.Minute)
		r.sv.scanWork(r.ctx)
		if got := r.pending("alice"); len(got) != 0 {
			t.Fatalf("announced again after %s: %q", c.now().Sub(time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)), got)
		}
		r.sv.flushUser(r.ctx, "alice")
	}
	// the reminder, once, a day after the announcement
	c.add(61 * time.Minute)
	r.sv.scanWork(r.ctx)
	got := r.pending("alice")
	if len(got) != 1 || !strings.HasPrefix(got[0], "Reminder: ") {
		t.Fatalf("reminder = %q", got)
	}
	r.sv.flushUser(r.ctx, "alice")
	for range 30 {
		c.add(time.Minute)
		r.sv.scanWork(r.ctx)
		if got := r.pending("alice"); len(got) != 0 {
			t.Fatalf("reminded twice: %q", got)
		}
		r.sv.flushUser(r.ctx, "alice")
	}
}

func TestWatcherDoesNotAnnounceAnItemAnsweredBeforeTheBatchWentOut(t *testing.T) {
	// Arrange: a first batch has just gone out, so the next waits for the cooldown
	r, fw, c := watchRig(t)
	r.watch("alice")
	need := &work.Need{Kind: work.NeedApproval, Reason: "waits for an approval", Tool: "execute_command", Input: "echo hi"}
	fw.set("alice", task("t1", r.project, "First", "alice", work.StateNeedsYou, need, c.now()))
	r.sv.scanWork(r.ctx)
	r.sv.flushUser(r.ctx, "alice")
	c.add(time.Minute)
	fw.set("alice", task("t2", r.project, "Second", "alice", work.StateNeedsYou, need, c.now()))
	r.sv.scanWork(r.ctx)
	if got := r.pending("alice"); len(got) != 1 {
		t.Fatalf("queued = %q", got)
	}

	// Act: the person answers it in the web before the cooldown ends
	fw.set("alice")
	c.add(30 * time.Second)
	r.sv.scanWork(r.ctx)

	// Assert: there is nothing left to send
	if got := r.pending("alice"); len(got) != 0 {
		t.Fatalf("an answered item is still queued: %q", got)
	}
}
