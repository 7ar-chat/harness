# Benchmark results

Model for every agent: `deepseek-v4.1-flash` through one OpenAI/Anthropic-compatible router. Dec 2026, one machine.

## SWE-bench Lite subset (24 instances: 18 sympy, 6 pytest)

Driver: `bench/swebench_local.py` (shallow clone at `base_commit`, venv per instance, agent runs in the checkout with no
git history, the maintainers' `test_patch` is applied and run afterwards). The 24 are the instances whose gold patch
resolves them in this local environment (`--validate`), out of 30 tried. Raw rows: `swebench-lite/*.jsonl`.

| Agent | Resolved | Mean seconds per instance |
|---|--:|--:|
| harness | 22/24 | 224 |
| omp | 21/24 | 412 |
| opencode | 18/24 | 409 |
| Claude Code (`--bare`) | 16/24 | 467 |

Caveats: one run per instance per agent (a gap of 1-2 instances is noise); the harness's first pass
(`hx-first-pass-ratelimited.jsonl`) hit router rate limits and is discarded, its failed instances were re-run alone with
`LLM_STEP_RETRIES=12`, while the other three agents ran concurrently (24 jobs at once), so their times are inflated and
the harness's are not comparable; Claude Code ran in `--bare` mode (no hooks, memory or CLAUDE.md); Codex not run.

## Built-in tiers (`bench`, 9 hard tasks x 3 runs)

| Agent | Pass |
|---|--:|
| harness | 27/27 |
| Claude Code | 27/27 |
| omp | 27/27 |
| opencode | 26/27 |

Saturated: it does not separate agents.

## Re-run after the fixes (harness only)

Default settings (no retry override): **22/24**, unresolved `sympy-13437` and `sympy-18199`; hard tier 27/27.
Six instances disturbed by the machine sleeping were re-run under `caffeinate`
(`swebench-lite-v2/hx-with-sleep-interrupts.jsonl` is the first pass). `sympy-13437` passed in the first run and failed
here, `sympy-11400` the reverse: one run per instance is noisy.

Fixed:
- A rate-limited model call is retried at least 10 times (was 3), including a 429 relayed inside a 5xx.
- The sweeper no longer interrupts runs its own process is executing (after the machine slept, every heartbeat looked
  stale). The earlier "stdin hang" was this: the Mac slept. Stdin was not the cause.

## What to improve

- Read the `sympy-18199` transcript: it failed both runs and omp solves it.
- Not yet measured: tokens and cost for the other agents, repeated runs for variance, Terminal-Bench, Aider polyglot,
  the other 276 Lite instances. Run long benchmarks under `caffeinate`.
