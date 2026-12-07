package product

import (
	"cmp"
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/work"
	"github.com/7ar-chat/harness/hosts/client"
	"github.com/7ar-chat/harness/hosts/inproc"
	"github.com/7ar-chat/harness/sdk"
)

// The watcher: for every user with watch on, it notices what needs them and tells them where they are.
//
// Sources:
//   - sessions, from the live feed: a run that waits for an approval or an answer, or failed; and, every minute, a
//     running session silent for longer than the user's stuckMinutes;
//   - factory work, every minute through work.Service.List (tasks, workflow runs, requirements the user may act on):
//     an item that needs the user (its budget is spent, it failed the same way several times, its pull request is
//     ready to merge, a workflow gate waits, an approval or a question), an item that failed in the last Remind, and
//     one running with no progress for longer than stuckMinutes.
//
// Each event has a key (kind:id, e.g. "task:t1") and a need (what it waits for now, e.g. "budget|…", "failed@<time>",
// "stuck@<time>", "waiting_approval|<run>"). An item is announced once per need: again only when its need changes, or
// as a reminder when it still waits after Remind (default 24 h). With a FeedBus every replica scans, and the first to
// claim an announcement makes it.
//
// There is no delay between noticing an item and telling the user beyond the scan (a minute, or the feed event) and the
// digest they chose: with "immediate" the first batch goes at the next 15 s tick and later ones at most every Cooldown (2
// minutes); the same need is never announced twice, and an item answered before its batch went out is dropped from it.
//
// Batches follow the user's digest preference (immediate, at most every Cooldown; hourly, on the hour; daily, at their
// hour, in their time zone) and quiet hours. A batch is grouped by project, one line per item: what it is, whose it
// is, what it needs, and whether it can be answered from the chat or needs the web (with the link). It goes
//   - to the user's linked Telegram chat and Slack direct messages, as the assistant's message;
//   - to the user's assistant thread as a "[watcher]" message, which starts the assistant's run. When the chats got
//     the batch, only an approval or a question that run ends on is relayed to them (its summary would repeat the
//     batch); otherwise its answer is relayed as before. The person answers in the chat and the assistant acts.

// watcherWork is the work service the watcher reads factory work from.
//
// watcherWork is the work layer the watcher reads factory work from (tasks, runs, requirements); sessions come from the feed.
func (s *server) watcherWork() work.Service {
	return s.work
}

// watchEvent is one thing to tell a user.
type watchEvent struct {
	// Key names the item ("session:<thread id>", "task:<id>", "run:<id>", "requirement:<id>"); Need is what it
	// waits for now. The pair is announced once (see the comment at the top).
	Key, Need string
	Kind      work.Kind
	ID        string
	ProjectID string
	Project   string // the project's name; empty: personal
	Title     string
	Owner     string
	What      string // "is blocked on its budget", "asks: …"
	// Remote: it can be answered from the chat; otherwise RemoteWhy says why and URL is where to act.
	Remote    bool
	RemoteWhy string
	URL       string
	Reminder  bool
	At        time.Time // when it was queued
}

// toldItem is what was last announced about an item.
type toldItem struct {
	need string
	at   time.Time
}

// webBacklog are the batches waiting for the assistant thread (busy when they were sent).
type webBacklog struct {
	lines []string
	// chatsGot reports, per chat ("telegram", "slack"), whether every batch in the backlog reached it.
	chatsGot map[string]bool
}

func (sv *Supervisor) now() time.Time {
	if sv.Now != nil {
		return sv.Now()
	}
	return time.Now()
}

func (sv *Supervisor) remind() time.Duration {
	if sv.Remind > 0 {
		return sv.Remind
	}
	return 24 * time.Hour
}

// watch turns feed events (and silence) into attention for the users who turned the watcher on.
// It sees the events of this process only: with a FeedBus every replica runs a watcher and each
// event is produced on exactly one replica, so each is handled once.
func (sv *Supervisor) watch(ctx context.Context) {
	sub, done := sv.s.hub.subscribe(localOnly)
	defer done()
	tick := time.NewTicker(cmp.Or(sv.FlushEvery, 15*time.Second))
	defer tick.Stop()
	scan := time.NewTicker(cmp.Or(sv.ScanEvery, time.Minute))
	defer scan.Stop()
	for {
		select {
		case ev := <-sub.ch:
			sv.onEvent(ctx, ev)
		case <-tick.C:
			sv.flush(ctx)
		case <-scan.C:
			sv.scanStuck(ctx)
			sv.scanWork(ctx)
		case <-ctx.Done():
			return
		}
	}
}

// attentionEvent says whether a feed event needs the user, and describes it.
func attentionEvent(ev FeedEvent) (string, bool) {
	if ev.Type != "run.finished" {
		return "", false
	}
	switch ev.Status {
	case "waiting_approval":
		return "waits for an approval", true
	case "waiting_input":
		return "asks a question", true
	case "failed", "interrupted":
		return "failed", true
	}
	return "", false
}

// recipients are the users who should hear about an event on a thread.
func (sv *Supervisor) recipients(ctx context.Context, projectID, owner string) []string {
	if projectID == "" {
		return []string{owner}
	}
	members, err := sv.team.ListMembers(ctx, projectID)
	if err != nil {
		return nil
	}
	var out []string
	for _, m := range members {
		if store.RoleAtLeast(m.Role, store.RoleMember) {
			out = append(out, m.Login)
		}
	}
	return out
}

func (sv *Supervisor) onEvent(ctx context.Context, ev FeedEvent) {
	what, ok := attentionEvent(ev)
	if !ok || ev.ThreadID == "" || sv.isSupervisorThread(ctx, ev.ThreadID) {
		return
	}
	sv.queue(ctx, ev.ProjectID, ev.owner, ev.ThreadID, what, ev.Status+"|"+ev.RunID)
}

// queue tells the watching members about a session.
func (sv *Supervisor) queue(ctx context.Context, projectID, owner, threadID, what, need string) {
	e := watchEvent{Key: "session:" + threadID, Need: need, Kind: work.KindSession, ID: threadID, ProjectID: projectID,
		Title: threadID, Owner: owner, What: what, Remote: true, URL: sv.s.appURL("/#/t/" + threadID)}
	if t, err := sv.s.H.Store.GetThread(ctx, owner, threadID); err == nil && t.Title != "" {
		e.Title = t.Title
	}
	e.Project = sv.projectName(ctx, projectID)
	if strings.HasPrefix(need, "waiting_approval") {
		e.Remote, e.RemoteWhy = sv.sessionApprovalRemote(ctx, projectID, owner, threadID)
	}
	for _, u := range sv.recipients(ctx, projectID, owner) {
		if !sv.settings(ctx, u).Watch {
			continue
		}
		sv.queueFor(u, e, false)
	}
}

func (sv *Supervisor) projectName(ctx context.Context, projectID string) string {
	if projectID == "" {
		return ""
	}
	if p, err := sv.team.GetProject(ctx, projectID); err == nil {
		return p.Name
	}
	return projectID
}

// sessionApprovalRemote judges a session's pending approval as the remote-approval gate would.
func (sv *Supervisor) sessionApprovalRemote(ctx context.Context, projectID, owner, threadID string) (bool, string) {
	th, err := inproc.New(sv.s.H, owner).GetThread(ctx, threadID)
	if err != nil || th.PendingApproval == nil {
		return false, "the approval could not be read"
	}
	tool, _ := th.PendingApproval["toolName"].(string)
	input, _ := th.PendingApproval["toolInputPreview"].(string)
	d := work.Detail{Item: work.Item{ProjectID: projectID, Need: &work.Need{Kind: work.NeedApproval, Tool: tool, Input: input}}}
	return NewRemoteGate(sv.team).RemoteNeed(ctx, d)
}

// queueFor adds an event to a user's next batch unless it was already announced with the same need less than Remind
// ago. claim asks the bus first (for sources every replica scans); a lost claim counts as announced elsewhere.
func (sv *Supervisor) queueFor(u string, e watchEvent, claim bool) bool {
	now := sv.now()
	if e.At.IsZero() {
		e.At = now
	}
	sv.mu.Lock()
	t, seen := sv.told[u][e.Key]
	sv.mu.Unlock()
	if seen && t.need == e.Need {
		if now.Sub(t.at) < sv.remind() {
			return false
		}
		e.Reminder = true
	}
	if claim && sv.s != nil && sv.s.hub != nil {
		bucket := now.Truncate(sv.remind()).Unix()
		if !sv.s.hub.claim(fmt.Sprintf("watch:%s:%s:%s:%d", u, e.Key, e.Need, bucket), sv.remind()) {
			sv.markTold(u, e.Key, e.Need, now)
			return false
		}
	}
	sv.mu.Lock()
	defer sv.mu.Unlock()
	list := sv.pending[u]
	for i := range list {
		if list[i].Key == e.Key { // the latest need wins
			e.At = list[i].At
			list[i] = e
			return true
		}
	}
	sv.pending[u] = append(list, e)
	return true
}

func (sv *Supervisor) markTold(u, key, need string, at time.Time) {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	if sv.told[u] == nil {
		sv.told[u] = map[string]toldItem{}
	}
	sv.told[u][key] = toldItem{need, at}
}

// scanStuck reports running sessions that went quiet.
func (sv *Supervisor) scanStuck(ctx context.Context) {
	if sv.team == nil {
		return
	}
	// Only sessions of users watching matter; walk their projects.
	seen := map[string]bool{}
	users, _ := sv.watchers(ctx)
	for _, u := range users {
		after := time.Duration(sv.settings(ctx, u).StuckMinutes) * time.Minute
		doc, err := sv.s.overviewFor(ctx, u)
		if err != nil {
			continue
		}
		var all []threadSummary
		all = append(all, doc.Personal...)
		for _, p := range doc.Projects {
			all = append(all, p.Threads...)
		}
		for _, t := range all {
			if t.Status != "running" || sv.now().Sub(t.UpdatedAt) < after || seen[t.ID+t.RunID] {
				continue
			}
			seen[t.ID+t.RunID] = true
			sv.mu.Lock()
			already := sv.stuck[t.ID] == t.RunID
			sv.stuck[t.ID] = t.RunID
			sv.mu.Unlock()
			// Every replica scans; the bus lets one of them report a stuck run.
			if already || !sv.s.hub.claim("stuck:"+t.RunID, 24*time.Hour) {
				continue
			}
			sv.queue(ctx, t.ProjectID, t.CreatedBy, t.ID, fmt.Sprintf("has been running without activity for over %d minutes", int(after/time.Minute)), "stuck|"+t.RunID)
		}
	}
}

// watchedKinds are the kinds the factory scan covers (sessions come from the feed).
var watchedKinds = []work.Kind{work.KindTask, work.KindRun, work.KindRequirement}

// scanWork reads the factory work each watching user may act on and queues what needs them.
func (sv *Supervisor) scanWork(ctx context.Context) {
	if sv.Work == nil || sv.team == nil {
		return
	}
	users, _ := sv.watchers(ctx)
	for _, u := range users {
		set := sv.settings(ctx, u)
		items, err := sv.Work.List(ctx, work.Actor{Login: u, Channel: work.ChannelAssistant, Assistant: true}, work.Filter{
			Kinds: watchedKinds, States: []work.State{work.StateNeedsYou, work.StateFailed, work.StateRunning}, IncludeClosed: true, Limit: 200})
		if err != nil {
			continue
		}
		roles := map[string]string{}
		if list, err := sv.team.ListProjects(ctx, u); err == nil {
			for _, p := range list {
				roles[p.ID] = p.Role
			}
		}
		seen := map[string]bool{}
		for _, it := range items {
			if it.Kind == work.KindSession {
				continue
			}
			if it.ProjectID == "" && it.Owner != u {
				continue
			}
			if it.ProjectID != "" && !store.RoleAtLeast(roles[it.ProjectID], store.RoleMember) {
				continue // a viewer cannot act on it
			}
			e, ok := sv.workEvent(ctx, it, set)
			if !ok {
				continue
			}
			seen[e.Key] = true
			sv.queueFor(u, e, true)
		}
		sv.forget(u, seen)
	}
}

// forget drops what was told about factory items that no longer need the user, so a need that comes back is
// announced again.
func (sv *Supervisor) forget(u string, seen map[string]bool) {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	for k := range sv.told[u] {
		if !strings.HasPrefix(k, "session:") && !seen[k] {
			delete(sv.told[u], k)
		}
	}
	// What was queued for the next batch but was answered, retried or cancelled meanwhile is not announced either.
	if list := sv.pending[u]; len(list) > 0 {
		kept := list[:0:0]
		for _, e := range list {
			if strings.HasPrefix(e.Key, "session:") || seen[e.Key] {
				kept = append(kept, e)
			}
		}
		if len(kept) == 0 {
			delete(sv.pending, u)
		} else {
			sv.pending[u] = kept
		}
	}
}

// workEvent turns a factory item into an event, when it needs the user.
func (sv *Supervisor) workEvent(ctx context.Context, it work.Item, set supervisorSettings) (watchEvent, bool) {
	now := sv.now()
	e := watchEvent{Key: string(it.Kind) + ":" + it.ID, Kind: it.Kind, ID: it.ID, ProjectID: it.ProjectID, Project: it.ProjectName,
		Title: it.Title, Owner: it.Owner, URL: sv.itemURL(it.URL), Remote: true}
	if e.Project == "" && it.ProjectID != "" {
		e.Project = sv.projectName(ctx, it.ProjectID)
	}
	if e.Title == "" {
		e.Title = it.ID
	}
	switch it.State {
	case work.StateNeedsYou:
		n := it.Need
		if n == nil {
			n = &work.Need{Kind: work.NeedBlocked, Reason: it.Summary, Remote: false, RemoteWhy: "open it to see what it needs"}
		}
		e.What = needText(n, it)
		e.Need = strings.Join([]string{string(n.Kind), n.Tool, n.Input, n.Question, n.Reason}, "|")
		e.Remote, e.RemoteWhy = n.Remote, n.RemoteWhy
	case work.StateFailed:
		if now.Sub(it.UpdatedAt) > sv.remind() {
			return e, false // an old failure is not news
		}
		e.What = "failed"
		if it.Summary != "" {
			e.What += ": " + clip(it.Summary, 200)
		}
		e.Need = "failed@" + it.UpdatedAt.UTC().Format(time.RFC3339)
		e.Remote, e.RemoteWhy = NewRemoteGate(sv.team).RemoteNeed(ctx, work.Detail{Item: withNeed(it, &work.Need{Kind: work.NeedRepeatedFailure})})
	case work.StateRunning:
		after := time.Duration(set.StuckMinutes) * time.Minute
		if now.Sub(it.UpdatedAt) < after {
			return e, false
		}
		e.What = fmt.Sprintf("has been running for over %d minutes with no progress", int(after/time.Minute))
		e.Need = "stuck@" + it.UpdatedAt.UTC().Format(time.RFC3339)
	default:
		return e, false
	}
	return e, true
}

func withNeed(it work.Item, n *work.Need) work.Item {
	it.Need = n
	return it
}

// needText says what an item waits for, in a few words.
func needText(n *work.Need, it work.Item) string {
	reason := ""
	if n.Reason != "" {
		reason = " (" + clip(n.Reason, 160) + ")"
	}
	switch n.Kind {
	case work.NeedBudget:
		return "is blocked on its budget" + reason
	case work.NeedRepeatedFailure:
		return "failed the same way several times" + reason
	case work.NeedMerge:
		if it.PR != nil && it.PR.Number > 0 {
			return fmt.Sprintf("has pull request #%d ready to merge", it.PR.Number)
		}
		return "has a pull request ready to merge"
	case work.NeedGate:
		return "waits at a workflow gate" + reason
	case work.NeedApproval:
		s := "waits for an approval of " + n.Tool
		if n.Input != "" {
			s += ": " + clip(strings.Join(strings.Fields(n.Input), " "), 160)
		}
		return s
	case work.NeedAnswer:
		return "asks: " + clip(n.Question, 200)
	}
	if n.Reason != "" {
		return "is blocked: " + clip(n.Reason, 160)
	}
	return "needs you"
}

// itemURL makes an item's page absolute when the server knows its address.
func (sv *Supervisor) itemURL(u string) string {
	if u == "" || strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
		return u
	}
	if !strings.HasPrefix(u, "/") {
		u = "/" + u
	}
	return sv.s.appURL(u)
}

// watchers lists the users with the watcher on.
func (sv *Supervisor) watchers(ctx context.Context) ([]string, error) {
	users, err := sv.team.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, u := range users {
		if sv.settings(ctx, u.Login).Watch {
			out = append(out, u.Login)
		}
	}
	return out, nil
}

// ---- timing ----

// digestDue reports whether a user's batch goes now: oldest is when its first event was queued, last when the
// previous batch went.
func digestDue(set supervisorSettings, oldest, last, now time.Time, cooldown time.Duration) bool {
	loc, err := time.LoadLocation(set.Timezone)
	if err != nil {
		loc = time.UTC
	}
	local := now.In(loc)
	switch set.Digest {
	case digestDaily:
		at := time.Date(local.Year(), local.Month(), local.Day(), set.DigestHour, 0, 0, 0, loc)
		if at.After(now) {
			at = at.AddDate(0, 0, -1)
		}
		return at.After(oldest) // the daily hour came since the first event
	case digestHourly:
		if quiet(set, local.Hour()) {
			return false
		}
		at := time.Date(local.Year(), local.Month(), local.Day(), local.Hour(), 0, 0, 0, loc)
		return at.After(oldest) // a full hour began since the first event
	}
	if quiet(set, local.Hour()) {
		return false
	}
	return now.Sub(last) >= cooldown
}

// quiet reports whether hour h is inside the quiet hours.
func quiet(set supervisorSettings, h int) bool {
	from, to := set.QuietFrom, set.QuietTo
	switch {
	case from == to:
		return false
	case from < to:
		return h >= from && h < to
	}
	return h >= from || h < to // across midnight
}

// ---- rendering ----

// batchStyle is how a batch is written: for the assistant thread (with ids), Telegram (plain) or Slack (mrkdwn).
type batchStyle int

const (
	styleAssistant batchStyle = iota
	styleTelegram
	styleSlack
)

var kindLabel = map[work.Kind]string{work.KindSession: "Session", work.KindTask: "Task", work.KindRun: "Workflow run", work.KindRequirement: "Requirement"}

// renderLine is one actionable line: what it is, whose, what it needs, and where to answer it.
func renderLine(e watchEvent, st batchStyle) string {
	label := kindLabel[e.Kind]
	if label == "" {
		label = string(e.Kind)
	}
	var b strings.Builder
	if e.Reminder {
		b.WriteString("Reminder: ")
	}
	fmt.Fprintf(&b, "%s %q", label, e.Title)
	if st == styleAssistant {
		idName := "id"
		if e.Kind == work.KindSession {
			idName = "thread_id"
		}
		fmt.Fprintf(&b, " (%s %s", idName, e.ID)
		if e.Owner != "" {
			b.WriteString(", by " + e.Owner)
		}
		b.WriteString(")")
	} else if e.Owner != "" {
		b.WriteString(" (" + e.Owner + ")")
	}
	b.WriteString(" " + e.What + ".")
	switch {
	case e.Remote && st == styleAssistant:
		b.WriteString(" Can be handled from a chat.")
	case e.Remote:
		b.WriteString(" Reply here to handle it.")
	default:
		why := e.RemoteWhy
		if why == "" {
			why = "it needs the web app"
		}
		b.WriteString(" Web only: " + why + ".")
		if e.URL != "" {
			b.WriteString(" " + e.URL)
		}
	}
	return b.String()
}

// renderBatch writes a batch grouped by project (personal work last).
func renderBatch(evs []watchEvent, st batchStyle) string {
	groups := map[string][]watchEvent{}
	var order []string
	for _, e := range evs {
		if _, ok := groups[e.Project]; !ok {
			order = append(order, e.Project)
		}
		groups[e.Project] = append(groups[e.Project], e)
	}
	sort.SliceStable(order, func(i, j int) bool { return order[i] != "" && order[j] == "" })
	var b strings.Builder
	if st == styleAssistant {
		b.WriteString("[watcher] These need attention:")
		for _, p := range order {
			for _, e := range groups[p] {
				b.WriteString("\n- ")
				if p != "" {
					b.WriteString("[" + p + "] ")
				}
				b.WriteString(renderLine(e, st))
			}
		}
		return b.String()
	}
	b.WriteString("Needs you:")
	for _, p := range order {
		name := p
		if name == "" {
			name = "Personal"
		}
		if st == styleSlack {
			name = "*" + name + "*"
		}
		b.WriteString("\n\n" + name)
		for _, e := range groups[p] {
			b.WriteString("\n• " + renderLine(e, st))
		}
	}
	return b.String()
}

// ---- delivery ----

// flush sends each user's due batch to their chats and their assistant thread.
func (sv *Supervisor) flush(ctx context.Context) {
	sv.mu.Lock()
	users := make([]string, 0, len(sv.pending)+len(sv.backlog))
	for u, l := range sv.pending {
		if len(l) > 0 {
			users = append(users, u)
		}
	}
	for u := range sv.backlog {
		if _, ok := sv.pending[u]; !ok {
			users = append(users, u)
		}
	}
	sv.mu.Unlock()
	for _, u := range users {
		sv.flushUser(ctx, u)
	}
}

func (sv *Supervisor) flushUser(ctx context.Context, u string) {
	now := sv.now()
	set := sv.settings(ctx, u)
	sv.mu.Lock()
	evs := append([]watchEvent(nil), sv.pending[u]...)
	last := sv.last[u]
	if !set.Watch { // turned off since: drop what waits
		delete(sv.pending, u)
		delete(sv.backlog, u)
		sv.mu.Unlock()
		return
	}
	sv.mu.Unlock()
	if len(evs) > 0 {
		oldest := evs[0].At
		for _, e := range evs {
			if e.At.Before(oldest) {
				oldest = e.At
			}
		}
		if digestDue(set, oldest, last, now, sv.Cooldown) {
			got := sv.deliverChats(ctx, u, evs)
			sv.mu.Lock()
			sv.pending[u] = without(sv.pending[u], evs)
			if len(sv.pending[u]) == 0 {
				delete(sv.pending, u)
			}
			sv.last[u] = now
			bl := sv.backlog[u]
			if bl == nil {
				bl = &webBacklog{chatsGot: map[string]bool{"telegram": true, "slack": true}}
				sv.backlog[u] = bl
			}
			for k := range bl.chatsGot {
				bl.chatsGot[k] = bl.chatsGot[k] && got[k]
			}
			bl.lines = append(bl.lines, strings.TrimPrefix(renderBatch(evs, styleAssistant), "[watcher] These need attention:\n- "))
			if sv.told[u] == nil {
				sv.told[u] = map[string]toldItem{}
			}
			for _, e := range evs {
				sv.told[u][e.Key] = toldItem{e.Need, now}
			}
			sv.pruneTold(u, now)
			sv.mu.Unlock()
		}
	}
	sv.toAssistantThread(ctx, u)
}

// without returns list minus the events sent (same key and queue time).
func without(list, sent []watchEvent) []watchEvent {
	var out []watchEvent
	for _, e := range list {
		gone := false
		for _, s := range sent {
			if s.Key == e.Key && s.At.Equal(e.At) && s.Need == e.Need {
				gone = true
				break
			}
		}
		if !gone {
			out = append(out, e)
		}
	}
	return out
}

// pruneTold forgets announcements of sessions long past (they are keyed by run, so they never come back).
func (sv *Supervisor) pruneTold(u string, now time.Time) {
	for k, t := range sv.told[u] {
		if strings.HasPrefix(k, "session:") && now.Sub(t.at) > 2*sv.remind() {
			delete(sv.told[u], k)
		}
	}
}

// deliverChats sends a batch to the user's linked Telegram chat and Slack direct messages; it reports which got it.
func (sv *Supervisor) deliverChats(ctx context.Context, u string, evs []watchEvent) map[string]bool {
	got := map[string]bool{}
	if tg := sv.s.tg; tg != nil {
		if cn, err := sv.team.GetConnector(ctx, u, store.ConnectorTelegram); err == nil {
			got["telegram"] = tg.send(ctx, cn.Account, renderBatch(evs, styleTelegram), nil) == nil
		}
	}
	if sk := sv.s.sk; sk != nil {
		if cn, err := sv.team.GetConnector(ctx, u, connectorSlack); err == nil {
			got["slack"] = sk.send(ctx, slackDest{channel: cn.Account}, renderBatch(evs, styleSlack), nil) == nil
		}
	}
	return got
}

// toAssistantThread gives the backlog to the user's assistant, as a run on its thread; a busy thread is tried again
// at the next tick.
func (sv *Supervisor) toAssistantThread(ctx context.Context, u string) {
	sv.mu.Lock()
	bl := sv.backlog[u]
	sv.mu.Unlock()
	if bl == nil || len(bl.lines) == 0 {
		return
	}
	id, err := sv.s.supervisorThread(ctx, u)
	if err != nil {
		return
	}
	sv.mu.Lock()
	msg := "[watcher] These need attention:\n- " + strings.Join(bl.lines, "\n- ")
	got := map[string]bool{"telegram": bl.chatsGot["telegram"], "slack": bl.chatsGot["slack"]}
	sv.mu.Unlock()
	cl := inproc.New(sv.s.H, u, inproc.WithModels(sv.s.O.Models, sv.s.O.DefaultModel),
		inproc.WithAuthor(harness.Author{Kind: store.AuthorSystem, OnBehalfOf: u}))
	run, err := cl.Send(ctx, id, msg, client.SendOptions{Sandbox: "off", Interactive: true})
	if err != nil {
		return // busy or failing: try again at the next tick
	}
	sv.mu.Lock()
	if sv.backlog[u] == bl {
		delete(sv.backlog, u)
	}
	sv.mu.Unlock()
	// The chats that got the batch hear only what the run asks of the person; the others get its answer.
	if sv.s.tg != nil {
		sv.s.tg.markWatchRun(run.ID, got["telegram"])
	}
	if sv.s.sk != nil {
		if cn, err := sv.team.GetConnector(ctx, u, connectorSlack); err == nil {
			sv.s.sk.markWatchRun(run.ID, slackDest{channel: cn.Account}, got["slack"])
		}
	}
	sv.s.AfterRun(Caller{Login: u, Actor: u}, run, "supervisor.watch", nil)
}
