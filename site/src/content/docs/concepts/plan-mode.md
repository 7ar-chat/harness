---
title: "Plan mode"
description: "Plan mode makes a run read-only so the agent investigates and proposes a plan; update_plan and ask_user keep the user in the loop."
---

**Plan mode** (`RunOptions.Mode`) removes every tool that could change something, so a run can only investigate and propose. The `plan` feature adds the todo list and the questions to the user. The built-in [profile](/docs/concepts/features-profiles/) does not include it: add `harness.Plan()` (the web product does).

## Plan mode is enforced by the tool set

A run has a mode, `build` (the default) or `plan`. In a plan run the engine drops every tool that is not read-only before the model is called, so the restriction is the tool set, not a sentence in the prompt. A plan run keeps:

- tools that declare themselves read-only (`tools.ReadOnly`): file reads, searches, listings, `job_output`, `load_skill`, the `explore` sub-agent and MCP tools annotated `readOnlyHint`;
- `update_plan` and `ask_user`, which only touch the run's own plan and questions.

Command execution, file writes, memory writes and every tool that does not say it is read-only are not offered. The run's prompt gets an extra section asking for an investigation and a concrete plan the user can approve.

This program sends the same message in both modes and prints the tools the model was offered. It runs offline with the scripted `llmtest` model:

```go
package main

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/7ar-chat/harness/sdk"
	"github.com/7ar-chat/harness/ai/llm/llmtest"
	"github.com/7ar-chat/harness/config"
	"github.com/7ar-chat/harness/core/agui"
	"github.com/7ar-chat/harness/core/sandbox/sandboxtest"
)

func main() {
	os.Setenv("LLM_PROVIDER", "openai")
	os.Setenv("LLM_MODELS", "m")
	os.Setenv("LLM_DEFAULT_MODEL", "m")
	cfg, err := config.Load()
	check(err)

	// The scripted model records the tool names each request offers.
	var offered []string
	model := llmtest.NewFunc(func(c llmtest.Call) llmtest.Turn {
		if len(c.Tools) > 0 {
			offered = offered[:0]
			for _, t := range c.Tools {
				offered = append(offered, t.Name)
			}
			sort.Strings(offered)
		}
		return llmtest.Turn{Chunks: llmtest.Text("Here is the plan.")}
	})

	h, err := harness.New(harness.Options{Config: cfg, Models: llmtest.Factory{M: model}, Backend: sandboxtest.NewBackend(),
		Features: append(harness.ProfileCoding(), harness.Plan())})
	check(err)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	go func() { _ = h.Run(ctx) }()

	th, err := h.NewThread(ctx, "alice", "")
	check(err)
	for _, mode := range []harness.RunMode{harness.ModeBuild, harness.ModePlan} {
		run, err := h.Send(ctx, "alice", th.ID, "what would you change?", harness.RunOptions{Model: "m", Mode: mode})
		check(err)
		for ev := range h.Events(ctx, run.ID, 0) {
			if agui.IsTerminal(ev.Type) {
				break
			}
		}
		fmt.Printf("%s run offers: %s\n", mode, strings.Join(offered, " "))
	}
}

func check(err error) {
	if err != nil {
		fmt.Println("error:", err)
		os.Exit(1)
	}
}
```

Output:

```text
build run offers: ask_user edit_file execute_command job_kill job_output read_file update_plan
plan run offers: ask_user job_output list_files read_file search_files update_plan
```

<div class="callout note">

**Custom tools are dropped too.** A tool you add with `Options.Tools` stays out of plan runs unless it implements `ReadOnly() bool` and returns true. Mark pure lookups read-only; leave anything with a side effect unmarked. See [Tools](/docs/concepts/tools/).

</div>

### Choosing the mode

| Where | How |
|---|---|
| Library | `harness.RunOptions{Mode: harness.ModePlan}` on `Send`, or `ResumeRequest.Mode` on `Resume` |
| HTTP | `"mode": "build"` or `"plan"` in `POST /api/threads/{id}/runs` (and in `.../resume`); see the [HTTP API](/docs/reference/http-api/) |
| Terminal UI | `/plan` and `/build`; `tab` toggles |

An empty mode keeps the mode of the thread's previous run. The mode is stored on the run record, so a worker process honours it, and resumed runs and compactions inherit it. Any other value fails with an `ErrInvalidRequest` error: `mode must be build or plan, not "..."`.

## The plan tools

`update_plan` and `ask_user` come from the `plan` feature.

| Tool | What it does |
|---|---|
| `update_plan` | Replaces the thread's todo list. Items have `id`, `title` and `status` (`pending`, `in_progress`, `completed`); at most 50 items, titles up to 300 characters, ids unique. The new list is saved with the thread and sent as a state snapshot (`{"plan": [...]}`) so a UI can show it. The result says how many are completed and warns when more or fewer than one item is in progress. |
| `ask_user` | Pauses the run with a question for the user (up to 8 options, optional free text). The answer arrives with a `Resume` and becomes the tool's result. |

`update_plan` is also a stop guard: if the agent tries to finish with unfinished items in a plan it wrote or updated *in that run*, it is reminded once or twice to continue or to mark the items done or removed. A plan left by an earlier run never blocks an answer.

Related pages: [Threads, runs and events](/docs/concepts/threads-runs-events/), [Approvals and permissions](/docs/concepts/approvals-permissions/), [Event types](/docs/reference/events/).
