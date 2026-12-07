<p align="center"><img src="docs/assets/banner.svg" alt="7ar harness: the control room for coding agents" width="100%"></p>

<p align="center">
  <a href="https://github.com/7ar-chat/harness/actions/workflows/ci.yml"><img src="https://github.com/7ar-chat/harness/actions/workflows/ci.yml/badge.svg?branch=main" alt="ci"></a>
  <a href="https://pkg.go.dev/github.com/7ar-chat/harness"><img src="https://pkg.go.dev/badge/github.com/7ar-chat/harness.svg" alt="Go Reference"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue.svg" alt="license: MIT"></a>
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> ·
  <a href="#what-you-can-automate">What it automates</a> ·
  <a href="#how-it-runs">How it runs</a> ·
  <a href="#sandboxes">Sandboxes</a> ·
  <a href="#documentation">Docs</a>
</p>

# 7ar harness

**Run coding agents like a team runs engineers: with a queue, approvals, budgets and an audit trail, on your own infrastructure.**

Point it at a repository and a ticket. An agent works in a sandbox, opens a pull request, and fixes CI and review comments.
You stay in control: approve or deny what it runs, answer its questions, cap what it spends, and merge. It tells you when it
needs you, on the web, in Telegram or in Slack.

* **Control, not just chat.** Per-call approvals, supervised or sandboxed task policies, spend caps, a duplicate check before
  work starts, and an inbox of what needs a person.
* **Any model.** OpenAI-compatible endpoints and Anthropic out of the box. Nothing spawns another agent CLI: the Go loop drives
  the model and the sandbox only executes.
* **Your infrastructure.** One `./start.sh` runs the whole team app (Postgres, Redis, sign-in, web) in Docker. Commands run in
  OpenSandbox, Daytona, E2B or a local directory.
* **An engine you can embed.** The same agent loop is a Go library behind any front end: web, terminal, worker, your own app.

## See it work

<p align="center"><img src="site/src/assets/ui-session.webp" alt="The browser UI: the agent edits a flaky test, a teammate steers the run, tokens and cache hits in the status line" width="860"></p>

Watch the agent work, stream its tool calls and diffs, and **steer** it mid-run. The panel on the right shows the files, plan,
memory and activity of the thread.

<table>
<tr>
<td width="50%" valign="top"><img src="site/src/assets/ui-approval.webp" alt="An approval card asking to run go test"><br><b>Approvals.</b> Risky commands pause the run until you approve or deny them; <a href="docs/permissions.md">permissions</a> decide what asks.</td>
<td width="50%" valign="top"><img src="site/src/assets/budget.webp" alt="Spend against a monthly cap"><br><b>Budgets.</b> Caps per task and per month; a run over the cap is refused with the reason.</td>
</tr>
<tr>
<td valign="top"><img src="site/src/assets/chart.webp" alt="A line chart the agent produced"><br><b>Documents and charts.</b> The sandbox renders charts, decks, memos and spreadsheets, and the harness verifies what it produced.</td>
<td valign="top"><img src="site/src/assets/ui-memory.webp" alt="The memory panel" height="260"><br><b>Memory.</b> The agent keeps notes across threads, with review and scopes.</td>
</tr>
<tr>
<td valign="top"><img src="site/src/assets/deck-revenue.webp" alt="A board-update slide the agent produced"><br><b>Decks.</b> PowerPoint, Word, Excel and PDF through built-in <a href="docs/features.md">skills</a>.</td>
<td valign="top"><img src="site/src/assets/memo.webp" alt="A memo the agent produced"><br><b>Memos and reports.</b> Weekly digests and status reports, scheduled or on request.</td>
</tr>
</table>

## What you can automate

| Work | How |
|---|---|
| **Fixes, bumps and refactors that end in a pull request** | A [task](docs/factory.md) from a ticket (Linear, Jira, TAPD) or a chat message: branch, pull request, CI and review loop. You review and merge. |
| **Recurring jobs** | [Schedules and recipes](docs/workflows.md): a weekly project digest, reports, maintenance runs. |
| **Reviews with a human gate** | [Workflows](docs/workflows.md) where an agent drafts and a person approves before the next step. |
| **Business documents** | Decks, memos and spreadsheets built from data the agent can reach. |
| **Triage from your phone** | "What needs me?" in Telegram or Slack: approve, deny, cancel or answer with buttons. |
| **Your own tools** | An [MCP server](docs/mcp.md) exposes the work tools to Claude Code, Cursor or Claude Desktop; embed the [engine](docs/embedding.md) in a Go product. |

## How it runs

<p align="center"><img src="docs/assets/task-flow.svg" alt="A ticket becomes a task with a policy, an agent works in a sandbox, a pull request goes through CI and review, and a person approves, answers or merges" width="100%"></p>

<p align="center"><img src="docs/assets/architecture.svg" alt="Architecture: front ends, the team layer, the engine, sandbox backends, state and integrations" width="100%"></p>

The layers are strict: a lower layer never imports a higher one, and each of `ai`, `core`, `modelinfo`, `hosts/client`,
`hosts/tui` and `adapters/sandbox` is a module you can use on its own ([architecture](docs/architecture.md)).

## Sandboxes

<p align="center"><img src="docs/assets/sandboxes.svg" alt="The agent loop talks to sandbox.Backend, implemented by OpenSandbox, Daytona, E2B and a local directory" width="100%"></p>

| Backend | Where it runs | Isolation |
|---|---|---|
| [OpenSandbox](adapters/sandbox/opensandbox) | a container per conversation on your own server | resource limits, an egress allow-list, optional credential proxying |
| [Daytona](adapters/sandbox/daytona) | a managed sandbox per conversation | provider isolation; conformance suite passes against the live service |
| [E2B](adapters/sandbox/e2b) | a micro-VM per conversation | VM isolation, an egress allow-list; conformance suite passes against the live service |
| [Local](adapters/sandbox/local) | a directory on this machine | none: for a trusted developer machine |

Select one with `SANDBOX_BACKEND`, or write your own by implementing `sandbox.Backend` and running the conformance suite
([docs/sandbox-adapters.md](docs/sandbox-adapters.md)).

## How it differs

| | Hosted coding agents | 7ar harness |
|---|---|---|
| Where it runs | the vendor's cloud | your servers, or your sandbox account |
| Model | the vendor's | any OpenAI-compatible endpoint or Anthropic |
| Team controls | varies | approvals, policies, budgets, audit, roles, built in |
| Where you talk to it | its own app | web, terminal, Telegram, Slack, MCP |
| Extend it | its plugin points | embed the Go engine, add tools, features and sandbox backends |

## Quick start

**Terminal.** Run `harness` in a repository. With no API key configured it opens a home screen that walks you through
connecting a provider (pick one, paste the key, choose a model; no restart). Or configure everything up front:

```
AGENT_PROFILE=coding SANDBOX_BACKEND=local LLM_PROVIDER=anthropic LLM_API_KEY=… \
LLM_MODELS=claude-sonnet-5-5 LLM_DEFAULT_MODEL=claude-sonnet-5-5 harness
```

**Web.** `harness-web -local` serves the same agent with a browser UI at `http://127.0.0.1:8080/`.

**The whole team app, one command.** `./start.sh` runs Postgres, Redis, a sign-in and harness-web in Docker with secrets of its
own and an admin account: see [docs/quickstart.md](docs/quickstart.md).

**Embedded in Go.**

```go
cfg, _ := config.Load()                       // ~/.har/config.yml + <repo>/.har/config.yml + env: LLM_*, SANDBOX_*, …
h, _ := harness.New(harness.Options{Config: cfg})
go h.Run(ctx)                                 // consumes queued runs

th, _ := h.NewThread(ctx, "alice", "")
run, _ := h.Send(ctx, "alice", th.ID, "Make a chart of …", harness.RunOptions{Model: "gpt-5"})
for ev := range h.Events(ctx, run.ID, 0) {    // AG-UI events, ev.Seq is the resume point
    fmt.Println(ev.Type, string(ev.Data))
}
h.Steer(ctx, "alice", run.ID, "use blue instead")   // message to a running run
h.Cancel(ctx, "alice", run.ID)
```

By default everything lives in memory: the only thing to run is the sandbox. For several replicas, pass a Postgres
store and Redis infrastructure (see [Infrastructure](docs/infrastructure.md)). Requires Go 1.26.

More ways to use it:

* **Credentials**: `harness auth login <provider>` stores an API key in `~/.har/auth.json` (mode 0600), never in a repository ([configuration](docs/configuration.md)).
* **No container**: `SANDBOX_BACKEND=local` runs the tools on this machine, confined to the workspace ([permissions](docs/permissions.md)).
* **Your own front end**: write it against [`hosts/client`](docs/front-ends.md), which has in-process and HTTP implementations.
* **Your own sandbox**: implement `sandbox.Backend` ([docs/sandbox-adapters.md](docs/sandbox-adapters.md)).
* **A website**: [docs/embedding.md](docs/embedding.md) and `examples/website`.
* **Your own tools or features**: `Options.Tools`, `Options.Features` ([docs/features.md](docs/features.md)).

## Packages

The repository is a root Go module plus seven standalone modules (listed in `go.work`), in strict layers: a lower layer
never imports a higher one. Each standalone module can be used on its own.

| Package | What it is | Docs |
|---|---|---|
| [`ai`](ai) | Messages, tools, the model contract, OpenAI / Anthropic / Responses clients, the tool-calling loop, context compaction. A library on its own | [ai/README.md](ai/README.md) |
| [`ai/agent`](ai/agent) | The tool-calling loop | [README](ai/agent/README.md) |
| [`ai/llm`](ai/llm) | Provider factory, retry, and the [`anthropic`](ai/llm/anthropic), [`responses`](ai/llm/responses) and [`llmtest`](ai/llm/llmtest) packages; [`ai/openai`](ai/openai) is the Chat Completions client | [README](ai/llm/README.md) |
| [`ai/compaction`](ai/compaction) | Keeps a conversation inside the context window | [README](ai/compaction/README.md) |
| [`core`](core) | AG-UI events, domain types and the ports (`store`, `sandbox`, `blobs`) | [core/README.md](core/README.md) |
| [`modelinfo`](modelinfo) | Model context windows, capabilities and prices | [modelinfo/README.md](modelinfo/README.md) |
| [`hosts/client`](hosts/client) | The `Client` contract every front end is written against | [hosts/client/README.md](hosts/client/README.md), [front ends](docs/front-ends.md) |
| [`hosts/tui`](hosts/tui) | The terminal UI (Bubble Tea) | [hosts/tui/README.md](hosts/tui/README.md) |
| [`hosts/httpapi`](hosts/httpapi) | HTTP + SSE server with an embedded browser UI | [hosts/httpapi/README.md](hosts/httpapi/README.md) |
| [`hosts/worker`](hosts/worker) | Headless queue consumer for multi-process deployments | [hosts/worker/README.md](hosts/worker/README.md) |
| [`adapters/sandbox`](adapters/sandbox) | Local and OpenSandbox backends, the `SANDBOX_BACKEND` registry | [adapters/sandbox/README.md](adapters/sandbox/README.md) |
| [`sandbox-image`](sandbox-image) | The sandbox container image and OpenSandbox server config | [sandbox-image/README.md](sandbox-image/README.md) |
| [`app/cmd`](app/cmd) | The binaries: `harness`, `harness-web`, `harness-worker`, `bench` | [app/cmd/README.md](app/cmd/README.md) |
| [`bench`](bench) | Coding benchmark run through the real harness | [bench/README.md](bench/README.md) |
| root | The engine, features, facade, stores: what you embed | this page, [docs/](docs) |

The full directory tree is in [docs/layout.md](docs/layout.md); the layering rules in [docs/architecture.md](docs/architecture.md).

## Documentation

| Topic | Page |
|---|---|
| Configuration: `config.yml`, providers and API keys, precedence, trust, instruction files, MCP servers, environment variables | [docs/configuration.md](docs/configuration.md) |
| Permissions and git safety for the local backend | [docs/permissions.md](docs/permissions.md) |
| Features, profiles (`work`, `coding`, `minimal`), skills, writing your own feature, sandbox per run | [docs/features.md](docs/features.md) |
| Infrastructure (Redis, Postgres), local sessions, the sandbox definition | [docs/infrastructure.md](docs/infrastructure.md) |
| Writing a front end against the client contract | [docs/front-ends.md](docs/front-ends.md) |
| Embedding in a website | [docs/embedding.md](docs/embedding.md), `examples/website` |
| Writing a sandbox backend | [docs/sandbox-adapters.md](docs/sandbox-adapters.md) |
| Agent factory (webhooks, unattended PRs) | [docs/factory.md](docs/factory.md) |
| MCP marketplace | [docs/marketplace.md](docs/marketplace.md) |
| MCP server: control the agent factory from Claude Desktop, Claude Code or Cursor (tools, access tokens, security) | [docs/mcp.md](docs/mcp.md) |
| Team product | [docs/team.md](docs/team.md) |
| Architecture and layering | [docs/architecture.md](docs/architecture.md) |
| Building, CI, known gaps | [docs/development.md](docs/development.md) |
| Releasing | [docs/releasing.md](docs/releasing.md) |

## Contributing

Contributions are welcome: see [CONTRIBUTING.md](CONTRIBUTING.md). Report a vulnerability privately, as [SECURITY.md](SECURITY.md) describes.

## License

MIT, see [LICENSE](LICENSE). The standalone modules (`ai`, `core`, `modelinfo`, `hosts/client`, `hosts/tui`, `adapters/sandbox`) carry the same license.
