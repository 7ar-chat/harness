# Harness vs FreeHand (microsoft/FreeHand 67a9683, freehand 0.1.5), 2026-12-12

Same router, same tasks, both behind a local proxy that records token usage (usage-*.jsonl; opus usage not saved).

| Run | Harness | FreeHand |
|---|---|---|
| deepseek-v4.1-flash, SWE-bench Lite subset (24) | 20/24, 270 s, 17.6M in (2.4M uncached), 219k out, 728 calls | 22/24, 159 s, 9.9M in (1.7M uncached), 185k out, 559 calls |
| deepseek-v4.1-flash, hard tier (9 x 2) | 18/18, 62 s, 1.76M in, 174 calls | 18/18, 53 s, 0.96M in, 129 calls |
| claude-opus-5-5, hard tier (9 x 1) | 8/9, 38 s, 595k in, 57 calls | 9/9, 27 s, 206k in, 33 calls |

Request before any work: harness 13 tools, ~17.7k chars; FreeHand 1 tool, ~3.6k chars.
The router reported no cached tokens for claude-opus-5-5. One or two instances either way is noise (the harness scored
22/24 on this subset in the previous run).
