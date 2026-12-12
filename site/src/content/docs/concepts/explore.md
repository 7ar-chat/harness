---
title: "Explore and code checks"
description: "A read-only explore sub-agent for open-ended questions, and syntax checks after code edits."
---

These two features keep the agent's context small and its edits sound. **Explore** hands an open-ended repository question to a read-only sub-agent so the files it reads never enter the main conversation; add it with `harness.Explore()`. **Codecheck** appends a syntax error to the result of a file edit; it is part of the `coding` [profile](/docs/concepts/features-profiles/).

## Explore: a read-only sub-agent

`explore` is a tool the main agent can call with a self-contained `task`, such as "where is X handled" or "which files would change for Z". It starts a short separate conversation, with its own model, that can only call `read_file`, `search_files` and `list_files`. It returns a report of at most 300 words (paths and line numbers rather than file contents; the report is capped at 6000 characters). Because the files it reads stay out of the main context, every later step is cheaper; with a cheaper model it is cheaper still.

The loop is `ai/agent.Run` with these limits:

| Limit | Value |
|---|---|
| Steps | 12 (`DefaultMaxSteps`); at the limit the explorer is told to write its report |
| Parallel read-only calls per step | 4 |
| One tool result | 8000 characters, then cut |
| `work.subagent` events per call | at most 200; the `end` event always goes out |

The `explore` tool is itself read-only, so [plan mode](/docs/concepts/plan-mode/) keeps it. It needs the sandbox: without file tools the call fails with `no file tools are available (no sandbox)`.

### Choosing the model

The explorer uses `EXPLORE_MODEL`, falling back to `LLM_DEFAULT_MODEL`. In `config.yml` it is `explore_model` or `agents.explore.model`, and a project file may set it (it must be a model you configured). If neither model is set the tool is not installed. Its token usage is added to the run's totals.

```bash
EXPLORE_MODEL=claude-haiku-4-5 harness
```

### Watching it

The explorer reports through `work.subagent` custom events: `toolCallId` (the id of the `explore` call), `phase` (`start`, `step`, `tool`, `text`, `end`), `agent` (`explore`), `step`, `model`, cumulative `usage` and, depending on the phase, `task`, `tool` (`name`, `args` summary, `result` first line, `isError`), `text`, `reportChars` and `failed`. See [Event types](/docs/reference/events/).

In the terminal UI the steps appear live under the `explore` tool call (expand with `ctrl+o`), and `/children` (alias `/subagents`) lists the sub-agent runs of the conversation and opens one. See [Run the CLI and TUI](/docs/quickstart/cli/).

## Codecheck: syntax feedback after an edit

After `edit_file` (or `write_file`, when `AGENT_TOOLS` adds it), a cheap per-extension command checks the file. Only a failure is reported, appended to the tool result so the next step can fix it:

```text
Syntax check failed (python3 -m py_compile app.py, exit 1); fix it before going on:
...
```

It is deliberately not a language server: no build, no type check. A command whose first word is not installed in the sandbox is skipped silently, and one check is bounded by 20 seconds and 1500 characters of output.

| Extension | Default command |
|---|---|
| `.go` | `gofmt -e {path} >/dev/null` |
| `.py` | `python3 -m py_compile {path}` |
| `.json` | `python3 -m json.tool {path} >/dev/null` |
| `.js`, `.mjs` | `node --check {path}` |
| `.sh` | `bash -n {path}` |
| `.rb` | `ruby -c {path} >/dev/null` |
| `.php` | `php -l {path} >/dev/null` |

`CODE_CHECKS` adds or overrides entries as `.ext=command` separated by `;`, with `{path}` standing for the shell-quoted file. An entry with an empty command disables an extension. In `config.yml` the key is `code_checks`.

```bash
CODE_CHECKS='.cjs=node --check {path};.mjs=' harness
```

<div class="callout note">

**When it is on.** Codecheck is part of the `coding` profile. `CODE_CHECKS` adds or overrides commands; a malformed entry fails at startup: `CODE_CHECKS: "go=gofmt" is not .ext=command`. The feature requires the Sandbox feature.

</div>

Parsing is available on its own: `codecheck.Parse(".cjs=node --check {path};.mjs=")` returns the map, and `codecheck.New(extra)` merges it over the defaults.

Related pages: [Artifacts and checkpoints](/docs/concepts/artifacts-checkpoints/), [Sandboxes](/docs/concepts/sandboxes/), [Tools](/docs/concepts/tools/).
