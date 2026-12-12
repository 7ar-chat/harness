package product

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/7ar-chat/harness/adapters/store/factorystore"
	"github.com/7ar-chat/harness/adapters/store/reqstore"
	"github.com/7ar-chat/harness/ai/llm/llmtest"
	"github.com/7ar-chat/harness/core/factory"
	"github.com/7ar-chat/harness/core/requirements"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/work"
	"github.com/7ar-chat/harness/core/workflows"
	"github.com/7ar-chat/harness/features/factory/forge"
	"github.com/7ar-chat/harness/sdk"
)

// ---- state mapping ----

func TestWorkTaskStateMapping(t *testing.T) {
	if readyToMerge != forge.ReadyReason {
		t.Fatalf("readyToMerge drifted from forge.ReadyReason %q", forge.ReadyReason)
	}
	waiting := &store.Thread{PendingApproval: &store.Approval{ID: "a1", ToolName: "bash", ToolInputPreview: "rm -rf build"}}
	asking := &store.Thread{PendingQuestion: &store.PendingQuestion{InterruptID: "q1", Question: "Which branch?"}}
	cases := []struct {
		name  string
		task  factory.Task
		th    *store.Thread
		state work.State
		need  work.NeedKind
	}{
		{"pending", factory.Task{State: factory.StatePending}, nil, work.StateQueued, ""},
		{"ready", factory.Task{State: factory.StateReady}, nil, work.StateQueued, ""},
		{"running", factory.Task{State: factory.StateRunning}, nil, work.StateRunning, ""},
		{"running, approval", factory.Task{State: factory.StateRunning}, waiting, work.StateNeedsYou, work.NeedApproval},
		{"running, question", factory.Task{State: factory.StateRunning}, asking, work.StateNeedsYou, work.NeedAnswer},
		{"review", factory.Task{State: factory.StateReview}, nil, work.StateInReview, ""},
		{"merge", factory.Task{State: factory.StateBlocked, BlockedReason: forge.ReadyReason}, nil, work.StateNeedsYou, work.NeedMerge},
		{"budget", factory.Task{State: factory.StateBlocked, BlockedReason: "budget exhausted: $5.00 spent of $5.00"}, nil, work.StateNeedsYou, work.NeedBudget},
		{"daily budget", factory.Task{State: factory.StateBlocked, BlockedReason: "daily budget exhausted: $50 of $50 in the last 24h0m0s (all projects)"}, nil, work.StateNeedsYou, work.NeedBudget},
		{"repeated", factory.Task{State: factory.StateBlocked, BlockedReason: "failing the same way 3 times: exit 1"}, nil, work.StateNeedsYou, work.NeedRepeatedFailure},
		{"repeated (hook)", factory.Task{State: factory.StateBlocked, BlockedReason: "failed the same way 3 times: boom"}, nil, work.StateNeedsYou, work.NeedRepeatedFailure},
		{"blocked", factory.Task{State: factory.StateBlocked, BlockedReason: "no CI check was reported on abc123"}, nil, work.StateNeedsYou, work.NeedBlocked},
		{"done", factory.Task{State: factory.StateDone}, nil, work.StateDone, ""},
		{"failed", factory.Task{State: factory.StateFailed}, nil, work.StateFailed, ""},
		{"cancelled", factory.Task{State: factory.StateCancelled}, nil, work.StateCancelled, ""},
	}
	for _, c := range cases {
		st, need := taskState(c.task, c.th)
		got := work.NeedKind("")
		if need != nil {
			got = need.Kind
		}
		if st != c.state || got != c.need {
			t.Errorf("%s: %s/%s, want %s/%s", c.name, st, got, c.state, c.need)
		}
	}
	if _, need := taskState(factory.Task{State: factory.StateRunning}, waiting); need.Tool != "bash" || need.Input != "rm -rf build" {
		t.Errorf("approval need = %+v", need)
	}
	if _, need := taskState(factory.Task{State: factory.StateRunning}, asking); need.Question != "Which branch?" {
		t.Errorf("answer need = %+v", need)
	}
}

func TestWorkSessionRequirementAndRunStateMapping(t *testing.T) {
	now := time.Now()
	sessions := []struct {
		th    store.Thread
		state work.State
	}{
		{store.Thread{}, work.StateIdle},
		{store.Thread{ActiveRun: &store.ActiveRun{ID: "r", Status: store.StatusRunning}}, work.StateRunning},
		{store.Thread{ActiveRun: &store.ActiveRun{ID: "r", Status: store.StatusQueued}}, work.StateQueued},
		{store.Thread{PendingApproval: &store.Approval{ToolName: "bash"}}, work.StateNeedsYou},
		{store.Thread{LastRun: &store.LastRun{Status: store.StatusFailed, FinishedAt: &now}}, work.StateNeedsYou},
	}
	for i, c := range sessions {
		if st, _ := sessionState(&c.th); st != c.state {
			t.Errorf("session %d: %s, want %s", i, st, c.state)
		}
	}
	reqs := map[requirements.Status]work.State{
		requirements.StatusBacklog: work.StateQueued, requirements.StatusReady: work.StateQueued, requirements.StatusInProgress: work.StateRunning,
		requirements.StatusInReview: work.StateInReview, requirements.StatusDone: work.StateDone, requirements.StatusRejected: work.StateCancelled,
	}
	for in, want := range reqs {
		if st, _ := requirementState(requirements.Requirement{Status: in}); st != want {
			t.Errorf("requirement %s: %s, want %s", in, st, want)
		}
	}
	if st, need := requirementState(requirements.Requirement{Status: requirements.StatusInProgress, Flag: "task failed"}); st != work.StateNeedsYou || need.Reason != "task failed" {
		t.Errorf("flagged requirement: %s %+v", st, need)
	}
	gate := workflows.Run{State: workflows.RunRunning, Graph: []workflows.Node{{ID: "ok", Kind: workflows.KindGate, Title: "Ship it?"}},
		Steps: []workflows.NodeRun{{NodeID: "ok", State: workflows.NodeWaiting}}}
	if st, need := runState(gate); st != work.StateNeedsYou || need.Kind != work.NeedGate || need.Reason != "Ship it?" {
		t.Errorf("gate run: %s %+v", st, need)
	}
	for in, want := range map[workflows.RunState]work.State{workflows.RunRunning: work.StateRunning, workflows.RunDone: work.StateDone,
		workflows.RunFailed: work.StateFailed, workflows.RunCancelled: work.StateCancelled, workflows.RunPaused: work.StateNeedsYou} {
		if st, _ := runState(workflows.Run{State: in}); st != want {
			t.Errorf("run %s: %s, want %s", in, st, want)
		}
	}
}

func TestWorkTextSimilarityIsConservative(t *testing.T) {
	ix := newTextIndex([][]string{
		checkTerms("Fix login bug"), checkTerms("Fix signup bug"), checkTerms("Add dark mode to the settings page"),
		checkTerms("Upgrade the database driver"), checkTerms("Fix flaky checkout test"),
	})
	score := func(a, b string) float64 {
		d := newDraftText(a, "")
		return ix.lexical(d, checkTerms(b), checkTerms(b))
	}
	if s := score("Add dark mode to settings page", "Add dark mode to the settings page"); s < checkBlock {
		t.Errorf("same work scored %.2f", s)
	}
	if s := score("Fix login bug", "Fix signup bug"); s >= checkBlock {
		t.Errorf("different bugs scored %.2f (would block)", s)
	}
	if s := score("Upgrade the database driver", "Add dark mode to the settings page"); s >= checkRelated {
		t.Errorf("unrelated work scored %.2f", s)
	}
	if got := checkTerms("Releasing the releases, released!"); strings.Join(got, " ") != "releas releas releas" {
		t.Errorf("stems = %v", got)
	}
}

// ---- the service over a team server ----

// workEnv is a team server with the factory, requirements and memory: alice owns "api", bob is a member, carol a
// viewer, dave an outsider.
type workEnv struct {
	*rig
	tm      *cnFaultTeam
	reqs    *reqstore.Mem
	f       *harness.Factory
	hooks   *FactoryHooks
	project string
	judged  []string
	locker  recordingLocker
	mu      sync.Mutex
}

func newWorkEnv(t *testing.T, judge WorkJudge, gk work.Gatekeeper) *workEnv {
	t.Helper()
	e := &workEnv{tm: newCnFaultTeam(), reqs: reqstore.NewMem(nil)}
	cnUsers(t, e.tm, "alice", "bob", "carol", "dave")
	e.hooks = &FactoryHooks{Team: e.tm}
	esc := &FactoryEscalator{}
	fo := harness.FactoryOptions{
		Store: factorystore.NewMem(nil), PollEvery: time.Hour, Escalator: esc,
		OnSpawn: e.hooks.OnSpawn, OnTaskState: e.hooks.OnTaskState, BeforeTriggerTask: e.hooks.BeforeTriggerTask, LockTriggerTask: e.hooks.LockCreations, Backoff: func(int) time.Duration { return 0 },
	}
	if judge != nil {
		inner := judge
		judge = func(ctx context.Context, system, prompt string) (string, error) {
			e.mu.Lock()
			e.judged = append(e.judged, prompt)
			e.mu.Unlock()
			return inner(ctx, system, prompt)
		}
	}
	prod := Options{Team: e.tm, Requirements: e.reqs, SecretKey: cnKey, Factory: FactoryOptions{Escalator: esc, Hooks: e.hooks}, WorkJudge: judge, WorkGatekeeper: gk, CreationLocker: &e.locker}
	model := llmtest.NewFunc(func(c llmtest.Call) llmtest.Turn { return llmtest.Turn{Chunks: llmtest.Text("ok")} })
	e.rig = newRig(t, rigOpts{team: true, model: model, prod: prod, env: map[string]string{"LLM_DEFAULT_MODEL": "gpt-test"},
		mod: func(ho *harness.Options) {
			ho.Features = append([]harness.Feature{harness.Sandbox(), harness.Plan()}, harness.Memory(), RequirementsFeature(e.reqs), harness.FactoryFeature(fo))
			ho.MemoryKey = MemoryKey(e.tm)
		}})
	if e.f = e.h.FactoryOf(); e.f == nil {
		t.Fatal("no factory")
	}
	e.project = e.json("POST", "/api/projects", "alice", `{"name":"api"}`, 201)["id"].(string)
	e.json("PUT", "/api/projects/"+e.project+"/members/bob", "alice", `{"role":"member"}`, 204)
	e.json("PUT", "/api/projects/"+e.project+"/members/carol", "alice", `{"role":"viewer"}`, 204)
	return e
}

func (e *workEnv) task(user, title, spec string, want int) map[string]any {
	e.t.Helper()
	return e.json("POST", "/api/projects/"+e.project+"/tasks", user, fmt.Sprintf(`{"title":%q,"spec":%q}`, title, spec), want)
}

func (e *workEnv) draft(title, body string) string {
	return fmt.Sprintf(`{"projectId":%q,"kind":"task","title":%q,"body":%q}`, e.project, title, body)
}

func relatedOf(t *testing.T, m map[string]any) (string, []map[string]any) {
	t.Helper()
	res := m
	if r, ok := m["related"].(map[string]any); ok {
		res = r
	}
	var out []map[string]any
	for _, x := range res["related"].([]any) {
		out = append(out, x.(map[string]any))
	}
	return res["verdict"].(string), out
}

func TestWorkVisibilityAndRoles(t *testing.T) {
	e := newWorkEnv(t, nil, nil)
	tid := e.task("bob", "Add rate limiting to the public API", "Limit each key to 100 requests a minute.", 201)["id"].(string)
	path := "/api/work/task/" + tid

	// Members and viewers see it; an outsider does not know it exists.
	for _, u := range []string{"alice", "bob", "carol"} {
		d := e.json("GET", path, u, "", 200)
		if d["owner"] != "bob" || d["url"] != "/p/"+e.project+"?tab=tasks&task="+tid || d["spec"] != "Limit each key to 100 requests a minute." {
			t.Fatalf("%s sees %v", u, d)
		}
	}
	e.json("GET", path, "dave", "", 404)
	if d := e.json("GET", path, "carol", "", 200); len(d["actions"].([]any)) != 0 {
		t.Fatalf("a viewer is offered %v", d["actions"])
	}
	if d := e.json("GET", path, "bob", "", 200); !strings.Contains(fmt.Sprint(d["actions"]), "cancel") {
		t.Fatalf("a member is offered %v", d["actions"])
	}
	// The project's list: everyone of the project sees the task, the outsider sees nothing of it.
	list := func(u, q string) []any { return e.json("GET", "/api/work"+q, u, "", 200)["items"].([]any) }
	if n := len(list("carol", "?project="+e.project+"&kind=task")); n != 1 {
		t.Fatalf("carol lists %d tasks", n)
	}
	e.json("GET", "/api/work?project="+e.project, "dave", "", 404)
	for _, it := range list("dave", "") {
		if it.(map[string]any)["projectId"] == e.project {
			t.Fatalf("dave lists %v", it)
		}
	}
	// A viewer acting is refused; a member acts.
	e.json("POST", path+"/act", "carol", `{"kind":"cancel"}`, 403)
	e.json("POST", path+"/act", "dave", `{"kind":"cancel"}`, 404)
	if it := e.json("POST", path+"/act", "bob", `{"kind":"cancel"}`, 200); it["state"] != "cancelled" {
		t.Fatalf("after cancel: %v", it)
	}
	// Closed work is listed on request only.
	if n := len(list("bob", "?project="+e.project+"&kind=task")); n != 0 {
		t.Fatalf("a cancelled task is listed as open (%d)", n)
	}
	if n := len(list("bob", "?project="+e.project+"&kind=task&closed=1")); n != 1 {
		t.Fatalf("closed=1 lists %d tasks", n)
	}

	// A personal session is its owner's alone.
	sid := e.newThread("alice")
	if d := e.json("GET", "/api/work/session/"+sid, "alice", "", 200); d["state"] != "idle" || d["url"] != "/t/"+sid {
		t.Fatalf("alice's session: %v", d)
	}
	e.json("GET", "/api/work/session/"+sid, "bob", "", 404)
	e.json("POST", "/api/work/session/"+sid+"/act", "bob", `{"kind":"steer","text":"hi"}`, 404)
}

func TestWorkCheckInProgressClearAndTheConflictFlow(t *testing.T) {
	e := newWorkEnv(t, nil, nil)
	e.task("bob", "Add dark mode to the settings page", "Users want a dark theme for the settings page.", 201)

	// The same work again is a duplicate, with a human line about who is on it.
	verdict, rel := relatedOf(t, e.json("POST", "/api/work/check", "alice", e.draft("Add dark mode to settings page", "A dark theme for settings."), 200))
	if verdict != "duplicate" || rel[0]["relation"] != "in_progress" || !strings.HasPrefix(rel[0]["why"].(string), "Bob's task, ") {
		t.Fatalf("check: %s %v", verdict, rel)
	}
	// Unrelated work is clear and needs no token.
	res := e.json("POST", "/api/work/check", "alice", e.draft("Rotate the TLS certificates of the gateway", "They expire in May."), 200)
	if res["verdict"] != "clear" || res["token"] != nil {
		t.Fatalf("clear check: %v", res)
	}
	e.json("POST", "/api/work/check", "dave", e.draft("x y", "z"), 404)

	// The web's new task: 409 with what was found, then created with the token.
	conflict := e.task("alice", "Add dark mode to settings page", "A dark theme for settings.", 409)
	if conflict["error"].(map[string]any)["code"] != "related_work" {
		t.Fatalf("conflict: %v", conflict)
	}
	token := conflict["related"].(map[string]any)["token"].(string)
	// The token acknowledges exactly that draft: not another text, not another verdict.
	other := fmt.Sprintf(`{"title":"Add dark mode to the settings page now","spec":"Dark theme for the settings page.","acknowledged":%q}`, token)
	e.json("POST", "/api/projects/"+e.project+"/tasks", "alice", other, 409)
	same := fmt.Sprintf(`{"title":"Add dark mode to settings page","spec":"A dark theme for settings.","acknowledged":%q}`, token)
	e.json("POST", "/api/projects/"+e.project+"/tasks", "alice", same, 201)

	// POST /api/work creates through the same check (and the same token).
	d := e.draft("Add dark mode to settings page", "A dark theme for settings.")
	c := e.json("POST", "/api/work", "bob", d, 409)
	tok := c["related"].(map[string]any)["token"].(string)
	if tok != token {
		t.Fatalf("the token of the same draft and verdict changed")
	}
	acked := strings.TrimSuffix(d, "}") + `,"acknowledged":` + strconv.Quote(tok) + "}"
	it := e.json("POST", "/api/work", "bob", acked, 201)
	if it["kind"] != "task" || it["owner"] != "bob" || it["via"] != "web" {
		t.Fatalf("created: %v", it)
	}
	e.json("POST", "/api/work", "carol", e.draft("Write the changelog", "For 2.0."), 403)

	// A new requirement goes through the check too.
	e.json("POST", "/api/projects/"+e.project+"/requirements", "bob", `{"title":"Add dark mode to settings page","body":"theme"}`, 409)
	e.json("POST", "/api/projects/"+e.project+"/requirements", "bob", `{"title":"Export invoices as CSV","body":"monthly"}`, 201)
}

func TestWorkCheckFindsWorkDoneByAMergedPullRequest(t *testing.T) {
	e := newWorkEnv(t, nil, nil)
	tid := e.task("bob", "Cache the search results in Redis", "Add a Redis cache in front of search.", 201)["id"].(string)
	done := factory.StateDone
	if _, err := e.f.Store.UpdateTask(e.ctx, tid, factory.Patch{State: &done, PR: &factory.PullRequest{Number: 112, URL: "https://github.com/acme/api/pull/112"}}); err != nil {
		t.Fatal(err)
	}
	verdict, rel := relatedOf(t, e.json("POST", "/api/work/check", "alice", e.draft("Cache search results in Redis", "Put Redis in front of search."), 200))
	if verdict != "already_done" || rel[0]["relation"] != "done" || !strings.HasPrefix(rel[0]["why"].(string), "merged in #112 ") {
		t.Fatalf("check: %s %v", verdict, rel)
	}
	if pr := rel[0]["item"].(map[string]any)["pr"].(map[string]any); pr["state"] != "merged" {
		t.Fatalf("pr: %v", pr)
	}
}

func (e *workEnv) decision(text string) {
	e.t.Helper()
	body, _ := json.Marshal(map[string]any{"title": "No IE11", "content": text, "path": "memories/semantic/decisions/2026-03-03-ie11.md"})
	e.json("POST", "/api/memory?project="+e.project, "alice", string(body), 201)
}

func TestWorkCheckDecidedAgainstAsksTheModel(t *testing.T) {
	judge := func(_ context.Context, system, prompt string) (string, error) {
		if !strings.Contains(prompt, "Internet Explorer 11") {
			return `{"against": []}`, nil
		}
		return "```json\n{\"against\": [1]}\n```", nil
	}
	e := newWorkEnv(t, judge, nil)
	e.decision("We decided not to support Internet Explorer 11: no polyfills for IE11 in the web app.")
	draft := e.draft("Support Internet Explorer 11 in the web app", "Add the polyfills IE11 needs.")
	verdict, rel := relatedOf(t, e.json("POST", "/api/work/check", "bob", draft, 200))
	if verdict != "decided_against" || rel[0]["relation"] != "decided_against" || rel[0]["memory"] == nil || !strings.HasPrefix(rel[0]["why"].(string), "decided on ") {
		t.Fatalf("check: %s %v", verdict, rel)
	}
	e.mu.Lock()
	n := len(e.judged)
	e.mu.Unlock()
	if n != 1 {
		t.Fatalf("the model was asked %d times", n)
	}
	// Unrelated work never reaches the model.
	e.json("POST", "/api/work/check", "bob", e.draft("Rotate the TLS certificates of the gateway", "They expire in May."), 200)
	e.mu.Lock()
	n = len(e.judged)
	e.mu.Unlock()
	if n != 1 {
		t.Fatalf("the model was asked about unrelated work")
	}
}

func TestWorkCheckWithoutAModelOnlyReportsADecisionAsSimilar(t *testing.T) {
	e := newWorkEnv(t, nil, nil)
	e.decision("We decided not to support Internet Explorer 11: no polyfills for IE11 in the web app.")
	verdict, rel := relatedOf(t, e.json("POST", "/api/work/check", "bob", e.draft("Support Internet Explorer 11 in the web app", "Add the polyfills IE11 needs."), 200))
	if verdict != "related" || rel[0]["relation"] != "similar" || rel[0]["memory"] == nil {
		t.Fatalf("check: %s %v", verdict, rel)
	}
}

// fakeGatekeeper allows answers and safe approvals; it records what it was asked.
type fakeGatekeeper struct {
	mu    sync.Mutex
	asked []work.ActionKind
}

func (g *fakeGatekeeper) AllowRemote(_ context.Context, _ work.Actor, d work.Detail, a work.Action) error {
	g.mu.Lock()
	g.asked = append(g.asked, a.Kind)
	g.mu.Unlock()
	if a.Kind == work.ActMerge || a.Kind == work.ActRaiseBudget {
		return fmt.Errorf("%w: open %s", work.ErrWebOnly, d.URL)
	}
	return nil
}

func TestWorkRemoteActionsNeedTheGatekeeper(t *testing.T) {
	e := newWorkEnv(t, nil, nil)
	tid := e.task("bob", "Tune the connection pool", "Raise the pool to 50.", 201)["id"].(string)
	blocked, reason := factory.StateBlocked, "budget exhausted: $5.00 spent of $5.00"
	if _, err := e.f.Store.UpdateTask(e.ctx, tid, factory.Patch{State: &blocked, BlockedReason: &reason}); err != nil {
		t.Fatal(err)
	}
	s := e.server()
	ref := work.Ref{Kind: work.KindTask, ID: tid}
	chat := work.Actor{Login: "bob", Channel: work.ChannelTelegram}

	// Without a gatekeeper: a budget cannot be raised from a chat; the need says so.
	_, err := s.work.Act(e.ctx, chat, ref, work.Action{Kind: work.ActRaiseBudget, Budget: &work.Budget{MaxUSD: 20}})
	if !errors.Is(err, work.ErrWebOnly) {
		t.Fatalf("raise budget from telegram: %v", err)
	}
	d, err := s.work.Get(e.ctx, chat, ref)
	if err != nil || d.Need == nil || d.Need.Kind != work.NeedBudget || d.Need.Remote || d.Need.RemoteWhy == "" {
		t.Fatalf("detail: %+v %v", d.Need, err)
	}
	// From the web it works.
	if _, err := s.work.Act(e.ctx, work.Actor{Login: "bob", Channel: work.ChannelWeb}, ref, work.Action{Kind: work.ActRaiseBudget, Budget: &work.Budget{MaxUSD: 20}}); err != nil {
		t.Fatalf("raise budget from the web: %v", err)
	}
	if got, _ := e.f.Tasks.Get(e.ctx, tid); got.Budget.MaxUSD != 20 {
		t.Fatalf("budget = %+v", got.Budget)
	}

	// With a gatekeeper, it is asked for every remote action, and its refusal stands.
	gk := &fakeGatekeeper{}
	s.opt.WorkGatekeeper = gk
	if _, err := e.f.Store.UpdateTask(e.ctx, tid, factory.Patch{State: &blocked, BlockedReason: &reason}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.work.Act(e.ctx, chat, ref, work.Action{Kind: work.ActRaiseBudget, Budget: &work.Budget{MaxUSD: 40}}); !errors.Is(err, work.ErrWebOnly) {
		t.Fatalf("gatekeeper refusal: %v", err)
	}
	if _, err := s.work.Act(e.ctx, chat, ref, work.Action{Kind: work.ActRetry, Text: "try a smaller pool"}); err != nil {
		t.Fatalf("retry from telegram: %v", err)
	}
	gk.mu.Lock()
	asked := fmt.Sprint(gk.asked)
	gk.mu.Unlock()
	if !strings.Contains(asked, "raise_budget") || !strings.Contains(asked, "retry") {
		t.Fatalf("the gatekeeper was asked %s", asked)
	}
	// A viewer acting from a chat is refused before the gatekeeper.
	if _, err := s.work.Act(e.ctx, work.Actor{Login: "carol", Channel: work.ChannelMCP}, ref, work.Action{Kind: work.ActCancel}); !errors.Is(err, work.ErrForbidden) {
		t.Fatalf("viewer: %v", err)
	}
}

func TestInvestigateCreatesAFactoryTask(t *testing.T) {
	e := newWorkEnv(t, nil, nil)
	body := `{"kind":"linear_issue","repo":"acme","id":"ENG-9","title":"Search times out on long queries","body":"p99 is 9s","url":"https://linear.app/acme/issue/ENG-9"}`
	inv := e.json("POST", "/api/projects/"+e.project+"/intake/investigate", "bob", body, 201)
	tid, _ := inv["taskId"].(string)
	if tid == "" || inv["sessionId"] != nil {
		t.Fatalf("investigate: %v", inv)
	}
	task, err := e.f.Tasks.Get(e.ctx, tid)
	if err != nil || task.Owner != "bob" || task.Source.Kind != "intake" || !strings.Contains(task.Spec, "Investigate issue ENG-9") {
		t.Fatalf("task: %+v %v", task, err)
	}
	req := inv["requirement"].(map[string]any)
	if req["status"] != "in_progress" || fmt.Sprint(req["taskIds"]) != "["+tid+"]" {
		t.Fatalf("requirement: %v", req)
	}
	if it := e.json("GET", "/api/work/task/"+tid, "carol", "", 200); it["via"] != "intake" || it["parentId"] != inv["requirementId"] {
		t.Fatalf("item: %v", it)
	}
	// Investigating it again finds bob's task.
	c := e.json("POST", "/api/projects/"+e.project+"/intake/investigate", "alice", body, 409)
	if v, rel := relatedOf(t, c); v != "duplicate" || rel[0]["item"].(map[string]any)["id"] != tid {
		t.Fatalf("again: %s %v", v, rel)
	}
}

func TestTriggerTasksAreCheckedOncePerDelivery(t *testing.T) {
	e := newWorkEnv(t, nil, nil)
	tid := e.task("bob", "Upgrade the Postgres driver to v5", "Move to pgx v5.", 201)["id"].(string)
	ctx := e.ctx
	webhook := factory.Task{ProjectID: e.project, Owner: "alice", Title: "Upgrade the Postgres driver to v5", Spec: "Issue #5: move to pgx v5.",
		Source: factory.Source{Kind: factory.SourceGitHub, Key: "github:issue:acme/api#5:tr1", URL: "https://github.com/acme/api/issues/5"}}
	for i := 0; i < 2; i++ { // a redelivery is recorded once
		if e.hooks.BeforeTriggerTask(ctx, webhook) {
			t.Fatalf("the duplicate trigger task was allowed")
		}
	}
	evs, _ := e.f.Store.ListEvents(ctx, tid, 100)
	notes := 0
	for _, ev := range evs {
		if ev.Kind == factory.EventNote && ev.Data["sourceKey"] == webhook.Source.Key {
			notes++
		}
	}
	if notes != 1 {
		t.Fatalf("%d notes on the related task: %+v", notes, evs)
	}
	// Other work is created.
	if !e.hooks.BeforeTriggerTask(ctx, factory.Task{ProjectID: e.project, Owner: "alice", Title: "Translate the onboarding emails", Spec: "To French.",
		Source: factory.Source{Kind: factory.SourceGitHub, Key: "github:issue:acme/api#6:tr1"}}) {
		t.Fatal("unrelated trigger work was refused")
	}
	// A cron trigger's earlier ticks are not "someone on it": running again is its job.
	nightly := factory.Task{ProjectID: e.project, Owner: "alice", Title: "Nightly dependency audit", Spec: "Run the audit.",
		Source: factory.Source{Kind: factory.SourceCron, Key: "cron:nightly:2026-12-05T02:00:00Z"}}
	if _, _, err := e.f.Tasks.Create(ctx, nightly); err != nil {
		t.Fatal(err)
	}
	nightly.Source.Key = "cron:nightly:2026-12-06T02:00:00Z"
	if !e.hooks.BeforeTriggerTask(ctx, nightly) {
		t.Fatal("the next tick of a cron trigger was refused")
	}

	// Through the real scheduler: a due trigger whose task duplicates open work creates nothing.
	tr, err := e.f.Triggers.Register(ctx, factory.Trigger{ProjectID: e.project, Owner: "alice", Name: "pg", Kind: factory.TriggerCron, Schedule: "@every 1s", Enabled: true,
		Template: factory.Template{Title: "Upgrade the Postgres driver to v5", Spec: "Move to pgx v5."}})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(tr.NextFireAt) + 50*time.Millisecond)
	created, err := e.f.Triggers.Tick(ctx)
	if err != nil || len(created) != 0 {
		t.Fatalf("tick created %v (%v)", created, err)
	}
	if ts, _ := e.f.Tasks.List(ctx, factory.Filter{ProjectID: e.project, Limit: 50}); len(ts) != 2 { // bob's and the nightly tick
		t.Fatalf("%d tasks", len(ts))
	}
}

// server is the product server behind the rig.
func (e *workEnv) server() *server {
	e.t.Helper()
	s := e.hooks.s
	if s == nil {
		e.t.Fatal("the hooks are not bound")
	}
	return s
}

func TestWorkCreateASessionAndSteerIt(t *testing.T) {
	e := newWorkEnv(t, nil, nil)
	d := fmt.Sprintf(`{"projectId":%q,"kind":"session","title":"Explore the caching layer","body":"Map where we cache and why."}`, e.project)
	it := e.json("POST", "/api/work", "bob", d, 201)
	id := it["id"].(string)
	if it["kind"] != "session" || it["owner"] != "bob" || it["url"] != "/t/"+id {
		t.Fatalf("created: %v", it)
	}
	// The first message reached the agent; once it is idle, a member adds to it (a new message as alice).
	deadline := time.Now().Add(10 * time.Second)
	for e.json("GET", "/api/work/session/"+id, "alice", "", 200)["state"] != "idle" {
		if time.Now().After(deadline) {
			t.Fatal("the session never went idle")
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.json("POST", "/api/work/session/"+id+"/act", "alice", `{"kind":"steer","text":"Also look at the CDN."}`, 200)
	e.json("POST", "/api/work/session/"+id+"/act", "alice", `{"kind":"approve"}`, 400) // nothing waits for an approval
	deadline = time.Now().Add(10 * time.Second)
	for {
		d := e.json("GET", "/api/work/session/"+id, "carol", "", 200)
		if strings.Contains(fmt.Sprint(d["recent"]), "Also look at the CDN.") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the message was not delivered: %v", d["recent"])
		}
		time.Sleep(20 * time.Millisecond)
	}
}
