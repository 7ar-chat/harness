package product

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/workflows"
)

// Onboarding: what the first-run wizard of the web UI needs. It asks whether a model provider is usable, lets an
// administrator connect one (the same three steps as the terminal's home screen: pick a provider, paste a key,
// choose a model), and seeds a demo project whose workflow runs with no API key (a script step in the sandbox and a
// human approval gate).
//
//	GET  /api/onboarding                               → OnboardingStatus
//	POST /api/onboarding/provider/models {provider,apiKey?}      → {models}            (may configure; the key is not stored)
//	POST /api/onboarding/provider {provider,apiKey?,model?}      → ConnectResult       (may configure; the key is stored)
//	POST /api/onboarding/demo {start?}                 → DemoResult             (idempotent: one demo project per person)
//
// The model routes answer 501 when the command gave no ModelSetup, and 403 to a caller who may not configure the
// server (see mayConfigure). The demo answers 501 without workflows.

// ModelSetup is the model provider of the server as the wizard sees and sets it up. The command implements it over
// the configuration files (auth.json, the provider definitions); Options.ModelSetup nil leaves it out.
type ModelSetup interface {
	// Status is the provider and model in use and the providers that can be connected.
	Status(ctx context.Context) ModelStatus
	// Models lists the models provider serves with apiKey ("" uses the stored key). The error must not contain the key.
	Models(ctx context.Context, provider, apiKey string) ([]string, error)
	// Connect stores apiKey for provider ("" keeps the stored one) and makes provider and model the choice of the
	// server. The error must not contain the key.
	Connect(ctx context.Context, provider, apiKey, model string) (ConnectResult, error)
}

// ModelStatus says whether runs can reach a model.
type ModelStatus struct {
	// Configured is true when the active provider has a usable key (or needs none).
	Configured bool   `json:"configured"`
	Provider   string `json:"provider,omitempty"`
	Model      string `json:"model,omitempty"`
	// KeySource says where the key comes from ("env OPENAI_API_KEY", "auth.json"), never the key.
	KeySource string             `json:"keySource,omitempty"`
	Providers []ProviderSnapshot `json:"providers"`
}

// ProviderSnapshot is a provider the wizard offers.
type ProviderSnapshot struct {
	Name    string `json:"name"`
	BaseURL string `json:"baseUrl,omitempty"`
	// HasKey: a key is stored for it already. KeyFrom: where a key that is not stored comes from. NoKey: it needs none.
	HasKey  bool   `json:"hasKey,omitempty"`
	KeyFrom string `json:"keyFrom,omitempty"`
	NoKey   bool   `json:"noKey,omitempty"`
}

// ConnectResult is the answer to a connect.
type ConnectResult struct {
	Provider string `json:"provider"`
	Model    string `json:"model,omitempty"`
	// RestartNeeded: the running server keeps its provider until it restarts (its configuration is fixed once it
	// runs). Hint is what to tell the person who restarts it.
	RestartNeeded bool   `json:"restartNeeded"`
	Hint          string `json:"hint,omitempty"`
}

// OnboardingStatus is what the wizard asks first.
type OnboardingStatus struct {
	// Model is the provider state; nil when the server cannot tell (no ModelSetup).
	Model *ModelStatus `json:"model"`
	// CanConfigure: the caller may connect a provider here.
	CanConfigure bool `json:"canConfigure"`
	// Demo: a demo project can be seeded (workflows are on); DemoRunnable: its run starts here and needs no key (the
	// workflow engine and a sandbox are on). DemoProjectID is the caller's demo project when it exists.
	Demo          bool   `json:"demo"`
	DemoRunnable  bool   `json:"demoRunnable"`
	DemoProjectID string `json:"demoProjectId,omitempty"`
}

// DemoResult is the seeded demo.
type DemoResult struct {
	Project  projectView         `json:"project"`
	Workflow *workflows.Workflow `json:"workflow"`
	// Created is true when this call created the project or the workflow (false: both were there).
	Created bool `json:"created"`
	// Run is the run started by {start:true}; Reason says why none was started.
	Run    *workflows.Run `json:"run,omitempty"`
	Reason string         `json:"reason,omitempty"`
}

// The demo: its names are how a second call finds it.
const (
	DemoProjectName  = "Demo project"
	DemoWorkflowName = "Hello, approvals"
)

// DemoWorkflow is the demo's workflow: a script, a gate for a person, a script. No step needs a model.
func DemoWorkflow(projectID string) workflows.Workflow {
	return workflows.Workflow{
		ProjectID: projectID, Name: DemoWorkflowName, Status: workflows.StatusDraft,
		Description: "A script step, a human approval, then another script. Runs in the sandbox with no model and no API key.",
		Nodes: []workflows.Node{
			{ID: "check", Kind: workflows.KindScript, Title: "Check the environment", Pos: workflows.Pos{X: 40, Y: 40},
				Command: `echo "Hello from the demo workflow." && uname -s && date -u && echo "This step ran in the sandbox: no model, no API key."`},
			{ID: "approve", Kind: workflows.KindGate, Title: "Approve the release", DependsOn: []string{"check"}, Pos: workflows.Pos{X: 280, Y: 40},
				Approvers: []string{"role:member"}},
			{ID: "release", Kind: workflows.KindScript, Title: "Release", DependsOn: []string{"approve"}, Pos: workflows.Pos{X: 520, Y: 40},
				Command: `echo "Approved. Releasing the demo." && echo "Done: a workflow can mix scripts, agents and people."`},
		},
	}
}

func (s *server) routeOnboarding() {
	s.Route("GET /onboarding", s.onboardingStatus)
	s.Route("POST /onboarding/provider/models", s.onboardingModels)
	s.Route("POST /onboarding/provider", s.onboardingConnect)
	s.Route("POST /onboarding/demo", s.onboardingDemo)
}

// mayConfigure: an administrator, or anyone on a server nobody signs in to (a local one: there everyone is the
// person who started it) that names no administrator.
func (s *server) mayConfigure(r *http.Request, c Caller) bool {
	if u, err := s.currentUser(r, c); err == nil && s.isAdmin(u.Login, u.Email) {
		return true
	}
	return len(s.opt.Admins) == 0 && s.opt.OIDC == nil && s.opt.GitHubLogin == nil && s.opt.TrustIdentityHeaders == nil
}

func (s *server) demoRunnable() bool {
	return s.opt.Workflows != nil && s.opt.WorkflowEngine != nil && s.H != nil && s.H.SandboxEnabled()
}

func (s *server) onboardingStatus(w http.ResponseWriter, r *http.Request, c Caller) {
	out := OnboardingStatus{CanConfigure: s.opt.ModelSetup != nil && s.mayConfigure(r, c), Demo: s.opt.Workflows != nil, DemoRunnable: s.demoRunnable()}
	if ms := s.opt.ModelSetup; ms != nil {
		st := ms.Status(r.Context())
		st.Providers = nonNil(st.Providers)
		out.Model = &st
	}
	if out.Demo {
		if p, err := s.findDemo(r.Context(), c.Actor); err == nil && p != nil {
			out.DemoProjectID = p.ID
		}
	}
	writeJSON(w, http.StatusOK, out)
}

type providerBody struct {
	Provider string `json:"provider"`
	APIKey   string `json:"apiKey"`
	Model    string `json:"model"`
}

// modelSetup answers 501 without a ModelSetup and 403 to a caller who may not configure, then decodes the body.
func (s *server) modelSetup(w http.ResponseWriter, r *http.Request, c Caller) (ModelSetup, providerBody, bool) {
	var body providerBody
	if s.opt.ModelSetup == nil {
		writeError(w, http.StatusNotImplemented, "not_implemented", "This server cannot connect a model provider from the browser.")
		return nil, body, false
	}
	if !s.mayConfigure(r, c) {
		writeError(w, http.StatusForbidden, "forbidden", "Only administrators can connect a model provider.")
		return nil, body, false
	}
	if !decode(w, r, &body) {
		return nil, body, false
	}
	body.Provider, body.APIKey, body.Model = strings.TrimSpace(body.Provider), strings.TrimSpace(body.APIKey), strings.TrimSpace(body.Model)
	if body.Provider == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "Pick a provider.")
		return nil, body, false
	}
	return s.opt.ModelSetup, body, true
}

func (s *server) onboardingModels(w http.ResponseWriter, r *http.Request, c Caller) {
	ms, body, ok := s.modelSetup(w, r, c)
	if !ok {
		return
	}
	models, err := ms.Models(r.Context(), body.Provider, body.APIKey)
	if err != nil && len(models) == 0 {
		writeError(w, http.StatusBadGateway, "provider_error", "Could not list the models: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": nonNil(models)})
}

func (s *server) onboardingConnect(w http.ResponseWriter, r *http.Request, c Caller) {
	ms, body, ok := s.modelSetup(w, r, c)
	if !ok {
		return
	}
	res, err := ms.Connect(r.Context(), body.Provider, body.APIKey, body.Model)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err := s.team.Audit(r.Context(), store.AuditEntry{Actor: c.Actor, Action: "model.connect", Detail: map[string]any{"provider": res.Provider, "model": res.Model}}); err != nil {
		slog.Warn("onboarding: audit failed", "error", err)
	}
	writeJSON(w, http.StatusOK, res)
}

// findDemo is the caller's demo project: one they own with the demo's name (nil when there is none).
func (s *server) findDemo(ctx context.Context, login string) (*store.Project, error) {
	list, err := s.team.ListProjects(ctx, login)
	if err != nil {
		return nil, err
	}
	for _, p := range list {
		if p.Role == store.RoleOwner && p.Name == DemoProjectName {
			return &p.Project, nil
		}
	}
	return nil, nil
}

func (s *server) onboardingDemo(w http.ResponseWriter, r *http.Request, c Caller) {
	if s.opt.Workflows == nil {
		writeError(w, http.StatusNotImplemented, "not_implemented", "The demo needs workflows, which this server does not serve.")
		return
	}
	var body struct {
		Start bool `json:"start"`
	}
	if !decode(w, r, &body) {
		return
	}
	ctx := r.Context()
	res := DemoResult{}
	p, err := s.findDemo(ctx, c.Actor)
	if err != nil {
		fail(w, err)
		return
	}
	if p == nil {
		if p, err = s.team.CreateProject(ctx, store.Project{Name: DemoProjectName,
			Description: "A demo of a workflow with a script step and a human approval. It needs no API key."}, c.Actor); err != nil {
			fail(w, err)
			return
		}
		res.Created = true
		s.note(Caller{Actor: c.Actor, ProjectID: p.ID}, "", "project.create", map[string]any{"name": p.Name, "demo": true}, FeedEvent{Type: "project.changed", affects: c.Actor})
	}
	res.Project = projectView{*p, store.RoleOwner}
	list, err := s.opt.Workflows.List(ctx, p.ID)
	if err != nil {
		workflowFail(w, err)
		return
	}
	for i := range list {
		if list[i].Name == DemoWorkflowName {
			res.Workflow = &list[i]
		}
	}
	if res.Workflow == nil {
		wf, err := s.seedDemoWorkflow(ctx, c, p.ID)
		if err != nil {
			workflowFail(w, err)
			return
		}
		res.Workflow, res.Created = wf, true
	}
	if body.Start {
		switch {
		case s.opt.WorkflowEngine == nil:
			res.Reason = "Workflow runs need the agent factory (FACTORY=1)."
		case s.H == nil || !s.H.SandboxEnabled():
			res.Reason = "Without a sandbox the script steps would need a model: configure a sandbox (SANDBOX_BACKEND) to run the demo with no key."
		case res.Workflow.Status != workflows.StatusPublished:
			res.Reason = "The demo workflow was changed and is not published: publish it to run it."
		default:
			run, err := s.opt.WorkflowEngine.Start(ctx, workflows.StartRequest{ProjectID: p.ID, WorkflowID: res.Workflow.ID, Owner: c.Actor})
			if err != nil {
				workflowFail(w, err)
				return
			}
			res.Run = run
			s.note(inProject(c, p.ID), "", "workflow.run", map[string]any{"run": run.ID, "workflow": run.WorkflowID}, FeedEvent{Type: "workflow.run", Title: run.WorkflowName, Status: string(run.State)})
		}
	}
	status := http.StatusOK
	if res.Created {
		status = http.StatusCreated
	}
	writeJSON(w, status, res)
}

// seedDemoWorkflow creates the demo workflow in projectID and publishes it.
func (s *server) seedDemoWorkflow(ctx context.Context, c Caller, projectID string) (*workflows.Workflow, error) {
	wf := DemoWorkflow(projectID)
	if err := wf.Check(s.workflowEnv(ctx, c.Actor, projectID)); err != nil {
		return nil, err
	}
	created, err := s.opt.Workflows.Create(ctx, wf, c.Actor)
	if err != nil {
		return nil, err
	}
	next := *created
	next.Status, next.PublishedVersion = workflows.StatusPublished, created.Version+1
	published, err := s.opt.Workflows.Update(ctx, next, c.Actor)
	if err != nil {
		return nil, err
	}
	s.workflowAudit(c, projectID, "workflow.publish", published)
	return published, nil
}
