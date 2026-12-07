// Package factoryenv turns the FACTORY_* and GITHUB_APP_* environment into the options of the agent factory. It is
// shared by the processes that must install the same factory: harness-web (which dispatches tasks and serves the
// API) and harness-worker (which executes the runs, so it must fire the end-of-run hooks, serve the tools and
// enforce the policy and the budget of the tasks it runs).
package factoryenv

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/7ar-chat/harness/adapters/store/factorystore"
	"github.com/7ar-chat/harness/app/product"
	"github.com/7ar-chat/harness/config"
	"github.com/7ar-chat/harness/core/factory"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/features/factory/forge"
	"github.com/7ar-chat/harness/features/factory/learning"
	"github.com/7ar-chat/harness/modelinfo"
	"github.com/7ar-chat/harness/sdk"
)

// Wiring is what FACTORY_* turns into: the facade's options and the escalator and hooks the product binds to.
type Wiring struct {
	Options   harness.FactoryOptions
	Escalator *product.FactoryEscalator
	Hooks     *product.FactoryHooks
}

// FromEnv reads the FACTORY_* variables. The factory is off (enabled false) unless FACTORY=1.
//
//	FACTORY=1                       turn the agent factory on (team mode)
//	FACTORY_RUN=0                   do not run the dispatcher, scheduler and PR loop in this process (default 1)
//	FACTORY_WEBHOOK_SECRET          GitHub webhook secret (POST /hooks/github); without it deliveries are refused
//	FACTORY_REVIEW_MODEL            model of the independent reviewer that gates merges (needs the GitHub App)
//	FACTORY_NO_REVIEW=1             merge on green CI without the reviewer (deliberate opt-out)
//	FACTORY_REQUIRE_TESTS=1         the reviewer flags source changes that touch no test
//	FACTORY_PROTECTED               comma-separated path globs no agent change may touch
//	FACTORY_MAX_CONCURRENT          tasks running at once (default 4)
//	FACTORY_MAX_ATTEMPTS            attempts per task (default 3)
//	FACTORY_RETRY_BACKOFF_SECONDS   fixed delay before a failed attempt is retried (default: 30s doubling, capped at 15m); for tests
//	FACTORY_POLICY                  default autonomy: supervised | sandboxed | autonomous (default sandboxed)
//	(a task's budget is set by whoever creates the task or the trigger; there is no global one)
//	FACTORY_DAILY_BUDGET_USD / _TOKENS   cap on all factory spend per 24h (FACTORY_DAILY_PER_PROJECT=1: per project)
//	FACTORY_LESSONS=1               distil lessons from finished tasks into project memory
//	FACTORY_LEARNING=1              record what each run was given and how the task ended; score memory entries by it
//	FACTORY_LEARNING_CURATE=1       retire memory entries that measurably hurt, promote those that help (needs FACTORY_LEARNING)
//	FACTORY_LEARNING_VARIANTS       path of a JSON object {"variant":"extra instructions"}: a prompt experiment (needs FACTORY_LEARNING)
//	FACTORY_IMPROVE_REPO            owner/name: turn recurring failures into improvement pull requests (never auto-merged);
//	                                needs FACTORY_LEARNING and the GitHub App. Also FACTORY_IMPROVE_OWNER (login the tasks run as, required),
//	                                _PROJECT, _BASE_BRANCH, _MODEL, _MIN_COUNT (3), _MAX_OPEN (2), _MAX_PER_DAY (3), _BUDGET_USD (5), _FROZEN (globs)
//
// st is the task store (nil: in memory, nothing survives the process; harness-web passes a file-backed or Postgres one). team links the threads of a task to its project; nil leaves them private
// to the owner, which is what a process without the team store wants.
func FromEnv(getenv func(string) string, cfg *config.Config, st factory.Store, gh *product.GitHubApp, team store.TeamStore) (Wiring, bool, error) {
	return FromEnvWithHosts(getenv, cfg, st, gh, team, nil)
}

// FromEnvWithHosts is FromEnv for a deployment that also works with GitLab, Gitea or plain git hosts: hosts (nil: none)
// is the registry of the allowed hosts and the users' credentials. The forge then routes each repository to its host,
// and the checkout clones and pushes with the task owner's token or SSH key.
func FromEnvWithHosts(getenv func(string) string, cfg *config.Config, st factory.Store, gh *product.GitHubApp, team store.TeamStore, hosts *product.GitHosts) (Wiring, bool, error) {
	var w Wiring
	if getenv("FACTORY") != "1" {
		return w, false, nil
	}
	if st == nil {
		// No store given: keep the factory in memory, for embedders and tests.
		st = factorystore.NewMem(nil)
	}
	num := func(name string) (float64, error) {
		v := strings.TrimSpace(getenv(name))
		if v == "" {
			return 0, nil
		}
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f < 0 {
			return 0, fmt.Errorf("%s: %q is not a non-negative number", name, v)
		}
		return f, nil
	}
	var err error
	o := harness.FactoryOptions{
		Store: st, Run: getenv("FACTORY_RUN") != "0", Policy: true, Lessons: getenv("FACTORY_LESSONS") == "1",
		WebhookSecret: []byte(getenv("FACTORY_WEBHOOK_SECRET")), RequireTests: getenv("FACTORY_REQUIRE_TESTS") == "1",
		NoReview: getenv("FACTORY_NO_REVIEW") == "1", ReviewModel: getenv("FACTORY_REVIEW_MODEL"),
		DefaultPolicy: getenv("FACTORY_POLICY"), PerProject: getenv("FACTORY_DAILY_PER_PROJECT") == "1",
		Protected: splitList(getenv("FACTORY_PROTECTED")),
	}
	if err := learningFromEnv(getenv, &o); err != nil {
		return w, false, err
	}
	switch o.DefaultPolicy {
	case "", factory.PolicySupervised, factory.PolicySandboxed, factory.PolicyAutonomous:
	default:
		return w, false, fmt.Errorf("FACTORY_POLICY: %q is not supervised, sandboxed or autonomous", o.DefaultPolicy)
	}
	for name, dst := range map[string]*float64{
		"FACTORY_DAILY_BUDGET_USD": &o.DailyBudget.MaxUSD,
	} {
		if *dst, err = num(name); err != nil {
			return w, false, err
		}
	}
	for name, dst := range map[string]*int64{
		"FACTORY_DAILY_BUDGET_TOKENS": &o.DailyBudget.MaxTokens,
	} {
		f, err := num(name)
		if err != nil {
			return w, false, err
		}
		*dst = int64(f)
	}
	// A task's budget belongs to whoever creates the task (or the trigger), not to the deployment. The old global
	// setting is ignored, loudly: silently dropping a cap someone relied on would be worse than saying so.
	for _, name := range []string{"FACTORY_TASK_BUDGET_USD", "FACTORY_TASK_BUDGET_TOKENS"} {
		if strings.TrimSpace(getenv(name)) != "" {
			slog.Warn(name + " is no longer read: a task's budget is set by whoever creates the task or the trigger; only FACTORY_DAILY_BUDGET_* remains global")
		}
	}
	for name, dst := range map[string]*int{"FACTORY_MAX_CONCURRENT": &o.MaxConcurrent, "FACTORY_MAX_ATTEMPTS": &o.MaxAttempts} {
		f, err := num(name)
		if err != nil {
			return w, false, err
		}
		*dst = int(f)
	}
	if v := strings.TrimSpace(getenv("FACTORY_RETRY_BACKOFF_SECONDS")); v != "" {
		secs, err := strconv.ParseFloat(v, 64)
		if err != nil || secs < 0 {
			return w, false, fmt.Errorf("FACTORY_RETRY_BACKOFF_SECONDS: %q is not a number of seconds", v)
		}
		d := time.Duration(secs * float64(time.Second))
		o.Backoff = func(int) time.Duration { return d }
	}
	if mo, ok := config.ModelPriceOptions(); ok {
		// The table loads in the background; until it arrives every model is unpriced (tokens are still counted).
		table := modelinfo.LoadAsync(context.Background(), mo)
		o.Price = func(model string) (modelinfo.Info, bool) {
			if i, ok := table.Lookup(model, cfg.LLMProviderName); ok {
				return i, true
			}
			return table.Lookup(model, cfg.LLMProvider)
		}
	}
	if gh != nil {
		o.Auth = product.FactoryAuth{App: gh}
		o.Forge = forge.NewGitHub(forge.GitHubOptions{Auth: o.Auth, API: gh.API})
		if o.ReviewModel == "" && !o.NoReview {
			slog.Warn("FACTORY_REVIEW_MODEL is not set: the default model reviews its own work; set a different model for an independent review")
		}
	}
	if hosts != nil {
		o.Hosts = hosts
		if o.Auth == nil {
			o.Auth = noRepoAuth{} // GitHub.com is not configured: its repositories have no token, the hosts' repositories use theirs
		}
		o.Forge = &forge.Multi{GitHub: o.Forge, Hosts: hosts}
	}
	if len(o.WebhookSecret) == 0 {
		slog.Warn("FACTORY without FACTORY_WEBHOOK_SECRET: GitHub deliveries will be refused")
	}
	w.Escalator = &product.FactoryEscalator{}
	o.Escalator = w.Escalator
	w.Hooks = &product.FactoryHooks{Team: team}
	if hosts != nil {
		w.Hooks.Hosts = hosts
	}
	o.OnSpawn = w.Hooks.OnSpawn
	o.AdoptSession = w.Hooks.AdoptSession
	o.DeliverToSession = w.Hooks.DeliverToSession
	o.OnTaskState = w.Hooks.OnTaskState
	o.BeforeTriggerTask = w.Hooks.BeforeTriggerTask
	o.LockTriggerTask = w.Hooks.LockCreations
	o.PollEvery = 5 * time.Second
	w.Options = o
	return w, true, nil
}

// noRepoAuth is the RepoAuth of a deployment without a GitHub App: no token.
type noRepoAuth struct{}

func (noRepoAuth) Token(context.Context, string) (string, error) { return "", nil }

// GitHubFromEnv builds the GitHub App from GITHUB_APP_ID, GITHUB_APP_SLUG and
// GITHUB_APP_PRIVATE_KEY (PEM) or GITHUB_APP_PRIVATE_KEY_FILE; nil when no App is set.
func GitHubFromEnv(getenv func(string) string) (*product.GitHubApp, error) {
	id := getenv("GITHUB_APP_ID")
	if id == "" {
		return nil, nil
	}
	key := []byte(getenv("GITHUB_APP_PRIVATE_KEY"))
	if f := getenv("GITHUB_APP_PRIVATE_KEY_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("read GITHUB_APP_PRIVATE_KEY_FILE: %w", err)
		}
		key = b
	}
	if len(key) == 0 {
		return nil, fmt.Errorf("GITHUB_APP_ID needs GITHUB_APP_PRIVATE_KEY or GITHUB_APP_PRIVATE_KEY_FILE")
	}
	app, err := product.NewGitHubApp(id, getenv("GITHUB_APP_SLUG"), key)
	if err != nil {
		return nil, err
	}
	app.ClientID, app.ClientSecret = getenv("GITHUB_APP_CLIENT_ID"), getenv("GITHUB_APP_CLIENT_SECRET")
	return app, nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// learningFromEnv reads the FACTORY_LEARNING* and FACTORY_IMPROVE_* variables.
func learningFromEnv(getenv func(string) string, o *harness.FactoryOptions) error {
	o.Learning = getenv("FACTORY_LEARNING") == "1"
	o.LearningCurate = getenv("FACTORY_LEARNING_CURATE") == "1"
	if !o.Learning {
		for _, n := range []string{"FACTORY_LEARNING_CURATE", "FACTORY_LEARNING_VARIANTS", "FACTORY_IMPROVE_REPO"} {
			if strings.TrimSpace(getenv(n)) != "" {
				return fmt.Errorf("%s needs FACTORY_LEARNING=1", n)
			}
		}
		return nil
	}
	if path := strings.TrimSpace(getenv("FACTORY_LEARNING_VARIANTS")); path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("FACTORY_LEARNING_VARIANTS: %w", err)
		}
		if err := json.Unmarshal(b, &o.LearningVariants); err != nil {
			return fmt.Errorf("FACTORY_LEARNING_VARIANTS: %s is not a JSON object of strings: %w", path, err)
		}
	}
	repo := strings.TrimSpace(getenv("FACTORY_IMPROVE_REPO"))
	if repo == "" {
		return nil
	}
	if a, b, ok := strings.Cut(repo, "/"); !ok || a == "" || b == "" || strings.Contains(b, "/") {
		return fmt.Errorf("FACTORY_IMPROVE_REPO: %q is not owner/name", repo)
	}
	owner := strings.TrimSpace(getenv("FACTORY_IMPROVE_OWNER"))
	if owner == "" {
		return fmt.Errorf("FACTORY_IMPROVE_REPO needs FACTORY_IMPROVE_OWNER, the login the improvement tasks run as")
	}
	imp := learning.ImproverOptions{
		Repo: repo, Owner: owner, ProjectID: getenv("FACTORY_IMPROVE_PROJECT"),
		BaseBranch: getenv("FACTORY_IMPROVE_BASE_BRANCH"), Model: getenv("FACTORY_IMPROVE_MODEL"),
		Frozen: splitList(getenv("FACTORY_IMPROVE_FROZEN")),
	}
	for name, dst := range map[string]*int{
		"FACTORY_IMPROVE_MIN_COUNT": &imp.MinCount, "FACTORY_IMPROVE_MAX_OPEN": &imp.MaxOpen, "FACTORY_IMPROVE_MAX_PER_DAY": &imp.MaxPerDay,
	} {
		if v := strings.TrimSpace(getenv(name)); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				return fmt.Errorf("%s: %q is not a positive integer", name, v)
			}
			*dst = n
		}
	}
	if v := strings.TrimSpace(getenv("FACTORY_IMPROVE_BUDGET_USD")); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f <= 0 {
			return fmt.Errorf("FACTORY_IMPROVE_BUDGET_USD: %q is not a positive number", v)
		}
		imp.Budget.MaxUSD = f
	}
	o.Improve = &imp
	return nil
}
