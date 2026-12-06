// Package harness is an embeddable agent harness:
// a ReAct loop (eino) whose tools run in a remote sandbox (OpenSandbox), with
// compaction, steering, skills, artifacts, memory and approvals, streaming
// AG-UI events.
//
// It is a library for hosts that own the user interface: a web server (see
// package httpserver), a TUI or a desktop app. A host builds a Harness, starts
// it and then talks to it with a handful of calls:
//
//	h, _ := harness.New(harness.Options{Config: cfg})
//	go h.Run(ctx)
//	th, _ := h.NewThread(ctx, "alice", "My thread")
//	run, _ := h.Send(ctx, "alice", th.ID, "Make a chart of …", harness.RunOptions{Model: "gpt-5"})
//	for ev := range h.Events(ctx, run.ID, 0) { … }   // AG-UI events
//
// Without Redis and Postgres everything lives in the process (memory store,
// event log and queue); pass Options.Store (store/pgstore) and Options.Infra (redisinfra)
// to share state between processes.
package harness

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/google/uuid"

	"github.com/7ar-chat/harness/adapters/store/memstore"
	"github.com/7ar-chat/harness/ai/llm"
	"github.com/7ar-chat/harness/config"
	"github.com/7ar-chat/harness/core/agui"
	"github.com/7ar-chat/harness/core/roles"
	"github.com/7ar-chat/harness/core/sandbox"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/engine/agent"
	"github.com/7ar-chat/harness/engine/approvals"
	"github.com/7ar-chat/harness/engine/eventlog"
	"github.com/7ar-chat/harness/engine/queue"
	"github.com/7ar-chat/harness/engine/runtime"
	"github.com/7ar-chat/harness/engine/tools"
	"github.com/7ar-chat/harness/features/artifacts"
	"github.com/7ar-chat/harness/features/artifacts/workspace"
	"github.com/7ar-chat/harness/features/browsersandbox"
	"github.com/7ar-chat/harness/features/chatqueue"
	"github.com/7ar-chat/harness/features/documents"
	"github.com/7ar-chat/harness/features/memory"
	"github.com/7ar-chat/harness/features/skills"
)

// Store is the persistence the harness needs: the core store plus the
// sandbox, workspace and catalog extensions. store/memstore and store/pgstore
// implement it.
type Store interface {
	store.Full
	sandbox.Store
	store.WorkspaceGitStore
}

// Options configures a Harness. Only Config is required.
type Options struct {
	// Config is the environment-driven configuration (config.Load).
	Config *config.Config
	// Store persists threads, runs, messages, artifacts, memory… (default: in memory;
	// store/pgstore for Postgres).
	Store Store
	// Models builds the chat models (default: llm.New over llmOptions(Config), the OpenAI-compatible
	// provider, or Anthropic with LLM_PROVIDER=anthropic).
	Models llm.Factory
	// Backend provides the sandboxes. Default: the backend named by
	// SANDBOX_BACKEND (local, opensandbox, none, or one registered with
	// backends.Register), else OpenSandbox when OPENSANDBOX_URL is set, else
	// none: the agent then has no sandbox tools and a prompt that says so.
	Backend sandbox.Backend
	// BrowserBackend provides the browser sandboxes of BROWSER_BACKEND=daytona|e2b|opensandbox. Default: the backend that
	// setting names, built from the configuration (Config.BrowserSandboxConfig).
	BrowserBackend sandbox.Backend
	// Blobs stores artifact contents (default: in the Store).
	Blobs artifacts.Blobs
	// Infra holds the implementations of what several processes share: run
	// queue and control bus, event log, locks, job list, skill installs. Every
	// part is optional and falls back to its in-process version. A host on
	// another transport (NATS, SQS...) injects its own; package redisinfra
	// builds the Redis one. Without it the harness is single-process.
	Infra *Infra
	// Features are the capabilities to install, in order (default: the profile
	// of AGENT_PROFILE: ProfileWork, ProfileCoding or ProfileMinimal). Compose
	// your own list from the constructors (Sandbox(), Memory()...) and your
	// own Features; see README "Features and profiles".
	Features []Feature
	// BuiltinSkills holds <name>/SKILL.md folders (default: skills/skillsfs).
	BuiltinSkills fs.FS
	// ExtraSkills holds more <name>/SKILL.md folders, added after the built-ins
	// and before the user directory (config SKILLS_DIR): the host's own skills.
	ExtraSkills fs.FS
	// Tools are extra tool providers (host-defined tools).
	Tools []tools.Provider
	// Hooks run at the end of every run, after the harness' own.
	Hooks []runtime.Hook
	// Version identifies the host to MCP servers.
	Version string
	// RuntimeID names this process in run ownership (default: hostname-random).
	RuntimeID string
	// MemoryKey, when set, names the memory (the key its entries are stored
	// under) a run of login on threadID reads and writes; "" means login's own.
	// A team host returns "project:<id>" for project threads.
	MemoryKey func(ctx context.Context, login, threadID string) string
	// MemoryUserKey names the user's private layer inside a shared memory ("" for none), MemoryShared
	// says whether a key is a memory shared between people (a project's).
	MemoryUserKey func(ctx context.Context, login, threadID string) string
	MemoryShared  func(key string) bool
	// MCPServers, when set, supplies more MCP servers for each run of login on threadID (a marketplace kept in
	// a database: the servers of the thread's project or of the user). They are merged after the configured
	// ones, are treated as untrusted (config.MCPServer.Untrusted) and need package mcpfeature to be imported.
	MCPServers MCPServersFunc
	// ThreadState keeps the per-thread documents of the queue of waiting messages, the runtime environment and the
	// published artifacts. Default: the one of the Store (Postgres table, a file next to the local store's journal,
	// else memory); a host with several processes on its own store injects a shared one.
	ThreadState store.ThreadStateStore
	// Roles resolves the roles of projects and users: a run can take one on (RunOptions.Role), the delegate tool
	// and factory tasks start sub-agents with them. Nil: only the builtin roles of the delegate catalogue.
	Roles roles.Resolver
	// RunGate, when set, is asked before every run starts (Send): a non-nil error refuses the run and is returned by
	// Send as it is. A host uses it to enforce spend caps (features/usageledger.Gate); user is the login the thread is
	// stored under.
	RunGate func(ctx context.Context, user, threadID string) error
}

// MCPServersFunc returns the MCP servers a run may use besides the configured ones. An error is logged and the run
// continues without them.
type MCPServersFunc func(ctx context.Context, threadID, login string) ([]config.MCPServer, error)

// Harness runs agent runs for any number of users and threads.
type Harness struct {
	cfg       *config.Config
	Store     Store
	Log       eventlog.Log
	Queue     queue.Queue
	Bus       queue.Bus
	Sandboxes sandbox.Manager
	Artifacts *artifacts.Service
	Skills    *skills.Registry
	Workspace *workspace.Service
	Runtime   *runtime.Runtime
	Agent     *agent.Agent
	// Memory is the memory service (nil without the Memory feature).
	Memory *memory.Service
	// Documents is the users' document library (nil unless HARNESS_DOCUMENTS_DIR is set).
	Documents *documents.Service
	// ThreadState holds the per-thread documents (message queue, environment, published artifacts).
	ThreadState store.ThreadStateStore
	// Queued is the queue of messages sent while a reply was running.
	Queued *chatqueue.Queue
	// Browser keeps the browser sandboxes of the conversations (nil unless BROWSER_BACKEND names a sandbox provider).
	Browser *browsersandbox.Manager

	roles        roles.Resolver
	sandboxTools bool
	runGate      func(ctx context.Context, user, threadID string) error
	redo         redoStacks
	factory      *Factory
	threadHooks  threadHooks
	// wfSandboxes and wfStore hold the sandboxes of workflow runs (harness_workflows.go).
	wfSandboxes sandbox.Manager
	wfStore     *memSandboxStore
}

// New wires the harness: the core (store, models, sandboxes, infrastructure,
// agent loop, runtime) and the features of Options.Features (default: the
// profile of AGENT_PROFILE, see ProfileWork, ProfileCoding, ProfileMinimal).
func New(o Options) (*Harness, error) {
	cfg := o.Config
	if cfg == nil {
		return nil, errors.New("harness: Options.Config is required")
	}
	st := o.Store
	if st == nil {
		st = memstore.New()
	}
	if cfg.LLMDiscoverModels {
		// Before the factory is built: it copies the allow-list. A provider that cannot be asked is not fatal,
		// the configured list stands.
		if ids, err := llm.Discover(context.Background(), http.DefaultClient, llmOptions(cfg)); err != nil {
			slog.Warn("model discovery failed; using LLM_MODELS only", "error", err)
		} else {
			cfg.AddModels(ids...)
		}
	}
	models := o.Models
	if models == nil {
		models = llm.New(llmOptions(cfg))
	}
	backend := o.Backend
	if backend == nil {
		var err error
		backend, err = NewSandboxBackend(cfg)
		if err != nil {
			return nil, err
		}
	}
	infra, err := resolveInfra(o, st)
	if err != nil {
		return nil, err
	}
	blobs := o.Blobs
	if blobs == nil {
		blobs = artifacts.PGBlobs{S: st}
	}
	features := o.Features
	if features == nil {
		features = profileOf(cfg)
	}

	ts := o.ThreadState
	if ts == nil {
		var err error
		if ts, err = defaultThreadState(st); err != nil {
			return nil, err
		}
	}
	o.ThreadState = ts
	b := newBuilder(o, cfg, st, models, blobs, infra)
	var coord sandbox.Coordinator
	var locks runtime.Locks
	if infra.Coordinator != nil {
		coord, locks = infra.Coordinator, infra.Coordinator
	}
	var mgr sandbox.Manager = sandbox.NewManager(backend, st, coord, sandbox.ManagerOptions{
		Profile:    cfg.SandboxProfile(),
		MaxPerUser: cfg.MaxSandboxesPerUser, Timeout: cfg.SandboxTimeout(),
		UnhealthyRecreate: time.Duration(cfg.SandboxUnhealthyRecreate) * time.Second,
		OnCreate:          b.onCreate,
	})
	mgr = envManager{Manager: mgr, ts: ts} // a thread creates its sandbox in the environment it chose
	// The command steps of workflow runs have sandboxes of their own, filed in memory (they belong to no conversation).
	wfStore := newMemSandboxStore()
	wfSandboxes := sandbox.NewManager(backend, wfStore, coord, sandbox.ManagerOptions{
		Profile:    cfg.SandboxProfile(),
		MaxPerUser: cfg.MaxSandboxesPerUser, Timeout: cfg.SandboxTimeout(),
		UnhealthyRecreate: time.Duration(cfg.SandboxUnhealthyRecreate) * time.Second,
		OnCreate:          b.onCreate,
	})
	b.Sandboxes = mgr
	if err := b.install(features); err != nil {
		return nil, err
	}

	hs := agentOptions(cfg, st, mgr)
	b.applyTo(&hs)
	if cfg.SandboxEnabled() || backend != nil {
		hs.Spill = tools.SandboxSpiller{Sandboxes: mgr}
	}
	providers := append(append([]tools.Provider{}, b.providers...), o.Tools...)
	var registry tools.Provider = tools.NewRegistry(providers...)
	for _, w := range b.wrappers {
		registry = w(registry)
	}

	h := &Harness{cfg: cfg, Store: st, Log: infra.Log, Queue: infra.Broker, Bus: infra.Broker,
		Sandboxes: mgr, Artifacts: b.Artifacts, Skills: b.Skills, Workspace: b.Workspace, Memory: b.Memory, Documents: b.Documents, Browser: b.BrowserSandboxes, ThreadState: ts, Queued: &chatqueue.Queue{St: ts},
		sandboxTools: b.sandboxTools != nil, roles: o.Roles, runGate: o.RunGate, wfSandboxes: wfSandboxes, wfStore: wfStore}
	h.Agent = &agent.Agent{
		Models: models, Tools: registry, Store: st, Steers: h.Bus,
		MaxSteps: cfg.AgentMaxSteps, MaxToolOutputChars: cfg.AgentMaxToolOutputChars,
		Harness:           hs,
		ModelTimeout:      time.Duration(cfg.LLMTimeout) * time.Second,
		StreamIdleTimeout: cfg.StreamIdle(),
		CallCeiling:       cfg.CallCeiling(),
		StepRetries:       agent.StepRetriesSetting(cfg.LLMStepRetries),
		SpillChars:        cfg.ToolOutputSpillChars,
	}

	id := o.RuntimeID
	if id == "" {
		host, _ := os.Hostname()
		id = host + "-" + uuid.NewString()[:8]
	}
	jobs := append(append([]runtime.Job{}, b.jobs...), runtime.Job{Name: "approval-expiry", Every: time.Minute,
		Run: func(ctx context.Context) error {
			_, err := st.ExpireApprovals(ctx, time.Duration(cfg.ApprovalTTLHours)*time.Hour, "")
			return err
		}})
	h.Runtime = runtime.New(runtime.Options{
		ID: id, Concurrency: cfg.RuntimeConcurrency, ShutdownGrace: time.Duration(cfg.RuntimeShutdownGrace) * time.Second,
		Hooks:  append(append(append([]runtime.Hook{}, b.endOfRun...), queueHook{h: h}), o.Hooks...),
		Purger: b.purger,
		Jobs:   jobs,
	}, st, h.Log, infra.Broker, h.Bus, h.Agent, locks)
	for _, f := range b.ready {
		f(h)
	}
	for _, f := range b.starts {
		go f(context.Background())
	}
	return h, nil
}

// Run consumes queued runs until ctx is done, then lets in-flight runs finish
// (or interrupts them after the shutdown grace).
func (h *Harness) Run(ctx context.Context) error { return h.Runtime.Run(ctx) }

// RunOptions are the per-run settings of Send.
type RunOptions struct {
	// Model is required: an id the Config allows.
	Model string
	// ReasoningEffort is low|medium|high|… ("" for the model's default).
	ReasoningEffort string
	// Skills are skill names requested explicitly for this run.
	Skills []string
	// Interactive makes risky tool calls wait for Approve/Reject.
	Interactive bool
	// MessageID makes Send idempotent for that user message (optional).
	MessageID string
	// Sandbox says whether the run may use a sandbox (default SandboxAuto).
	// It is kept in the run record: a resumed run, a goal turn and a
	// compaction keep the mode of the thread's latest run.
	Sandbox SandboxMode
	// Mode is ModeBuild (default) or ModePlan (read-only: no tool may change
	// anything). It is kept in the run record, so a worker process honours it.
	Mode RunMode
	// Attachments are images sent with the message (at most MaxAttachments of
	// MaxAttachmentBytes each); they are stored in the thread's workspace.
	Attachments []Attachment
	// stored are attachments already in the thread's workspace (a queued message's): Send references them.
	stored []store.Attachment
	// Author is the user who typed the message when it is not the thread's
	// owner (a project member), with AuthorKind and OnBehalfOf for a
	// supervisor; they are recorded on the message and shown to the model in
	// threads with several speakers. Empty means the owner.
	Author     string
	AuthorKind string
	OnBehalfOf string
	// Via is the channel the message came through when it is not the host's own UI (a chat bridge: "telegram",
	// "slack"): it is recorded in the message's metadata ("via"), so a tool can tell where the person is.
	Via string
	// Role makes the run take on a role (by name, see Options.Roles): its prompt, tool limits, skills and MCP
	// servers apply to this run only, and its model, reasoning effort, permission mode and read-only profile
	// replace the settings above. An unknown or disabled role is ErrInvalidRequest.
	Role string
	// RoleRef is Role for a caller that already resolved it (the delegate tool, a factory task): the encoded
	// reference (core/roles Ref.String). Its model and effort do not override the ones the caller chose.
	RoleRef string
}

// Author identifies who sends a message or a steer.
type Author struct {
	Login      string
	Kind       string
	OnBehalfOf string
	// Via is the channel the author writes from (RunOptions.Via); empty for the host's own UI.
	Via string
}

// SandboxMode is RunOptions.Sandbox.
type SandboxMode string

const (
	// SandboxAuto (the default): the run has the sandbox tools when a backend
	// is configured and the Sandbox feature is installed; the sandbox is only
	// created when a tool first needs it. Without a backend the run simply has
	// no sandbox tools.
	SandboxAuto SandboxMode = "auto"
	// SandboxOff: the run has no sandbox tools, gets the no-sandbox prompt and
	// never creates (or uses) a sandbox, whatever the harness is configured with.
	SandboxOff SandboxMode = "off"
	// SandboxOn: like SandboxAuto, but Send fails with ErrInvalidRequest when
	// the harness cannot provide a sandbox (no backend, or no Sandbox feature).
	SandboxOn SandboxMode = "on"
)

// ErrNoSandbox is returned (wrapped in ErrInvalidRequest) by Send when the run
// asks for SandboxOn and the harness has no sandbox.
var ErrNoSandbox = errors.New("this run requires a sandbox but the harness has none: set Options.Backend or SANDBOX_BACKEND")

// ErrInvalidRequest wraps the errors caused by the caller's input.
var ErrInvalidRequest = errors.New("invalid request")

// NewThread creates a conversation owned by user.
func (h *Harness) NewThread(ctx context.Context, user, title string) (*store.Thread, error) {
	return h.Store.CreateThread(ctx, user, title)
}

// Send adds a user message to the thread and queues a run answering it. The
// run is executed by Run; follow it with Events.
func (h *Harness) Send(ctx context.Context, user, threadID, text string, o RunOptions) (*store.Run, error) {
	if err := h.ownsThread(ctx, user, threadID); err != nil {
		return nil, err
	}
	if err := h.applyRole(ctx, user, threadID, &o); err != nil {
		return nil, err
	}
	if h.runGate != nil {
		if err := h.runGate(ctx, user, threadID); err != nil {
			return nil, err
		}
	}
	if o.Model == "" {
		return nil, fmt.Errorf("%w: model is required", ErrInvalidRequest)
	}
	if !h.cfg.ModelAllowed(o.Model) {
		return nil, fmt.Errorf("%w: model %q is not allowed", ErrInvalidRequest, o.Model)
	}
	sbMode, err := h.sandboxMode(o.Sandbox)
	if err != nil {
		return nil, err
	}
	runMd, err := runMode(o.Mode)
	if err != nil {
		return nil, err
	}
	if err := checkAttachments(o.Attachments); err != nil {
		return nil, err
	}
	meta, err := h.storeAttachments(ctx, user, threadID, o.Attachments)
	if err != nil {
		return nil, err
	}
	if len(o.stored) > 0 && meta == nil {
		meta = map[string]any{"attachments": o.stored}
	}
	if o.Via != "" {
		if meta == nil {
			meta = map[string]any{}
		}
		meta["via"] = o.Via
	}
	mode := ""
	if o.Interactive {
		mode = "interactive"
	}
	run, _, err := h.Store.CreateRun(ctx, store.NewRun{
		RunID: uuid.NewString(), ThreadID: threadID, UserLogin: user, Model: o.Model,
		Message: store.Message{ID: o.MessageID, Role: store.RoleUser, Content: text, Metadata: meta,
			AuthorLogin: o.Author, AuthorKind: o.AuthorKind, OnBehalfOf: o.OnBehalfOf},
		Mode:            runMd,
		AutoTitle:       autoTitle(text),
		Skills:          o.Skills,
		ReasoningEffort: o.ReasoningEffort,
		InteractionMode: mode,
		Sandbox:         sbMode,
	})
	if err != nil {
		return nil, err
	}
	if err := h.Queue.Enqueue(ctx, run.ID); err != nil {
		return nil, err
	}
	return run, nil
}

// HasSandbox reports whether runs can use a sandbox: a backend is configured
// and the Sandbox feature is installed.
func (h *Harness) HasSandbox() bool { return h.sandboxTools }

// sandboxMode validates a run's sandbox mode and returns the stored value.
func (h *Harness) sandboxMode(m SandboxMode) (string, error) {
	switch m {
	case "", SandboxAuto:
		return store.SandboxAuto, nil
	case SandboxOff:
		return store.SandboxOff, nil
	case SandboxOn:
		if !h.HasSandbox() {
			return "", fmt.Errorf("%w: %w", ErrInvalidRequest, ErrNoSandbox)
		}
		return store.SandboxOn, nil
	}
	return "", fmt.Errorf("%w: sandbox must be auto, off or on, not %q", ErrInvalidRequest, m)
}

// Events streams the run's AG-UI events with seq > after, then follows it live
// until RUN_FINISHED or RUN_ERROR. Each event carries its seq (resume point).
//
// Events takes no user: it trusts the caller to have established that the run belongs to the requesting
// user (Store.GetUserRun), as hosts/client and hosts/web do. A host that exposes run ids to end users
// without going through them must make that check itself.
func (h *Harness) Events(ctx context.Context, runID string, after int64) <-chan store.Event {
	return h.Log.Replay(ctx, runID, after)
}

// ReleaseSandbox destroys the sandbox of a thread that is finished for good and forgets it, so it stops counting
// against its owner's MAX_SANDBOXES_PER_USER at once instead of when the provider expires it. A thread without a
// sandbox is a no-op; a thread that is used again later simply gets a new one.
func (h *Harness) ReleaseSandbox(ctx context.Context, threadID string) {
	if h.Sandboxes == nil || !h.Sandboxes.Enabled() {
		return
	}
	id, err := h.Store.ThreadSandbox(ctx, threadID)
	if err != nil || id == "" {
		return
	}
	swapped, err := h.Store.SwapThreadSandbox(ctx, threadID, id, "")
	if err != nil || !swapped {
		return // another process recorded a different sandbox meanwhile: it is not ours to kill
	}
	if err := h.Sandboxes.Kill(ctx, id); err != nil {
		slog.Warn("releasing a sandbox failed", "thread_id", threadID, "sandbox_id", id, "error", err)
	}
}

// Cancel stops a run: a queued one is cancelled at once, a running one gets a
// cancel signal and ends with a "cancelled" RUN_FINISHED.
func (h *Harness) Cancel(ctx context.Context, user, runID string) error {
	run, err := h.Store.GetUserRun(ctx, user, runID)
	if err != nil {
		return err
	}
	if store.IsTerminal(run.Status) {
		return nil
	}
	if run.Status == store.StatusQueued {
		if ok, err := h.Store.CancelQueuedRun(ctx, run.ID); err != nil {
			return err
		} else if ok {
			w := h.Log.Writer(run.ID, run.LastSeq)
			_, _ = w.Append(ctx, agui.RunStartedEvent(run.ThreadID, run.ID))
			_, _ = w.Append(ctx, agui.RunFinishedEvent(run.ThreadID, run.ID, "cancelled", nil))
			return w.Close(ctx)
		}
	}
	if _, err := h.Store.RequestCancel(ctx, run.ID); err != nil {
		return err
	}
	return h.Bus.PublishCancel(ctx, run.ID)
}

// Steer adds a message to a running run: the model sees it at its next step.
func (h *Harness) Steer(ctx context.Context, user, runID, text string) error {
	return h.SteerAs(ctx, user, runID, text, Author{})
}

// SteerAs is Steer recording who sent the steer.
func (h *Harness) SteerAs(ctx context.Context, user, runID, text string, a Author) error {
	run, err := h.Store.GetUserRun(ctx, user, runID)
	if err != nil {
		return err
	}
	if store.IsTerminal(run.Status) {
		return queue.ErrSteersClosed
	}
	return h.Bus.PushSteer(ctx, run.ID, queue.Steer{ID: uuid.NewString(), Text: text, Author: a.Login, AuthorKind: a.Kind, OnBehalfOf: a.OnBehalfOf})
}

func autoTitle(text string) string {
	const max = 60
	r := []rune(text)
	if len(r) > max {
		r = append(r[:max], '…')
	}
	return string(r)
}

// agentOptions is the agent's configuration without features: compaction,
// reasoning, vision and the interactive approvals gate.
func agentOptions(cfg *config.Config, st store.Full, mgr sandbox.Manager) agent.Harness {
	return agent.Harness{
		PromptVariant:         cfg.PromptVariant,
		Summaries:             st,
		Plans:                 st,
		Compactions:           st,
		ContextWindow:         cfg.ContextWindow,
		CompactionThreshold:   cfg.CompactionThreshold,
		OutputReserve:         cfg.OutputReserve,
		KeepRecentToolResults: agent.MaskSetting(cfg.KeepRecentToolResults),
		MaskFromFraction:      agent.MaskFromSetting(cfg.MaskFromFraction),
		CompactionModel:       cfg.CompactionModel,
		SupportsReasoning:     cfg.SupportsReasoning,
		ReasoningEffort:       cfg.EffortFor,
		ReasoningPassback:     cfg.ReasoningPassback,
		PromptCacheKey:        cfg.PromptCacheKey,
		Vision:                cfg.SupportsVision,
		BeforeTool:            []agent.BeforeToolHook{&approvals.Gate{Store: st, RiskyToolPattern: cfg.RiskyToolPattern, Resolver: gateResolver(mgr)}},
		Approvals:             st,
	}
}

func gateResolver(mgr sandbox.Manager) approvals.PathResolver {
	if mgr == nil || !mgr.Enabled() {
		return nil
	}
	return approvals.SandboxResolver{Sandboxes: mgr}
}

// ownsThread returns store.ErrNotFound unless the thread exists and belongs to user. A thread of another user
// is indistinguishable from a missing one, and the check comes before any other, so the answer never reveals
// whether the thread is busy.
func (h *Harness) ownsThread(ctx context.Context, user, threadID string) error {
	_, err := h.Store.GetThread(ctx, user, threadID)
	return err
}
