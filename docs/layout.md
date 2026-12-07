# Layout

The repository is two Go modules, in strict layers; a lower layer never imports a higher one (`sdk/layers_test.go`
enforces it; the reasoning is in [docs/architecture.md](architecture.md)).

| Module | Holds |
|---|---|
| root | the SDK: the facade in `sdk/`, `ai`, `core`, `modelinfo`, `engine`, `features`, `adapters`, `coding`, `hosts` and the other packages below |
| `app` | the team product (`app/product`) and the commands (`app/cmd`); an application, nothing imports it. It replaces the root with the checkout |

`make test` runs both.

```
ai/                            ai: how the agent talks to models and tools
  (root)      Message, ToolInfo, Model, options, streams, InferTool, ConcatMessages
  agent/      the one agent loop (Loop + Policy; Run = a policy over a slice) + Caller (stream, watchdog, retry), Schedule, Parallel   openai/  Chat Completions client
  llm/        provider factory, OpenAI Responses + Anthropic Messages clients, retry, test doubles (llm/llmtest)
  compaction/ context estimation and summarisation
core/                          core: the vocabulary, no dependencies on the rest
  agui/       AG-UI events           store/     domain types + persistence ports (Store, Full, TeamStore…)   factory/   factory tasks, triggers and ports   requirements/   requirements tracking (docs/requirements.md)   workflows/   workflows and runs (docs/workflows.md)   recipes/   the recipe gallery: parameterized schedules, tasks and triggers with a strict {{param}} templater (builtins are code)   githost/   code hosts besides GitHub: repository ids, registered hosts, credential lookup (docs/team.md)
  sandbox/    sandbox contract, manager, background-job port, sandboxtest (fake)   blobs/   content-store port
config/ modelinfo/ engine/syncx prompts    settings, model table (module modelinfo), small helpers, prompt text
engine/                        the reusable intelligence
  agent/      the policy of a persisted run over ai/agent.Loop: steering, hooks, spill, masking, guards, approvals, persistence
  tools/      tool interfaces and the registry
  runtime/    run claiming, heartbeat, sweeper, end-of-run hooks
  eventlog/ queue/ approvals/   (interfaces and in-memory implementations only)
coding/                        the coding toolset: sandboxtools (read/write/edit/search/exec/jobs), gitsafe, codecheck
adapters/                      implementations of the ports
  store/{memstore,filestore,pgstore,teamstore,factorystore,capstore,reqstore,rolestore,recipestore,workflowstore,executorstore,githoststore,tokenstore}   memory, durable local files, Postgres
  redisx/                      Redis: queue + bus, event log, coordinator, job list, skill installs
  sandbox/{local,opensandbox,backends}   your machine (trusted), OpenSandbox (remote), the SANDBOX_BACKEND registry
  blobs/s3blobs/               S3-compatible blob store
features/                      optional capabilities a host switches on (never import each other)
  permissions/ projectdocs/ explore/ plan/ mcp/ memory/ skills/ goals/ titles/ verify/ artifacts/ (+ artifacts/workspace)
  executors/ (run_executor: external coding-agent CLIs in the sandbox)
  factory/{tasks,triggers,delegate,forge,review,budget,policy,lessons}   the agent factory (one unit; see docs/factory.md); forge holds the GitHub, GitLab and Gitea providers behind factory.Forge
  workflows/                   the engine of workflow runs over the factory's tasks (docs/workflows.md)
harness.go feature*.go profiles.go infra.go   the facade: New / Send / Events / Steer / Cancel / Resume, Feature + Builder, profiles, Infra
hosts/                         ways to drive the engine, and the contract front ends are written against
  client/ (the Client contract + HTTP implementation)   inproc/ (Client over a harness in this process)   clienttest/ (conformance suite)
  tui/ (terminal)   httpapi/ (HTTP + SSE + embedded UI; a Policy/Extension seam)   worker/ (headless queue consumer)
app/product/                   the team product on top of hosts/httpapi: OIDC, projects, audit, feed, assistant, connectors, memory review
app/product/mcpserver/         the work tools, served over MCP at /mcp (personal access tokens) and as harness tools for the assistant (docs/mcp.md)
app/cmd/harness  app/cmd/harness-web  app/cmd/harness-worker  app/cmd/bench   binaries (module app, with app/product);  app/cmd/gen-ts = the TypeScript type generator;  bench/ longtest/ = benchmark and long-session tests
web/                           the React app; `make web` builds it into hosts/httpapi/ui (not committed); its API types
                               (web/src/api/generated.ts) are generated from the Go DTOs: `make gen`
```

