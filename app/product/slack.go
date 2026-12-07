package product

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/hosts/client"
	"github.com/7ar-chat/harness/hosts/inproc"
	"github.com/7ar-chat/harness/sdk"
)

// connectorSlack is the Connector kind of a linked Slack user (Account is the Slack user id).
const connectorSlack = "slack"

// Slack lets a user talk to their assistant from Slack, and tells them when a
// session needs them. Slack calls the server (the Events API), so the server
// must be reachable from the internet; the two routes are
//
//	POST /api/slack/events        Event Subscriptions request URL
//	POST /api/slack/interactive   Interactivity request URL (the Approve / Deny buttons)
//
// and every request is checked against the app's signing secret.
//
// A user links their Slack account from the profile page: the page shows a
// one-time code, and sending "link <code>" to the app in a direct message ties
// that Slack user to the account. Then:
//   - a direct message to the app, or an @mention of it in a channel, goes to the
//     user's assistant (it steers the running run, answers its question, or starts a
//     run); the answer comes back where the message was written (in the thread of
//     a mention);
//   - a tool approval the assistant waits for arrives as a direct message with
//     Approve / Deny buttons, never in a channel;
//   - "status" lists the sessions, "help" says what the app does;
//   - a question with choices (ask_user options) comes with one button per choice (see slack_routing.go), and a
//     project with a Slack channel has its sessions announced there.
//
// Only linked users are served. Process-wide: run one replica with the bridge.
type Slack struct {
	// Token is the bot token (xoxb-…) of the Slack app.
	Token string
	// SigningSecret verifies that requests come from Slack.
	SigningSecret string
	// API is the Web API base (default https://slack.com/api).
	API string
	// HTTP is the client used (default: one with a 20 s timeout).
	HTTP *http.Client
}

func (sl *Slack) api() string {
	if sl.API != "" {
		return strings.TrimRight(sl.API, "/")
	}
	return "https://slack.com/api"
}

func (sl *Slack) client() *http.Client {
	if sl.HTTP != nil {
		return sl.HTTP
	}
	return &http.Client{Timeout: 20 * time.Second}
}

func (sl *Slack) call(ctx context.Context, method string, params any, out any) error {
	b, _ := json.Marshal(params)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sl.api()+"/"+method, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Authorization", "Bearer "+sl.Token)
	resp, err := sl.client().Do(req)
	if err != nil {
		return redactToken(err, sl.Token)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var r struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(data, &r); err != nil || !r.OK {
		return fmt.Errorf("slack %s: %s", method, r.Error)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// verify checks the X-Slack-Signature of a request body.
func (sl *Slack) verify(h http.Header, body []byte, now time.Time) bool {
	ts := h.Get("X-Slack-Request-Timestamp")
	n, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || sl.SigningSecret == "" {
		return false
	}
	if d := now.Sub(time.Unix(n, 0)); d > 5*time.Minute || d < -5*time.Minute {
		return false
	}
	mac := hmac.New(sha256.New, []byte(sl.SigningSecret))
	mac.Write([]byte("v0:" + ts + ":"))
	mac.Write(body)
	want := "v0=" + hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(want), []byte(h.Get("X-Slack-Signature")))
}

// slackDest is where the answer to a message goes.
type slackDest struct {
	channel  string
	threadTS string
}

type slackAction struct {
	// login is the owner of the thread (whose client resumes it).
	login, thread, interrupt string
	approve                  bool
	// question marks an answer to an ask_user question: answer is the chosen option.
	question bool
	answer   string
	// project, when set, lets that project's members (not only the owner) act on the thread.
	project string
	expires time.Time
	// channel and ts locate the prompt that carries the buttons, to take them away once it is decided elsewhere.
	channel, ts string
}

// slackBridge is the app's side of the server.
type slackBridge struct {
	s  *server
	sl *Slack
	// botID is the app's own user id (read with auth.test), to strip its mention from a message.
	botID string
	mu    sync.Mutex
	codes map[string]linkEntry
	// actions are the buttons sent: short key → what they do.
	actions map[string]slackAction
	// runs are the assistant runs whose result goes to Slack: run id → where.
	runs map[string]slackDest
	// told remembers the approvals already sent, so a status event is not announced twice.
	told map[string]bool
	// quiet are the watcher's assistant runs whose batch the person already got (see telegramBridge.quiet).
	quiet map[string]bool
	// seen are the event ids handled (Slack redelivers an event it thinks was not received).
	seen map[string]time.Time
}

func newSlackBridge(s *server) *slackBridge {
	return &slackBridge{s: s, sl: s.opt.Slack, codes: map[string]linkEntry{}, actions: map[string]slackAction{},
		runs: map[string]slackDest{}, told: map[string]bool{}, seen: map[string]time.Time{}, quiet: map[string]bool{}}
}

func (b *slackBridge) pendingFor(login string) *linkPending {
	b.mu.Lock()
	defer b.mu.Unlock()
	for code, e := range b.codes {
		if e.login == login && time.Now().Before(e.expires) {
			return &linkPending{Code: code, ExpiresAt: e.expires}
		}
	}
	return nil
}

func (b *slackBridge) newCode(login string) linkPending {
	raw := make([]byte, 6)
	_, _ = rand.Read(raw)
	code := strings.ToLower(hex.EncodeToString(raw))
	b.mu.Lock()
	defer b.mu.Unlock()
	for c, e := range b.codes { // one pending code per user, and drop the stale ones
		if e.login == login || time.Now().After(e.expires) {
			delete(b.codes, c)
		}
	}
	exp := time.Now().Add(10 * time.Minute)
	b.codes[code] = linkEntry{login, exp}
	return linkPending{Code: code, ExpiresAt: exp}
}

func (b *slackBridge) takeCode(code string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.codes[strings.ToLower(code)]
	delete(b.codes, strings.ToLower(code))
	return e.login, ok && time.Now().Before(e.expires)
}

func (b *slackBridge) addAction(a slackAction) string {
	raw := make([]byte, 6)
	_, _ = rand.Read(raw)
	key := b64(raw)
	a.expires = time.Now().Add(24 * time.Hour)
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, v := range b.actions {
		if time.Now().After(v.expires) {
			delete(b.actions, k)
		}
	}
	b.actions[key] = a
	return key
}

func (b *slackBridge) action(key string) (slackAction, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a, ok := b.actions[key]
	return a, ok && time.Now().Before(a.expires)
}

func (b *slackBridge) markRun(id string, d slackDest) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.runs) > 1000 {
		b.runs = map[string]slackDest{}
	}
	b.runs[id] = d
}

// markWatchRun routes the result of the watcher's assistant run to d; quiet when the person already got the batch
// (then only an approval or a question is relayed).
func (b *slackBridge) markWatchRun(id string, d slackDest, quiet bool) {
	b.markRun(id, d)
	if !quiet {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.quiet) > 1000 {
		b.quiet = map[string]bool{}
	}
	b.quiet[id] = true
}

func (b *slackBridge) takeQuiet(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	ok := b.quiet[id]
	delete(b.quiet, id)
	return ok
}

func (b *slackBridge) takeRun(id string) (slackDest, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	d, ok := b.runs[id]
	delete(b.runs, id)
	return d, ok
}

// firstSeen reports whether an event id is new (and remembers it).
func (b *slackBridge) firstSeen(id string) bool {
	if id == "" {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	for k, t := range b.seen {
		if now.Sub(t) > 10*time.Minute {
			delete(b.seen, k)
		}
	}
	if _, dup := b.seen[id]; dup {
		return false
	}
	b.seen[id] = now
	return true
}

func (b *slackBridge) markTold(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.told[id] {
		return true
	}
	if len(b.told) > 1000 {
		b.told = map[string]bool{}
	}
	b.told[id] = true
	return false
}

// ---- routes ----

func (s *server) slackReady(w http.ResponseWriter) bool {
	if s.sk == nil {
		writeError(w, http.StatusNotImplemented, "not_configured", "Slack is not configured on this server.")
		return false
	}
	return true
}

func (s *server) slackLink(w http.ResponseWriter, r *http.Request, c Caller) {
	if !s.slackReady(w) {
		return
	}
	writeJSON(w, http.StatusOK, s.sk.newCode(c.Actor))
}

func (s *server) slackTest(w http.ResponseWriter, r *http.Request, c Caller) {
	if !s.slackReady(w) {
		return
	}
	cn, err := s.team.GetConnector(r.Context(), c.Actor, connectorSlack)
	if err != nil {
		writeError(w, http.StatusConflict, "not_connected", "Connect Slack first.")
		return
	}
	if err := s.sk.send(r.Context(), slackDest{channel: cn.Account}, "Hello from your assistant. This Slack account is linked.", nil); err != nil {
		writeError(w, http.StatusBadGateway, "slack_error", "Slack could not be reached.")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) slackDisconnect(w http.ResponseWriter, r *http.Request, c Caller) {
	if err := s.team.DeleteConnector(r.Context(), c.Actor, connectorSlack); err != nil && !errors.Is(err, store.ErrNotFound) {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) routeSlack() {
	s.Route("POST /connectors/slack/link", s.slackLink)
	s.Route("POST /connectors/slack/test", s.slackTest)
	s.Route("DELETE /connectors/slack", s.slackDisconnect)
	if s.opt.Slack == nil || s.box == nil {
		return
	}
	s.sk = newSlackBridge(s)
	for _, prefix := range []string{"/api", ""} {
		s.Mux.HandleFunc("POST "+prefix+"/slack/events", s.sk.events)
		s.Mux.HandleFunc("POST "+prefix+"/slack/interactive", s.sk.interactive)
	}
	// Warn so it shows: harness-web logs warnings and above only.
	slog.Warn("slack: bridge enabled", "events", "/api/slack/events", "interactive", "/api/slack/interactive")
	go s.sk.run(context.Background())
}

// run reads the app's own id and then delivers the assistant's results.
func (b *slackBridge) run(ctx context.Context) {
	for ctx.Err() == nil {
		var me struct {
			UserID string `json:"user_id"`
		}
		if err := b.sl.call(ctx, "auth.test", struct{}{}, &me); err == nil {
			b.mu.Lock()
			b.botID = me.UserID
			b.mu.Unlock()
			break
		} else {
			slog.Warn("slack: auth.test failed", "error", err)
			sleepCtx(ctx, 10*time.Second)
		}
	}
	sub, done := b.s.hub.subscribe(nil) // the bridge runs in one replica and hears every replica's events
	defer done()
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-sub.ch:
			if ev.Type == "run.finished" && ev.ThreadID != "" {
				b.onFinished(ctx, ev)
			}
		}
	}
}

// ---- incoming ----

type slackEnvelope struct {
	Type      string `json:"type"`
	Challenge string `json:"challenge"`
	EventID   string `json:"event_id"`
	Event     struct {
		Type        string `json:"type"`
		Subtype     string `json:"subtype"`
		BotID       string `json:"bot_id"`
		User        string `json:"user"`
		Text        string `json:"text"`
		Channel     string `json:"channel"`
		ChannelType string `json:"channel_type"`
		TS          string `json:"ts"`
		ThreadTS    string `json:"thread_ts"`
	} `json:"event"`
}

func (b *slackBridge) readSigned(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil || !b.sl.verify(r.Header, body, time.Now()) {
		slog.Warn("slack: request rejected (check SLACK_SIGNING_SECRET)", "path", r.URL.Path,
			"has_signature", r.Header.Get("X-Slack-Signature") != "", "timestamp", r.Header.Get("X-Slack-Request-Timestamp"))
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return nil, false
	}
	return body, true
}

func (b *slackBridge) events(w http.ResponseWriter, r *http.Request) {
	body, ok := b.readSigned(w, r)
	if !ok {
		return
	}
	var env slackEnvelope
	if json.Unmarshal(body, &env) != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if env.Type == "url_verification" {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, env.Challenge)
		return
	}
	w.WriteHeader(http.StatusOK) // Slack wants the answer within 3 s; the work goes on in the background
	if env.Type != "event_callback" || !b.firstSeen(env.EventID) {
		return
	}
	ev := env.Event
	slog.Warn("slack: event received", "type", ev.Type, "subtype", ev.Subtype, "channel_type", ev.ChannelType, "bot", ev.BotID != "", "user", ev.User)
	if ev.BotID != "" || ev.User == "" || strings.TrimSpace(ev.Text) == "" {
		return
	}
	switch {
	case ev.Type == "app_mention" && ev.Subtype == "":
	case ev.Type == "message" && ev.ChannelType == "im" && (ev.Subtype == "" || ev.Subtype == "thread_broadcast"):
	default:
		return
	}
	go b.handleMessage(context.WithoutCancel(r.Context()), env)
}

var slackMention = regexp.MustCompile(`<@[A-Z0-9]+(\|[^>]*)?>`)

func (b *slackBridge) cleanText(text string) string {
	b.mu.Lock()
	bot := b.botID
	b.mu.Unlock()
	if bot != "" {
		text = strings.ReplaceAll(text, "<@"+bot+">", "")
	} else if loc := slackMention.FindStringIndex(text); loc != nil && loc[0] == 0 {
		text = text[loc[1]:]
	}
	return strings.TrimSpace(text)
}

func (b *slackBridge) handleMessage(ctx context.Context, env slackEnvelope) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("slack: event handler panicked", "panic", r)
		}
	}()
	ev := env.Event
	im := ev.ChannelType == "im"
	dest := slackDest{channel: ev.Channel}
	if !im { // a mention: answer in its thread
		dest.threadTS = ev.ThreadTS
		if dest.threadTS == "" {
			dest.threadTS = ev.TS
		}
	}
	text := b.cleanText(ev.Text)
	words := strings.Fields(text)
	if len(words) == 0 {
		words = []string{"help"}
	}
	if im && strings.EqualFold(words[0], "link") && len(words) == 2 {
		b.link(ctx, dest, ev.User, words[1])
		return
	}
	cn, err := b.s.team.FindConnector(ctx, connectorSlack, ev.User)
	if err != nil {
		slog.Warn("slack: message from a user who is not linked", "user", ev.User, "channel", ev.Channel)
		_ = b.send(ctx, dest, "Your Slack account is not linked to an account. Open your profile in the web app, press Connect Slack, and send me `link <code>` in a direct message.", nil)
		return
	}
	login := cn.Login
	switch strings.ToLower(words[0]) {
	case "help":
		if len(words) == 1 {
			_ = b.send(ctx, dest, "I am your assistant. Send me a direct message or mention me in a channel and I answer as in the web app. `status` lists your sessions.", nil)
			return
		}
	case "status":
		if len(words) == 1 {
			_ = b.send(ctx, dest, b.status(ctx, login), nil)
			return
		}
	}
	reply, err := b.toAssistant(ctx, login, text, dest)
	if err != nil {
		slog.Warn("slack: delivering to the assistant failed", "error", err)
		reply = "I could not pass that on: " + err.Error()
	}
	if reply != "" {
		_ = b.send(ctx, dest, reply, nil)
	}
}

func (b *slackBridge) link(ctx context.Context, dest slackDest, user, code string) {
	login, ok := b.takeCode(code)
	if !ok {
		slog.Warn("slack: link code unknown or expired", "user", user)
		_ = b.send(ctx, dest, "This code expired. Press Connect Slack again in the web app.", nil)
		return
	}
	label := "Slack " + user
	var info struct {
		User struct {
			Name     string `json:"name"`
			RealName string `json:"real_name"`
		} `json:"user"`
	}
	if b.sl.call(ctx, "users.info", map[string]string{"user": user}, &info) == nil {
		if info.User.RealName != "" {
			label = info.User.RealName
		} else if info.User.Name != "" {
			label = info.User.Name
		}
	}
	err := b.s.team.SetConnector(ctx, store.Connector{Login: login, Kind: connectorSlack, Account: user, Label: label, Data: b.s.box.seal([]byte(user))})
	switch {
	case errors.Is(err, store.ErrConflict):
		_ = b.send(ctx, dest, "This Slack account is already linked to another account.", nil)
	case err != nil:
		_ = b.send(ctx, dest, "Linking failed; try again.", nil)
	default:
		slog.Warn("slack: account linked", "user", user, "login", login)
		b.s.note(Caller{Actor: login}, "", "connector.slack", nil, FeedEvent{Type: "project.changed", affects: login})
		_ = b.send(ctx, dest, "Linked. Message me here or mention me in a channel; I will tell you when a session needs you.", nil)
	}
}

func (b *slackBridge) assistantClient(login string) client.Client { return b.clientFor(login, login) }

// clientFor acts on the threads of owner, written by author.
func (b *slackBridge) clientFor(owner, author string) client.Client {
	s := b.s
	return inproc.New(s.H, owner, inproc.WithModels(s.O.Models, s.O.DefaultModel),
		inproc.WithAuthor(harness.Author{Login: author, Kind: store.AuthorUser, Via: viaSlack}))
}

// toAssistant puts a Slack message into the assistant's thread: it answers a
// pending question, steers a running run, or starts a run. The reply comes back
// through onFinished when the run ends.
func (b *slackBridge) toAssistant(ctx context.Context, login, text string, dest slackDest) (string, error) {
	id, err := b.s.supervisorThread(ctx, login)
	if err != nil {
		return "", err
	}
	cl := b.assistantClient(login)
	th, err := cl.GetThread(ctx, id)
	if err != nil {
		return "", err
	}
	var run *client.Run
	switch {
	case th.PendingApproval != nil:
		// The buttons of the earlier prompt may be stale or far up the chat: ask again, with fresh ones.
		if cn, cerr := b.s.team.GetConnector(ctx, login, connectorSlack); cerr == nil {
			b.sendApproval(ctx, *cn, th, dest)
			return "", nil
		}
		return "I am waiting for your decision on a request; use its buttons in our direct messages.", nil
	case th.PendingQuestion != nil:
		run, err = cl.Resume(ctx, id, client.ResumeRequest{InterruptID: th.PendingQuestion.InterruptID, Reason: "ask_user", Text: text, Interactive: true})
	case th.ActiveRun != nil:
		return "", cl.Steer(ctx, th.ActiveRun.ID, text)
	default:
		run, err = cl.Send(ctx, id, text, client.SendOptions{Sandbox: "off", Interactive: true})
	}
	if err != nil {
		return "", err
	}
	b.markRun(run.ID, dest)
	b.s.AfterRun(Caller{Login: login, Actor: login}, run, "run.send", map[string]any{"via": "slack"})
	return "", nil
}

func (b *slackBridge) status(ctx context.Context, login string) string {
	doc, err := b.s.overviewFor(ctx, login)
	if err != nil {
		return "I could not read your sessions."
	}
	var all []threadSummary
	all = append(all, doc.Personal...)
	for _, p := range doc.Projects {
		all = append(all, p.Threads...)
	}
	var lines []string
	for _, t := range all {
		if t.Kind == store.ThreadSupervisor || t.Status == "idle" {
			continue
		}
		title := t.Title
		if title == "" {
			title = "(untitled)"
		}
		lines = append(lines, fmt.Sprintf("%s: %s", strings.ReplaceAll(t.Status, "_", " "), title))
	}
	if len(lines) == 0 {
		return "No session is running or waiting."
	}
	return strings.Join(lines, "\n")
}

// interactive handles the Approve / Deny buttons.
func (b *slackBridge) interactive(w http.ResponseWriter, r *http.Request) {
	body, ok := b.readSigned(w, r)
	if !ok {
		return
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var p struct {
		Type string `json:"type"`
		User struct {
			ID string `json:"id"`
		} `json:"user"`
		Channel struct {
			ID string `json:"id"`
		} `json:"channel"`
		Message struct {
			TS string `json:"ts"`
		} `json:"message"`
		Actions []struct {
			Value          string `json:"value"`
			SelectedOption struct {
				Value string `json:"value"`
			} `json:"selected_option"`
		} `json:"actions"`
	}
	if json.Unmarshal([]byte(form.Get("payload")), &p) != nil || p.Type != "block_actions" || len(p.Actions) == 0 {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.WriteHeader(http.StatusOK)
	value, user, channel, ts := p.Actions[0].Value, p.User.ID, p.Channel.ID, p.Message.TS
	if p.Actions[0].SelectedOption.Value != "" { // a select menu: the choice is the selected option
		value = p.Actions[0].SelectedOption.Value
	}
	go b.handleButton(context.WithoutCancel(r.Context()), value, user, channel, ts)
}

func (b *slackBridge) handleButton(ctx context.Context, value, user, channel, ts string) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("slack: button handler panicked", "panic", r)
		}
	}()
	dest := slackDest{channel: channel}
	key, ok := strings.CutPrefix(value, "ap:")
	act, found := b.action(key)
	if !ok || !found {
		_ = b.send(ctx, dest, "This request is no longer valid.", nil)
		return
	}
	// Only the Slack user linked to the account (or, for a project's session, a member of the project) may decide.
	actor, allowed := b.mayAct(ctx, user, act)
	if !allowed {
		_ = b.send(ctx, dest, "Not allowed.", nil)
		return
	}
	cl := b.clientFor(act.login, actor)
	th, err := cl.GetThread(ctx, act.thread)
	if err != nil {
		b.finishButton(ctx, channel, ts, "Already handled.")
		return
	}
	req := client.ResumeRequest{InterruptID: act.interrupt, Interactive: true}
	var done string
	if act.question {
		if th.PendingQuestion == nil || th.PendingQuestion.InterruptID != act.interrupt {
			b.finishButton(ctx, channel, ts, "Already handled.")
			return
		}
		req.Reason, req.Text = "ask_user", act.answer
		done = fmt.Sprintf("Chosen by <@%s>: %s", user, act.answer)
	} else {
		if th.PendingApproval == nil || th.PendingApproval["id"] != act.interrupt {
			b.mu.Lock()
			b.markCleared(act)
			b.mu.Unlock()
			b.finishButton(ctx, channel, ts, "Already handled.")
			return
		}
		req.Reason, req.Decision = client.ReasonToolApproval, client.DecisionDeny
		done = "Denied."
		if act.approve {
			req.Decision, done = client.DecisionApprove, "Approved."
		}
	}
	run, err := cl.Resume(ctx, act.thread, req)
	if err != nil {
		_ = b.send(ctx, dest, "That did not work.", nil)
		return
	}
	b.mu.Lock()
	delete(b.actions, key)
	b.markCleared(act)
	b.mu.Unlock()
	caller := Caller{Login: act.login, Actor: actor}
	detail := map[string]any{"decision": req.Decision, "via": "slack"}
	kind := "approval.slack"
	if act.question {
		detail, kind = map[string]any{"answer": act.answer, "via": "slack"}, "answer.slack"
	}
	b.s.note(caller, act.thread, kind, detail, FeedEvent{Type: "message.sent"})
	if b.s.sup != nil && b.s.sup.isSupervisorThread(ctx, act.thread) {
		b.markRun(run.ID, dest)
	}
	b.s.AfterRun(caller, run, "run.resume", detail)
	b.finishButton(ctx, channel, ts, done)
}

// mayAct tells whether the Slack user may act on the thread behind a button, and as which account.
func (b *slackBridge) mayAct(ctx context.Context, slackUser string, act slackAction) (string, bool) {
	cn, err := b.s.team.FindConnector(ctx, connectorSlack, slackUser)
	if err != nil {
		return "", false
	}
	if cn.Login == act.login {
		return cn.Login, true
	}
	if act.project != "" {
		if role, err := b.s.team.MemberRole(ctx, act.project, cn.Login); err == nil && store.RoleAtLeast(role, store.RoleMember) {
			return cn.Login, true
		}
	}
	return "", false
}

// finishButton replaces the message that carried the buttons.
func (b *slackBridge) finishButton(ctx context.Context, channel, ts, text string) {
	_ = b.sl.call(ctx, "chat.update", map[string]any{"channel": channel, "ts": ts, "text": text, "blocks": []any{}}, nil)
}

// ---- outgoing ----

// slackText turns the assistant's markdown into Slack's mrkdwn.
func slackText(s string) string {
	s = slackLink.ReplaceAllString(s, "<$2|$1>")
	s = slackHeading.ReplaceAllString(s, "*$1*")
	s = slackBold.ReplaceAllString(s, "*$1*")
	return s
}

var (
	slackLink    = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^)\s]+)\)`)
	slackHeading = regexp.MustCompile(`(?m)^#{1,6}\s+(.+?)\s*$`)
	slackBold    = regexp.MustCompile(`\*\*(.+?)\*\*`)
)

// send posts text (split to fit Slack) and, on the last part, the blocks (buttons).
func (b *slackBridge) send(ctx context.Context, d slackDest, text string, blocks []any) error {
	_, err := b.sendTS(ctx, d, text, blocks)
	return err
}

// sendTS is send, answering the timestamp (the id) of the last message posted.
func (b *slackBridge) sendTS(ctx context.Context, d slackDest, text string, blocks []any) (string, error) {
	text = strings.TrimSpace(slackText(text))
	if text == "" {
		text = "(empty)"
	}
	runes := []rune(text)
	for len(runes) > 3500 {
		if _, err := b.post(ctx, d, string(runes[:3500]), nil); err != nil {
			return "", err
		}
		runes = runes[3500:]
	}
	return b.post(ctx, d, string(runes), blocks)
}

func (b *slackBridge) post(ctx context.Context, d slackDest, text string, blocks []any) (string, error) {
	p := map[string]any{"channel": d.channel, "text": text, "unfurl_links": false}
	if d.threadTS != "" {
		p["thread_ts"] = d.threadTS
	}
	if blocks != nil {
		p["blocks"] = blocks
	}
	var out struct {
		TS string `json:"ts"`
	}
	err := b.sl.call(ctx, "chat.postMessage", p, &out)
	if err != nil {
		slog.Warn("slack: could not post a message", "channel", d.channel, "error", err)
	}
	return out.TS, err
}

// send on the server's side: a direct message to a Slack user.
func (sk *slackBridge) dm(ctx context.Context, user, text string) error {
	return sk.send(ctx, slackDest{channel: user}, text, nil)
}

func (b *slackBridge) onFinished(ctx context.Context, ev FeedEvent) {
	if b.s.sup == nil {
		return
	}
	if b.s.sup.isSupervisorThread(ctx, ev.ThreadID) {
		if cn, err := b.s.team.GetConnector(ctx, ev.owner, connectorSlack); err == nil {
			b.dropStaleButtons(ctx, cn.Login, ev.ThreadID)
		}
		dest, ok := b.takeRun(ev.RunID)
		if !ok {
			return // a web chat: the answer is on screen
		}
		quiet := b.takeQuiet(ev.RunID)
		cn, err := b.s.team.GetConnector(ctx, ev.owner, connectorSlack)
		if err != nil {
			return
		}
		b.assistantResult(ctx, ev, *cn, dest, quiet)
		return
	}
	what, ok := attentionEvent(ev)
	if !ok {
		return
	}
	b.announce(ctx, ev, what)
}

// sendApproval puts the thread's pending approval to the user with buttons that decide it.
func (b *slackBridge) sendApproval(ctx context.Context, cn store.Connector, th *client.Thread, dest slackDest) {
	login := cn.Login
	id, _ := th.PendingApproval["id"].(string)
	tool, _ := th.PendingApproval["toolName"].(string)
	preview, _ := th.PendingApproval["toolInputPreview"].(string)
	yes := b.addAction(slackAction{login: login, thread: th.ID, interrupt: id, approve: true})
	no := b.addAction(slackAction{login: login, thread: th.ID, interrupt: id})
	text := fmt.Sprintf("I want to run %s:\n```%s```", tool, clip(strings.ReplaceAll(preview, "```", "'''"), 1500))
	yesLabel, noLabel := "Approve", "Deny"
	if t, ok := b.s.confirmText(ctx, login, tool, preview); ok {
		text, yesLabel, noLabel = t, "Confirm", "Cancel"
	}
	blocks := []any{
		map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": clip(text, 2900)}},
		map[string]any{"type": "actions", "elements": []any{
			map[string]any{"type": "button", "action_id": "approve", "style": "primary", "text": map[string]any{"type": "plain_text", "text": yesLabel}, "value": "ap:" + yes},
			map[string]any{"type": "button", "action_id": "deny", "style": "danger", "text": map[string]any{"type": "plain_text", "text": noLabel}, "value": "ap:" + no},
		}},
	}
	if dest.threadTS != "" { // a mention in a channel: the request itself goes to the direct messages
		_ = b.send(ctx, dest, "I need your approval for this; I sent it to you in a direct message.", nil)
	}
	ts, _ := b.sendTS(ctx, slackDest{channel: cn.Account}, text, blocks)
	if ts != "" {
		b.mu.Lock()
		for _, k := range []string{yes, no} {
			if a, ok := b.actions[k]; ok {
				a.channel, a.ts = cn.Account, ts
				b.actions[k] = a
			}
		}
		b.mu.Unlock()
	}
}

// markCleared notes that the prompt of act was rewritten (b.mu held): its other button is not edited again.
func (b *slackBridge) markCleared(act slackAction) {
	if act.ts == "" {
		return
	}
	for k, a := range b.actions {
		if a.channel == act.channel && a.ts == act.ts {
			a.ts = ""
			b.actions[k] = a
		}
	}
}

// dropStaleButtons takes the buttons away from the prompts of a thread whose approval was decided somewhere else
// (the web app, another chat): they would only answer "Already handled".
func (b *slackBridge) dropStaleButtons(ctx context.Context, login, thread string) {
	th, err := b.assistantClient(login).GetThread(ctx, thread)
	if err != nil {
		return
	}
	pending, _ := th.PendingApproval["id"].(string)
	type target struct{ channel, ts string }
	var stale []target
	b.mu.Lock()
	for k, a := range b.actions {
		if a.thread != thread || a.ts == "" || a.question || (th.PendingApproval != nil && a.interrupt == pending) {
			continue
		}
		if t := (target{a.channel, a.ts}); !slices.Contains(stale, t) { // one prompt, two buttons
			stale = append(stale, t)
		}
		delete(b.actions, k)
	}
	b.mu.Unlock()
	for _, t := range stale {
		b.finishButton(ctx, t.channel, t.ts, "Decided elsewhere.")
	}
}

// assistantResult relays how an assistant run ended: its approval (with buttons, in a direct message), its question,
// or its answer (not when quiet: the watcher's batch was already sent).
func (b *slackBridge) assistantResult(ctx context.Context, ev FeedEvent, cn store.Connector, dest slackDest, quiet bool) {
	login := cn.Login
	th, err := b.assistantClient(login).GetThread(ctx, ev.ThreadID)
	if err != nil {
		return
	}
	switch {
	case th.PendingApproval != nil:
		id, _ := th.PendingApproval["id"].(string)
		if b.markTold(id) {
			return
		}
		b.sendApproval(ctx, cn, th, dest)
	case th.PendingQuestion != nil:
		text, blocks := b.questionMessage(slackAction{login: login, thread: ev.ThreadID}, th.PendingQuestion, "", "Or just reply to me with your own answer.")
		_ = b.send(ctx, dest, text, blocks)
	case quiet:
	default:
		for i := len(th.Messages) - 1; i >= 0; i-- {
			if m := th.Messages[i]; m.Role == store.RoleAssistant && strings.TrimSpace(m.Content) != "" {
				_ = b.send(ctx, dest, m.Content, nil)
				return
			}
			if th.Messages[i].Role == store.RoleUser && th.Messages[i].Author != nil && th.Messages[i].Author.Kind != store.AuthorSystem {
				break
			}
		}
		if ev.Status == "failed" {
			_ = b.send(ctx, dest, "That run failed.", nil)
		}
	}
}
