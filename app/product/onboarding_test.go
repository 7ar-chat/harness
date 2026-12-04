package product

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/7ar-chat/harness/adapters/store/teamstore"
	"github.com/7ar-chat/harness/adapters/store/workflowstore"
	"github.com/7ar-chat/harness/ai/llm/llmtest"
	"github.com/7ar-chat/harness/core/factory"
	"github.com/7ar-chat/harness/core/sandbox"
	"github.com/7ar-chat/harness/core/sandbox/sandboxtest"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/workflows"
	wfengine "github.com/7ar-chat/harness/features/workflows"
)

// fakeSetup is a ModelSetup that records what it was asked.
type fakeSetup struct {
	status    ModelStatus
	connected []string
}

func (f *fakeSetup) Status(context.Context) ModelStatus { return f.status }

func (f *fakeSetup) Models(_ context.Context, provider, key string) ([]string, error) {
	if key == "bad" {
		return nil, errors.New("the provider refused the key")
	}
	return []string{provider + "-small", provider + "-large"}, nil
}

func (f *fakeSetup) Connect(_ context.Context, provider, key, model string) (ConnectResult, error) {
	if provider == "nope" {
		return ConnectResult{}, errors.New("unknown provider")
	}
	f.connected = append(f.connected, provider+"/"+model+"/"+key)
	f.status.Configured, f.status.Provider, f.status.Model = true, provider, model
	return ConnectResult{Provider: provider, Model: model, RestartNeeded: true, Hint: "restart"}, nil
}

type onbRig struct {
	*wfRig
	sb *sandboxtest.HostSandbox
}

// newOnbRig: a team server with workflows; withEngine adds the engine with a sandbox, so command steps run directly.
func newOnbRig(t *testing.T, withEngine bool, prod Options) *onbRig {
	t.Helper()
	tm := teamstore.NewMem()
	for _, l := range []string{"alice", "bob", "root"} {
		if _, err := tm.UpsertUser(context.Background(), store.User{Login: l, Name: l, Email: l + "@x.io"}); err != nil {
			t.Fatal(err)
		}
	}
	o := &onbRig{wfRig: &wfRig{store: workflowstore.NewMem(nil), tasks: &wfTasks{tasks: map[string]*factory.Task{}}},
		sb: sandboxtest.NewHostSandbox("sb1", t.TempDir())}
	prod.Team, prod.Workflows = tm, o.store
	if withEngine {
		o.eng = wfengine.New(wfengine.Options{Store: o.store, Tasks: o.tasks, FlushEvery: 20 * time.Millisecond,
			Sandbox: func(context.Context, workflows.Run, string, string) (sandbox.Sandbox, error) { return o.sb, nil }})
		prod.WorkflowEngine = o.eng
	}
	o.rig = newRig(t, rigOpts{team: true, model: llmtest.New(llmtest.Turn{Chunks: llmtest.Text("ok")}), prod: prod})
	return o
}

func (o *onbRig) settle(runID, node string, want workflows.NodeState) *workflows.Run {
	o.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		got, err := o.eng.Advance(context.Background(), runID)
		if err != nil {
			o.t.Fatal(err)
		}
		if s := got.Step(node); s != nil && s.State == want {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
	got, _ := o.store.GetRun(context.Background(), runID)
	o.t.Fatalf("step %s is %+v, want %s", node, got.Step(node), want)
	return nil
}

func TestOnboardingStatusWithoutModelSetup(t *testing.T) {
	// Arrange
	o := newOnbRig(t, false, Options{})
	var st OnboardingStatus

	// Act
	o.into("GET", "/api/onboarding", "alice", "", 200, &st)

	// Assert: the server cannot tell the provider, nobody configures it, the demo can be seeded but not run
	if st.Model != nil || st.CanConfigure || !st.Demo || st.DemoRunnable || st.DemoProjectID != "" {
		t.Fatalf("status = %+v", st)
	}
	o.into("POST", "/api/onboarding/provider", "alice", `{"provider":"openai","apiKey":"k"}`, 501, nil)
}

func TestOnboardingDemoIsIdempotentAndPerPerson(t *testing.T) {
	// Arrange
	o := newOnbRig(t, false, Options{})

	// Act: seeded twice by alice, once by bob
	var first, second, bobs DemoResult
	o.into("POST", "/api/onboarding/demo", "alice", `{}`, 201, &first)
	o.into("POST", "/api/onboarding/demo", "alice", `{}`, 200, &second)
	o.into("POST", "/api/onboarding/demo", "bob", `{}`, 201, &bobs)

	// Assert: one project and one published workflow for alice, with a script step and a gate
	if !first.Created || second.Created || first.Project.ID != second.Project.ID || first.Workflow.ID != second.Workflow.ID {
		t.Fatalf("first = %+v, second = %+v", first, second)
	}
	if bobs.Project.ID == first.Project.ID {
		t.Fatal("bob got alice's demo project")
	}
	wf := second.Workflow
	if wf.Name != DemoWorkflowName || wf.Status != workflows.StatusPublished || first.Project.Name != DemoProjectName || first.Project.Role != store.RoleOwner {
		t.Fatalf("workflow = %+v, project = %+v", wf, first.Project)
	}
	var kinds []string
	for _, n := range wf.Nodes {
		kinds = append(kinds, string(n.Kind))
	}
	if strings.Join(kinds, ",") != "script,gate,script" {
		t.Fatalf("kinds = %v", kinds)
	}
	var projects []store.ProjectRole
	o.into("GET", "/api/projects", "alice", "", 200, &projects)
	if len(projects) != 1 {
		t.Fatalf("alice has %d projects, want 1", len(projects))
	}
	var list []workflows.Workflow
	o.into("GET", "/api/projects/"+first.Project.ID+"/workflows", "alice", "", 200, &list)
	if len(list) != 1 {
		t.Fatalf("workflows = %d, want 1", len(list))
	}
	var st OnboardingStatus
	o.into("GET", "/api/onboarding", "alice", "", 200, &st)
	if st.DemoProjectID != first.Project.ID {
		t.Fatalf("status demo project = %q, want %q", st.DemoProjectID, first.Project.ID)
	}

	// A deleted demo workflow is seeded again in the same project
	o.into("DELETE", "/api/projects/"+first.Project.ID+"/workflows/"+wf.ID, "alice", "", 204, nil)
	var again DemoResult
	o.into("POST", "/api/onboarding/demo", "alice", `{}`, 201, &again)
	if again.Project.ID != first.Project.ID || again.Workflow.ID == wf.ID {
		t.Fatalf("again = %+v", again)
	}
}

func TestOnboardingDemoStartWithoutEngineSaysWhy(t *testing.T) {
	o := newOnbRig(t, false, Options{})
	var res DemoResult
	o.into("POST", "/api/onboarding/demo", "alice", `{"start":true}`, 201, &res)
	if res.Run != nil || !strings.Contains(res.Reason, "FACTORY") {
		t.Fatalf("res = %+v", res)
	}
}

func TestOnboardingDemoRunsWithNoModelAndWaitsForAPerson(t *testing.T) {
	// Arrange
	o := newOnbRig(t, true, Options{})
	var st OnboardingStatus
	o.into("GET", "/api/onboarding", "alice", "", 200, &st)
	if !st.DemoRunnable {
		t.Fatalf("status = %+v, want a runnable demo", st)
	}

	// Act: seed and start in one call
	var res DemoResult
	o.into("POST", "/api/onboarding/demo", "alice", `{"start":true}`, 201, &res)
	if res.Run == nil {
		t.Fatalf("no run: %+v", res)
	}

	// Assert: the script ran in the sandbox without a task (no model), then the gate waits for alice
	run := o.settle(res.Run.ID, "approve", workflows.NodeWaiting)
	check := run.Step("check")
	if check.State != workflows.NodeDone || !check.Direct || !strings.Contains(check.Log, "Hello from the demo workflow.") {
		t.Fatalf("check step = %+v", check)
	}
	if len(o.tasks.tasks) != 0 {
		t.Fatalf("the demo created %d factory tasks, want none", len(o.tasks.tasks))
	}
	o.into("POST", "/api/workflow-runs/"+res.Run.ID+"/nodes/approve/approve", "alice", `{"comment":"ship it"}`, 200, nil)
	run = o.settle(res.Run.ID, "release", workflows.NodeDone)
	if len(o.tasks.tasks) != 0 || !strings.Contains(run.Step("release").Log, "Releasing the demo") {
		t.Fatalf("release = %+v, tasks = %d", run.Step("release"), len(o.tasks.tasks))
	}
}

func TestOnboardingConnectProvider(t *testing.T) {
	// Arrange: root is the administrator
	fs := &fakeSetup{status: ModelStatus{Providers: []ProviderSnapshot{{Name: "openai"}, {Name: "anthropic", KeyFrom: "env ANTHROPIC_API_KEY"}}}}
	o := newOnbRig(t, false, Options{ModelSetup: fs, Admins: []string{"root"}})

	// Act and assert: everyone sees the state, only the administrator may configure
	var st OnboardingStatus
	o.into("GET", "/api/onboarding", "alice", "", 200, &st)
	if st.Model == nil || st.Model.Configured || len(st.Model.Providers) != 2 || st.CanConfigure {
		t.Fatalf("alice's status = %+v", st)
	}
	o.into("GET", "/api/onboarding", "root", "", 200, &st)
	if !st.CanConfigure {
		t.Fatalf("root's status = %+v", st)
	}
	o.into("POST", "/api/onboarding/provider/models", "alice", `{"provider":"openai","apiKey":"k"}`, 403, nil)
	o.into("POST", "/api/onboarding/provider", "alice", `{"provider":"openai","apiKey":"k"}`, 403, nil)

	var models struct{ Models []string }
	o.into("POST", "/api/onboarding/provider/models", "root", `{"provider":"openai","apiKey":"k"}`, 200, &models)
	if strings.Join(models.Models, ",") != "openai-small,openai-large" {
		t.Fatalf("models = %v", models.Models)
	}
	o.into("POST", "/api/onboarding/provider/models", "root", `{"provider":"openai","apiKey":"bad"}`, 502, nil)
	o.into("POST", "/api/onboarding/provider", "root", `{"provider":" "}`, 400, nil)
	o.into("POST", "/api/onboarding/provider", "root", `{"provider":"nope","apiKey":"k"}`, 400, nil)

	var res ConnectResult
	o.into("POST", "/api/onboarding/provider", "root", `{"provider":"openai","apiKey":" k1 ","model":"openai-large"}`, 200, &res)
	if !res.RestartNeeded || res.Provider != "openai" || res.Model != "openai-large" {
		t.Fatalf("res = %+v", res)
	}
	if strings.Join(fs.connected, ";") != "openai/openai-large/k1" {
		t.Fatalf("connected = %v", fs.connected)
	}
}

func TestOnboardingLocalServerWithoutAdminsMayConfigure(t *testing.T) {
	o := newOnbRig(t, false, Options{ModelSetup: &fakeSetup{}})
	var st OnboardingStatus
	o.into("GET", "/api/onboarding", "alice", "", 200, &st)
	if !st.CanConfigure || st.Model == nil || st.Model.Providers == nil {
		t.Fatalf("status = %+v", st)
	}
}
