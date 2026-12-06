package harness

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/7ar-chat/harness/core/executors"
	"github.com/7ar-chat/harness/core/factory"
	"github.com/7ar-chat/harness/core/githost"
	"github.com/7ar-chat/harness/core/sandbox"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/engine/agent"
	"github.com/7ar-chat/harness/features/factory/budget"
	"github.com/7ar-chat/harness/features/factory/delegate"
	"github.com/7ar-chat/harness/features/factory/forge"
	"github.com/7ar-chat/harness/features/factory/learning"
	"github.com/7ar-chat/harness/features/factory/lessons"
	factorypolicy "github.com/7ar-chat/harness/features/factory/policy"
	"github.com/7ar-chat/harness/features/factory/review"
	"github.com/7ar-chat/harness/features/factory/tasks"
	"github.com/7ar-chat/harness/features/factory/triggers"
	"github.com/7ar-chat/harness/features/memory"
	"github.com/7ar-chat/harness/features/skills"
	"github.com/7ar-chat/harness/modelinfo"
)

// FeatureFactory is the name of the Factory feature.
const FeatureFactory = "factory"

// SessionAdoption describes a chat session that may open pull requests (see FactoryOptions.AdoptSession).
type SessionAdoption = forge.Adoption

// FactoryOptions configures the Factory feature.
type FactoryOptions struct {
	// Store holds tasks, triggers and thread links (factorystore.NewMem or NewPG). Required.
	Store factory.Store

	// Forge is the code host. Without one the factory runs tasks that need no
	// pull request (an answer is the result); with one it also opens, watches
	// and merges pull requests.
	Forge factory.Forge
	// Auth mints repository tokens for cloning and pushing and for the forge client (required with Forge).
	Auth factory.RepoAuth
	// Hosts serves repositories of code hosts other than GitHub.com ("host/path" ids: GitLab, Gitea, plain git):
	// the registered hosts and the credential of a user. Forge routes by repository (forge.Multi); the checkout
	// uses Hosts to clone and push with the thread's user's token or SSH key. Nil: GitHub.com only.
	Hosts githost.Resolver
	// ReviewModel is the model of the reviewer that gates every merge. Set, it
	// must differ from the model that wrote the change (the gate refuses to approve
	// its own author's work). Empty, the default model reviews: weaker, because a
	// model grades its own work, and every approval says so (review.SelfReviewNote).
	ReviewModel string
	// NoReview merges on green CI alone. It is a deliberate opt-out.
	NoReview bool
	// Protected are path globs no automated change may touch (review.DefaultProtected when nil).
	Protected []string
	// RequireTests flags diffs that change source without a test.
	RequireTests bool
	// ReviewRubric is appended to the reviewer's default rubric.
	ReviewRubric string
	// MergeMethod is how pull requests merge (default squash).
	MergeMethod factory.MergeMethod
	// AllowNoChecks lets a repository without CI merge.
	AllowNoChecks bool
	// LoopEvery is how often the pull request loop polls (default 30s); Settle is how long checks must stay
	// green before the PR is judged (default 60s).
	LoopEvery, Settle time.Duration

	// Price returns model prices for the budgets (nil: tokens are counted, dollars are not).
	Price func(model string) (modelinfo.Info, bool)
	// DailyBudget caps all factory spend per Window (zero: no cap); PerProject applies it to each project.
	DailyBudget factory.Budget
	PerProject  bool
	// DefaultBudget is the budget of tasks that name none.
	DefaultBudget factory.Budget

	// DefaultPolicy is the autonomy policy of tasks that name none (default factory.PolicySandboxed).
	DefaultPolicy string
	// MaxConcurrent bounds the tasks running at once (default 4).
	MaxConcurrent int
	// MaxAttempts is the default attempts per task (default 3).
	MaxAttempts int
	// Backoff is the delay before a failed attempt is retried (default 30s doubling, capped at 15m);
	// PollEvery is how often the dispatcher looks for ready tasks (default 5s).
	Backoff   func(attempt int) time.Duration
	PollEvery time.Duration

	// Lessons distils what finished tasks taught into the project's memory, so
	// later runs recall it. LessonsModel (default: the default model) writes them.
	// Needs the Memory feature, installed earlier in the list.
	Lessons      bool
	LessonsModel string

	// Learning records what each task's runs were given (recalled memory, skills, prompt variant) and how the
	// task ended, and credits or debits the memory entries by the outcomes. It is the data every other part of
	// self-improvement reads. Needs the Memory feature to attribute recalls.
	Learning bool
	// LearningCurate retires memory entries that measurably hurt and promotes those that measurably help
	// (judged against the project's baseline success rate), every few hours.
	LearningCurate bool
	// LearningVariants runs a prompt experiment: each task gets one of these variants (name -> extra
	// instructions) or the control, chosen by a hash of its id, and learning.Decide compares the outcomes.
	LearningVariants map[string]string
	// Improve turns recurring failures into tasks that change prompts, skills or lessons behind the eval gate and
	// a pull request that never auto-merges. Store and Controller are filled in. While it is set the eval harness,
	// the learning code, the reviewer, the policy and the budget (learning.DefaultFrozen, or Improve.Frozen) are
	// protected from every automated change. Needs a Forge and Learning.
	Improve *learning.ImproverOptions

	// BeforeTriggerTask, when set, is asked before a trigger (a cron tick or a GitHub webhook) creates its task: false
	// skips the task, as if that tick or event had already created it (the host has recorded why, for example that the
	// same work is already in progress). A task whose source key already exists is not asked about: creating it
	// returns the existing one.
	BeforeTriggerTask func(ctx context.Context, t factory.Task) bool
	// LockTriggerTask, when set (with BeforeTriggerTask), is taken around BeforeTriggerTask and the creation of a
	// trigger's task, so the host's check and the creation are one step against the other creations of the project
	// (people and chats creating the same work at the same time). It returns the function that releases the lock.
	LockTriggerTask func(ctx context.Context, projectID string) (unlock func(), err error)

	// OnSpawn is told of every thread the factory creates for a task (the task's run and its delegated
	// sub-agents), before its first run is queued. A team host links the thread to the task's project here
	// so the project's members can watch the agent work. An error is logged, never fatal.
	OnSpawn func(ctx context.Context, threadID string, t factory.Task, req factory.SpawnRequest)

	// AdoptSession says whether a chat session (a thread that is no task) may open pull requests, and for which
	// repository and branches: a team host answers yes for a session of a project that has a repository. The first
	// open_pr of such a session turns it into a task bound to the session (factory.SourceSession). Nil: only task
	// threads open pull requests.
	AdoptSession func(ctx context.Context, threadID string) (*SessionAdoption, error)
	// OnTaskState is told after every state change of a task, from "" when a session became a task. A team host
	// posts it to the project's Slack channel. It must return quickly.
	OnTaskState func(t factory.Task, from, to factory.State)
	// DeliverToSession hands the feedback of a session's task (CI red, review findings, a human's request) to the
	// session as a message that starts a run. Nil: such a task blocks for a human instead.
	DeliverToSession func(ctx context.Context, t factory.Task, feedback string) error

	// Escalator hears of tasks that need a human (nil: the log only).
	Escalator factory.Escalator
	// Observers hear of finished tasks (the lessons distiller is one).
	Observers []factory.Observer
	// WebhookSecret signs GitHub deliveries; empty rejects every delivery.
	WebhookSecret []byte
	// Roles overrides the role catalogue (nil: delegate.DefaultRoles).
	Roles map[string]delegate.Role

	// Run says whether this process runs the dispatcher, the scheduler and the
	// pull request loop. They are safe to run in several processes over a
	// shared Store; a web-only process may leave them off.
	Run bool

	// Policy adds the autonomy policy engine: every tool call of a task's thread is classified and allowed,
	// asked about (supervised) or denied (force-push, secrets, protected paths, merges...) by the task's
	// policy. Ordinary chat threads are untouched. PolicyConfig adds project rules; PolicyProtectedBranches
	// supplies the repository's protected branches.
	Policy                  bool
	PolicyConfig            factorypolicy.Config
	PolicyProtectedBranches func(ctx context.Context, repo string) []string

	// ExtraBeforeTool are policy hooks installed ahead of the budget guard.
	ExtraBeforeTool []agent.BeforeToolHook
}

// Factory is the running agent factory, published by the Factory feature
// (harness.Lookup / Builder.Factory). Hosts mount Webhook, call Tasks to
// create and inspect tasks, and Triggers to schedule work.
type Factory struct {
	Store    factory.Store
	Tasks    *tasks.Service
	Webhook  *triggers.Webhook
	Triggers *triggers.Scheduler
	Loop     *forge.Loop // nil without a Forge
	Budget   *budget.Guard
	Spawner  *FactorySpawner
	Roles    map[string]delegate.Role
	// Answer is the last assistant message of a thread: what a task that reached review (a pull request was
	// opened) reported, which the task itself does not record until it is done.
	Answer func(ctx context.Context, threadID string) (string, error)
	// Policy is the factory policy engine (nil unless FactoryOptions.Policy): the host uses it to judge the commands of
	// workflow steps that run directly in a sandbox.
	Policy *factorypolicy.Engine
	// Dataset serves the learning dataset (one JSON line per finished task); nil without Learning. It does no
	// authentication: mount it behind the host's own.
	Dataset http.Handler
	// Improver proposes fixes for recurring failures; nil unless FactoryOptions.Improve is set.
	Improver *learning.Improver
	// Curator judges memory entries by their track record; nil unless FactoryOptions.LearningCurate is set.
	Curator *learning.Curator
}

// WriteLearningRows writes the learning dataset of a project as JSON lines (one finished task per line).
func (f *Factory) WriteLearningRows(ctx context.Context, w io.Writer, projectID string) error {
	rows, err := learning.Collect(ctx, f.Store, factory.Filter{ProjectID: projectID})
	if err != nil {
		return err
	}
	return learning.WriteJSONL(w, rows)
}

// LearningView computes an analysis of a project's dataset: "clusters" are the failures that recurred in at least
// n tasks (default 2); "experiment" compares the prompt variants (n is the fewest tasks a variant needs, default 20).
func (f *Factory) LearningView(ctx context.Context, projectID, view string, n int) (any, error) {
	rows, err := learning.Collect(ctx, f.Store, factory.Filter{ProjectID: projectID})
	if err != nil {
		return nil, err
	}
	switch view {
	case "clusters":
		return learning.Mine(rows, n), nil
	case "experiment":
		return learning.Decide(rows, n, 0), nil
	}
	return nil, fmt.Errorf("%w: unknown learning view %q", factory.ErrInvalid, view)
}

// SpendBreakdown is the spend of one day or one model in a factory Report.
type SpendBreakdown = budget.Breakdown

// Report is the project's factory spend since a time, for dashboards.
func (f *Factory) Report(ctx context.Context, projectID string, since time.Time) (budget.Report, error) {
	return budget.Summary(ctx, f.Store, projectID, since)
}

// WebhookHandler is the GitHub webhook endpoint.
func (f *Factory) WebhookHandler() http.Handler { return f.Webhook }

// Factory returns the Factory service published by the feature (nil when it is not installed).
func (b *Builder) Factory() *Factory {
	f, _ := Lookup[*Factory](b)
	return f
}

// FactoryOf returns the Factory service of a built harness (nil without the feature).
func (h *Harness) FactoryOf() *Factory { return h.factory }

// FactoryFeature installs the agent factory: tasks that agents work on
// unattended, fed by cron and GitHub webhooks, delegated to role agents,
// delivered as pull requests that CI and an independent reviewer gate, under
// per-task budgets, loop guards and autonomy policies.
func FactoryFeature(o FactoryOptions) Feature {
	return builtin{FeatureFactory, func(b *Builder) error {
		if o.Store == nil {
			return errors.New("factory: Options.Store is required")
		}
		if o.Forge != nil {
			if o.Auth == nil {
				return errors.New("factory: a Forge needs Auth to clone and push")
			}
			if err := b.RequireSandbox(); err != nil {
				return fmt.Errorf("factory: pull requests need a sandbox: %w", err)
			}
		}
		cfg := b.Config
		roles := o.Roles
		if roles == nil {
			roles = delegate.DefaultRoles()
		}
		defaultPolicy := o.DefaultPolicy
		if defaultPolicy == "" {
			defaultPolicy = factory.PolicySandboxed
		}
		spawner := &FactorySpawner{Store: o.Store, DefaultModel: cfg.LLMDefaultModel, Price: o.Price, OnSpawn: o.OnSpawn}
		st := b.Store

		observers := append([]factory.Observer(nil), o.Observers...)
		if o.Lessons {
			if err := b.Require(FeatureMemory); err != nil {
				return fmt.Errorf("factory: Lessons needs the memory feature: %w", err)
			}
			model := o.LessonsModel
			if model == "" {
				model = cfg.LLMDefaultModel
			}
			observers = append(observers, lessons.New(lessons.Options{
				Models: b.Models, Model: model, Memory: st, Store: o.Store, SupportsReasoning: cfg.SupportsReasoning,
			}))
		}

		var experiment learning.Experiment
		var promptVersion func(factory.Task) string
		if o.Learning {
			experiment = learning.Experiment{Variants: o.LearningVariants}
			if len(o.LearningVariants) > 0 {
				promptVersion = func(t factory.Task) string { return experiment.Pick(t.ID) }
			}
			skillsOf := func(ctx context.Context, threadID string) []string {
				msgs, err := st.ListMessages(ctx, threadID)
				if err != nil {
					return nil
				}
				return skills.LoadedIn(msgs)
			}
			observers = append(observers, learning.NewLearner(learning.Options{
				Store: o.Store, Memory: st, Skills: skillsOf, PromptVersion: promptVersion,
			}))
			if b.Memory != nil {
				rec := &learning.Recorder{Store: o.Store, PromptVersion: promptVersion}
				prev := b.Memory.OnRecall
				b.Memory.OnRecall = func(ctx context.Context, runID, threadID string, info memory.RecallInfo) {
					if prev != nil {
						prev(ctx, runID, threadID, info)
					}
					ids := append(append([]string(nil), info.Pinned...), info.Relevant...)
					rec.Recall(ctx, runID, threadID, ids, info.Keys)
				}
			}
		}
		// While the improver is on, the machinery that judges it is off limits to every automated change.
		protectedReview, protectedPolicy := o.Protected, o.Protected
		if o.Improve != nil {
			if !o.Learning {
				return errors.New("factory: Improve needs Learning")
			}
			if o.Forge == nil {
				return errors.New("factory: Improve needs a Forge: it proposes changes as pull requests")
			}
			frozen := o.Improve.Frozen
			if frozen == nil {
				frozen = learning.DefaultFrozen
			}
			if protectedReview == nil {
				protectedReview = review.DefaultProtected
			}
			if protectedPolicy == nil {
				protectedPolicy = factorypolicy.DefaultProtected
			}
			protectedReview = append(append([]string(nil), protectedReview...), frozen...)
			protectedPolicy = append(append([]string(nil), protectedPolicy...), frozen...)
		}

		// The guard needs the service as its controller and the service needs the guard as its gate: the gate
		// reads the guard through this variable, which is set right after both exist.
		var guard *budget.Guard
		// A task that ended for good has no further use for its sandbox.
		observers = append(observers, sandboxReleaser{h: func() *Harness { return spawner.H }, st: o.Store})

		// The checkout reads what a task's workspace holds beyond its base (set below, once the forge is wired).
		var inspector *forge.Checkout
		svc := tasks.New(tasks.Options{
			Store: o.Store, Spawner: spawner,
			Admit: func(ctx context.Context, taskID string) (bool, string) { return guard.Check(ctx, taskID) },
			Messages: func(ctx context.Context, threadID string) (string, error) {
				msgs, err := st.ListMessages(ctx, threadID)
				if err != nil {
					return "", err
				}
				return lastAssistantText(msgs), nil
			},
			HasChanges: func(ctx context.Context, t factory.Task) (bool, bool) {
				if inspector == nil || t.ThreadID == "" || t.Repo == "" {
					return false, false
				}
				sb, err := b.Sandboxes.Get(ctx, t.ThreadID)
				if err != nil {
					return false, false // no sandbox (the agent never ran a command), or unreachable: unknown
				}
				ch, err := inspector.Inspect(ctx, t.ThreadID, sb)
				if err != nil {
					return false, false
				}
				return ch.Any(), true
			},
			Models: cfg.LLMModels, DefaultModel: cfg.LLMDefaultModel,
			Escalator: o.Escalator, Observers: observers, Deliver: o.DeliverToSession, OnState: o.OnTaskState,
			Variant: func(t factory.Task) (string, string) {
				if len(o.LearningVariants) == 0 {
					return "", ""
				}
				v := experiment.Pick(t.ID)
				return v, experiment.Instructions(v)
			},
			Roles: func(role string) (string, bool, bool) {
				r, ok := roles[role]
				return r.Instructions, r.ReadOnly, ok
			},
			ResolveRole:   taskRoleResolver(b.Options.Roles),
			DefaultPolicy: defaultPolicy, DefaultMaxAttempts: o.MaxAttempts, DefaultBudget: o.DefaultBudget,
			MaxConcurrent: o.MaxConcurrent, Backoff: o.Backoff, PollEvery: o.PollEvery,
			CancelRun: func(ctx context.Context, runID string) error {
				run, err := st.GetRun(ctx, runID)
				if err != nil {
					return err
				}
				return spawner.H.Cancel(ctx, run.UserLogin, runID)
			},
			RunStatus: func(ctx context.Context, runID string) (string, error) {
				run, err := st.GetRun(ctx, runID)
				if errors.Is(err, store.ErrNotFound) {
					return "", nil
				}
				if err != nil {
					return "", err
				}
				return run.Status, nil
			},
			RunError: func(ctx context.Context, runID string) (string, error) {
				run, err := st.GetRun(ctx, runID)
				if err != nil {
					return "", err
				}
				return run.ErrorCode + " " + run.Error, nil
			},
		})

		guard = budget.New(budget.Options{
			Store: o.Store, Controller: svc, Price: o.Price,
			Daily: o.DailyBudget, PerProject: o.PerProject, Escalator: o.Escalator,
			Cancel: func(ctx context.Context, runID string) error {
				run, err := st.GetRun(ctx, runID)
				if err != nil {
					return err
				}
				return spawner.H.Cancel(ctx, run.UserLogin, runID)
			},
		})

		f := &Factory{Store: o.Store, Tasks: svc, Budget: guard, Spawner: spawner, Roles: roles,
			Answer: func(ctx context.Context, threadID string) (string, error) {
				msgs, err := st.ListMessages(ctx, threadID)
				if err != nil {
					return "", err
				}
				return lastAssistantText(msgs), nil
			}}

		// Order matters. The budget hook meters and may block a task before the
		// tasks hook decides what the run's end means for it.
		b.EndOfRun(guard.Hook())
		b.EndOfRun(svc.Hook())
		b.Job(svc.Job())
		if o.Learning {
			f.Dataset = learning.Handler(o.Store)
			if o.LearningCurate {
				f.Curator = learning.NewCurator(learning.CuratorOptions{
					Memory: st, Baseline: learning.BaselineFromStore(o.Store, 30*24*time.Hour),
				})
				b.Job(f.Curator.Job())
			}
			if o.Improve != nil {
				io := *o.Improve
				io.Store, io.Controller = o.Store, svc
				imp, err := learning.NewImprover(io)
				if err != nil {
					return fmt.Errorf("factory: %w", err)
				}
				f.Improver = imp
				b.Job(imp.Job())
			}
		}
		if o.Policy {
			// The policy must see a call first, so its denial wins over every other hook. Its approval gate is
			// the engine's own (the first BeforeTool hook, installed before any feature), which the supervised
			// policy asks through; the engine exists only when Configure runs, so the policy is built there.
			b.Configure(func(hs *agent.Harness) {
				var inner agent.BeforeToolHook
				if len(hs.BeforeTool) > 0 {
					inner = hs.BeforeTool[0]
				}
				pe := factorypolicy.New(factorypolicy.Options{
					Store: o.Store, Protected: protectedPolicy, ProtectedBranches: o.PolicyProtectedBranches,
					DefaultPolicy: defaultPolicy, Config: o.PolicyConfig, Inner: inner,
					Escalate: func(ctx context.Context, taskID, reason string) {
						t, err := o.Store.GetTask(ctx, taskID)
						if err != nil {
							logFactory("escalating a policy violation failed", taskID, err)
							return
						}
						if o.Escalator != nil {
							o.Escalator.Escalate(ctx, *t, reason)
						}
					},
				})
				hs.BeforeTool = append([]agent.BeforeToolHook{pe}, hs.BeforeTool...)
				f.Policy = pe
			})
		}
		for _, h := range o.ExtraBeforeTool {
			b.BeforeTool(h)
		}
		b.BeforeTool(guard.BeforeTool())
		b.ToolHook(guard.ToolHook())
		b.StepNote(guard.StepNote())

		runner, _ := Lookup[executors.Runner](b) // set by the Executors feature when it is installed before this one
		b.AddTools(delegate.New(delegate.Options{
			Executors: runner,
			Spawner:   spawner, Store: o.Store, Roles: roles, Registry: b.Options.Roles, Models: cfg.LLMModels,
			Task: func(ctx context.Context, id string) (*factory.Task, error) { return o.Store.GetTask(ctx, id) },
			OnSpend: func(ctx context.Context, taskID string, d factory.Spend) {
				if _, err := o.Store.AddSpend(ctx, taskID, d); err != nil && !errors.Is(err, factory.ErrNotFound) {
					logFactory("recording delegated spend failed", taskID, err)
				}
			},
		}))
		b.Section(delegate.Section(o.Store, roles))
		b.Section(delegate.RosterWith(roles, b.Options.Roles))

		var onEvent func(context.Context, factory.Event)
		if o.Forge != nil {
			var gate factory.Gate
			if !o.NoReview {
				reviewer := o.ReviewModel
				if reviewer == "" {
					reviewer = cfg.LLMDefaultModel
				}
				gate = review.New(review.Options{
					Forge: o.Forge, Models: b.Models, Model: reviewer, RequireDifferentModel: o.ReviewModel != "",
					SupportsReasoning: cfg.SupportsReasoning, Protected: protectedReview,
					RequireTests: o.RequireTests, Rubric: o.ReviewRubric,
				})
			}
			f.Loop = forge.NewLoop(forge.LoopOptions{
				Forge: o.Forge, Store: o.Store, Controller: svc, Gate: gate,
				MergeMethod: o.MergeMethod, AllowNoChecks: o.AllowNoChecks, Every: o.LoopEvery, Settle: o.Settle,
			})
			onEvent = f.Loop.OnEvent
			checkout := &forge.Checkout{Auth: o.Auth, Store: o.Store, Hosts: o.Hosts}
			inspector = checkout
			if o.AdoptSession != nil {
				checkout.Session = func(ctx context.Context, threadID string) *factory.ThreadInfo {
					ad, err := o.AdoptSession(ctx, threadID)
					if err != nil || ad == nil {
						return nil
					}
					ti := ad.Info
					ti.ThreadID = threadID
					return &ti
				}
			}
			// The agent holds no push credential: open_pr asks the host to push the task's branch.
			b.AddTools(forge.NewTools(forge.ToolsOptions{Forge: o.Forge, Store: o.Store, Controller: svc, Adopt: o.AdoptSession,
				Push: func(ctx context.Context, threadID string, protected []string) (forge.PushResult, error) {
					sb, err := b.Sandboxes.Get(ctx, threadID)
					if errors.Is(err, sandbox.ErrNoSandbox) {
						// A sandbox exists once the agent ran its first command; open_pr never creates one.
						return forge.PushResult{}, errors.New("nothing to push: you have not run any command in the repository yet; make and commit your change first")
					}
					if err != nil {
						return forge.PushResult{}, fmt.Errorf("reaching the thread's sandbox: %w", err)
					}
					return checkout.Push(ctx, threadID, sb, protected...)
				}}))
			b.OnSandboxCreate(func(ctx context.Context, threadID string, sb sandbox.Sandbox, _ bool) string {
				return checkout.Setup(ctx, threadID, sb)
			})
			b.Section(checkout.Section())
		}

		var trig factory.Controller = svc
		if o.BeforeTriggerTask != nil {
			trig = triggerGuard{Controller: svc, store: o.Store, allow: o.BeforeTriggerTask, lock: o.LockTriggerTask}
		}
		f.Webhook = triggers.NewWebhook(triggers.Options{Store: o.Store, Controller: trig, Secret: o.WebhookSecret, OnEvent: onEvent})
		f.Triggers = triggers.NewScheduler(triggers.Options{Store: o.Store, Controller: trig})

		b.OnReady(func(h *Harness) {
			spawner.H = h
			h.factory = f
		})
		if o.Run {
			b.Background(func(ctx context.Context) { _ = svc.Run(ctx) })
			b.Background(func(ctx context.Context) { _ = f.Triggers.Run(ctx) })
			if f.Loop != nil {
				b.Background(f.Loop.Run)
			}
		}
		return Provide(b, f)
	}}
}

func logFactory(msg, taskID string, err error) {
	slog.Warn("factory: "+msg, "task_id", taskID, "error", err)
}

// sandboxReleaser frees the sandbox of a task's thread when the task is done, failed or cancelled. A task
// blocked for a human keeps its sandbox: a human answer resumes the same attempt there.
type sandboxReleaser struct {
	h  func() *Harness
	st factory.Store
}

// TaskFinished implements factory.Observer.
func (r sandboxReleaser) TaskFinished(ctx context.Context, t factory.Task, _ []factory.TaskEvent) {
	h := r.h()
	if h == nil || !t.State.Terminal() {
		return
	}
	ids := map[string]bool{}
	if t.ThreadID != "" {
		ids[t.ThreadID] = true
	}
	// Every attempt had a thread of its own; their sandboxes would otherwise wait to be expired.
	if evs, err := r.st.ListEvents(ctx, t.ID, 0); err == nil {
		for _, e := range evs {
			if id, _ := e.Data["threadId"].(string); id != "" && e.Kind == factory.EventRun {
				ids[id] = true
			}
		}
	}
	for id := range ids {
		h.ReleaseSandbox(ctx, id)
	}
}

// triggerGuard is the Controller the triggers create their tasks through when FactoryOptions.BeforeTriggerTask is set.
type triggerGuard struct {
	factory.Controller
	store factory.Store
	allow func(ctx context.Context, t factory.Task) bool
	lock  func(ctx context.Context, projectID string) (func(), error)
}

// Create asks the host first, unless the task's source key already has a task (a redelivery: the store returns it).
// A refused task is reported as not new, which the triggers read as "already created".
func (g triggerGuard) Create(ctx context.Context, t factory.Task) (*factory.Task, bool, error) {
	if t.Source.Key != "" {
		if have, err := g.store.ListTasks(ctx, factory.Filter{ProjectID: t.ProjectID, SourceKey: t.Source.Key, Limit: 1}); err == nil && len(have) > 0 {
			return g.Controller.Create(ctx, t)
		}
	}
	if g.lock != nil {
		unlock, err := g.lock(ctx, t.ProjectID)
		if err != nil {
			return nil, false, err
		}
		defer unlock()
	}
	if !g.allow(ctx, t) {
		return nil, false, nil
	}
	return g.Controller.Create(ctx, t)
}
