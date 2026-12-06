# The MCP server

harness-web in team mode serves an [MCP](https://modelcontextprotocol.io) server at `/mcp`. It is the product's API for
work: from Claude Desktop, Claude Code, Cursor or any MCP client, a person sees what their agents are doing, what waits
for them, starts work (after the server checked it is not already done or in progress) and acts on it, as themselves.

The built-in assistant ("My assistant", in the web, Telegram and Slack) runs on exactly these tools and no others: they
are defined once in `app/product/mcpserver` and exposed through two adapters, `mcpserver.NewHandler` (MCP over
Streamable HTTP) and `mcpserver.HarnessTools` (a `tools.Provider` for an in-process agent). A test keeps the two
identical (names, descriptions, argument schemas), and another that the assistant is offered exactly this list. The
assistant acts as `work.Actor{Login: <the person>, Channel: assistant|telegram|slack, Assistant: true}`, the channel
being the one the person wrote from, and asks the person to confirm each acting call in the chat (see `docs/team.md`,
"My assistant"). A tool added here is the assistant's too.

Every tool goes through `core/work.Service`, the one work model every surface shares, as
`work.Actor{Login: <token owner>, Channel: mcp}`. The MCP layer decides nothing about permissions: the service applies
the person's project roles and each project's remote-approval setting.

## Tools

| Tool | Arguments | What it returns |
|---|---|---|
| `list_work` | `project_id`, `kinds` (session, task, requirement, run), `states` (queued, running, needs_you, in_review, idle, done, failed, cancelled), `owner`, `query`, `include_closed`, `limit` (1-200) | One line per item, the ones waiting for a person first: kind, id, state and what it waits for, title, project, who is on it (owner, and where it was started from), how long it has been going ("started 2h ago", or when it ended), pull request, link |
| `get_work` | `kind`, `id` | The detail: state, owner, when it started and its last activity, pull request, what it waits for (the pending tool call and its input, the question, the gate) and whether that can be answered from a chat, what was asked, the recent activity, sub-items, and the actions available from here |
| `check_work` | `project_id`, `title`, `body`, `kind` (task, session, requirement), `role`, `parent_id`, `policy` | The verdict (clear, related, duplicate, already_done, decided_against) and the related work: in progress, done, decisions against it. Creates nothing |
| `create_work` | as `check_work`, plus `acknowledged`; `policy` (tasks only): `sandboxed` (default) or `supervised` | The created item and its link; or, when the check blocks, **nothing created**: the related work and an acknowledgement token. The model must show the related work to the person and resubmit with `acknowledged` only after the person confirms |
| `act_on_work` | `kind`, `id`, `action` (approve, deny, answer, steer, retry, raise_budget, gate_approve, gate_reject, merge, cancel), `text`, `budget_usd`, `budget_tokens` | What was done and the item's new state; or, when the action must be taken in the web app, a plain result saying so with the item's link |
| `list_projects` | none | The projects the person is a member of, with their role and ids |
| `whats_waiting` | `project_id`, `mine_only` | Everything waiting for a person (approvals, questions, gates, merges, budgets, repeated failures), grouped by project |

Argument schemas are closed (unknown arguments are refused) and validated on the server for both adapters. Errors come
back as tool results a model can read (`isError: true`), never as protocol errors: an unknown item ("Not found"), a role
that does not allow it ("Not allowed"), invalid arguments ("Invalid request: ..."). A refusal of the remote-approval
gatekeeper (`work.ErrWebOnly`) is not an error: the result says the action was not done and gives the link.
A task is unattended. Under the default policy (`sandboxed`) its agent runs commands inside its sandbox **without asking
anyone**; only pushes to protected branches, secrets, force-pushes, merges and the like are blocked. To approve what the
agent does, create the task with `policy: supervised`: every command, file write and network call then waits for an
approval, which shows up as work that needs the person (and, from the assistant, as a Confirm / Cancel prompt in
Telegram or Slack where the project's remote-approval setting allows it). A chat cannot ask for `autonomous`.
In the assistant, starting work, cancelling it and every other action are confirmed on a button; the confirmation says
what will happen (for a task: whether it will ask before each command; for a cancel: where the task stands).
Approvals are once: approving a tool "always" (for the rest of a run) is web-only in every setting, so no tool offers it.

## Authentication: personal access tokens

The endpoint accepts only `Authorization: Bearer <personal access token>`. The browser session cookie does not
authenticate `/mcp` (it is for external clients), and a token does not authenticate the rest of the API (so a leaked
token cannot mint more tokens or change settings).

People manage their tokens in the web app, **Account → Access tokens · Connect an MCP client**, or with the API:

```
GET    /api/me/tokens                               → {tokens: [AccessToken], mcpUrl}
POST   /api/me/tokens {name, expiresInDays?}        → 201 {…AccessToken, token}   the secret, this once
DELETE /api/me/tokens/{id}                          → 204, the token stops working at once
```

- A token is 256 random bits, `7ar_pat_` followed by 43 base64url characters. It is shown once, when it is created.
- Only its SHA-256 is stored (Postgres table `work_api_tokens`, migration 1610, or `tokens.json` beside `team.json`
  without Postgres), with its name, a hint (its first characters, to recognise it), when it was created and last used,
  an optional expiry (1 to 366 days) and when it was revoked. Revoked tokens stay listed.
- A missing, unknown, revoked or expired token answers 401. So does a token whose account waits for approval or was
  rejected.
- Each token is rate-limited (2 requests a second, bursts of 30; 429 with `Retry-After` beyond that), and a person has at
  most 50 active tokens (the count and the creation are one step, so concurrent requests cannot go past it).
- The server logs each tool call with the login and the token's id, never the token. The last-used time is written at
  most once a minute per token.
- The endpoint is stateless (no MCP session is kept between requests), so it works behind several replicas.

## Connecting a client

The web page fills these in with the server's address and the token just created. With `https://7ar.example.com`:

Claude Code:

```sh
claude mcp add --transport http 7ar https://7ar.example.com/mcp --header "Authorization: Bearer 7ar_pat_…"
```

Claude Desktop (`claude_desktop_config.json`, through [mcp-remote](https://www.npmjs.com/package/mcp-remote), which needs
Node.js):

```json
{
  "mcpServers": {
    "7ar": {
      "command": "npx",
      "args": ["-y", "mcp-remote", "https://7ar.example.com/mcp", "--header", "Authorization:${AUTH_HEADER}"],
      "env": { "AUTH_HEADER": "Bearer 7ar_pat_…" }
    }
  }
}
```

Cursor and other clients that speak Streamable HTTP:

```json
{
  "mcpServers": {
    "7ar": { "type": "http", "url": "https://7ar.example.com/mcp", "headers": { "Authorization": "Bearer 7ar_pat_…" } }
  }
}
```

## Security notes

- **A token acts as you.** Whatever you can see and do in your projects, a client holding your token can too, from
  wherever it runs. Give each client its own token, set an expiry, and revoke a token you no longer use or that may
  have leaked: revocation takes effect on the next request.
- **Remote approvals are limited by each project.** From a chat the person may not see the diff, the command or the pull
  request, so the work service asks the project's remote-approval setting before an approval, a gate, a merge or a
  budget change from MCP (`none`: everything goes to the web; `safe`, the default: safe approvals, answers, gates,
  retries and cancels; `all`: everything but "always" approvals and merges, which stay web-only in every setting).
  Refused actions return the item's link so the person finishes in the web app.
- **Secrets stay in the web.** Under `safe` a chat does not approve a call that reads or touches a file that holds
  secrets: `.env` and `.env.*` (not `.env.example`), `*.pem`, `*.key`, `id_rsa*` and the other SSH keys, `credentials`,
  `.aws`, `.ssh`, `.npmrc`, `.netrc`, `.pgpass`, `.git-credentials`, kubeconfigs, `secrets.yaml` and the like, in a file
  argument or anywhere in a command line. The refusal says why and the person decides in the web app. `all` approves
  them like any other call. The match is deliberately broad: a refusal only moves the decision to the web.
- **Starting work is checked on the server.** `create_work` refuses to create work that duplicates work in progress, was
  already done or goes against a team decision until the person acknowledges the related work; the token binds the
  draft, so it cannot acknowledge something else.
- The endpoint sits behind the web server's Host and Origin guards: a browser on another origin cannot call it.

## Embedding the adapters

```go
// The MCP endpoint (product does this when Options.Tokens and the work service are set):
mux.Handle("/mcp", mcpserver.NewHandler(mcpserver.Options{
	Deps:    mcpserver.Deps{Work: svc, Projects: projects},
	Tokens:  tokenStore,                 // core/apitoken.Store, adapters/store/tokenstore
	Allowed: accountIsApproved,          // optional
}))

// The same tools for an in-process agent, acting as the run's user from the assistant's channel (product's assistant
// passes its own ActorFunc, which takes the channel the run came from):
opts.Tools = append(opts.Tools, mcpserver.HarnessTools(mcpserver.Deps{Work: svc, Projects: projects}, mcpserver.AssistantActor))
```
