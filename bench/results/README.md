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

## What to improve

- Rate limits: the harness gives up after 3 step retries (about 20 s); other agents keep retrying. Retry longer and honour Retry-After.
- `harness -p` with the prompt piped on stdin as well hung for 10+ minutes; close stdin or reject the combination.
- Missed: `sympy-11400`, `sympy-18199` (omp solves the latter). Read those two transcripts first.
- Not yet measured: tokens and cost for the other agents, a second run for variance, Terminal-Bench, Aider polyglot, the other 276 Lite instances.
