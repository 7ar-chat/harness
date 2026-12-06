# Team mode: projects, shared sessions and the global agent

`harness-web -team` turns the web host into a multi-user app. Several people log in (OpenID Connect), share
**projects** (a repository each) and see all of a project's agent **sessions** (threads), with who wrote each
message. Every user also has a **global agent** (the supervisor) that watches their sessions. Memory is
per project (shared by its members) and per user (global).

```
OIDC_ISSUER=https://idp.example.com OIDC_CLIENT_ID=… OIDC_CLIENT_SECRET=… \
OIDC_REDIRECT_URL=https://harness.example.com/auth/callback OIDC_SESSION_KEY=$(openssl rand -hex 32) \
POSTGRES_HOST=db …  harness-web -team -addr 0.0.0.0:8080
```

Without `POSTGRES_HOST` the sessions are kept on disk (`~/.har/sessions`, with the team data in `team.json` beside
them), which suits one machine. For development, `harness-web -team -dev-users -local` (loopback only, no OIDC)
acts as the user named by the `X-Harness-User` header.

## Model

| | |
|---|---|
| user | a person from the identity provider; the key is the *login* claim (`OIDC_LOGIN_CLAIM`, default `preferred_username`, else the verified email, else `sub`). Pick a claim that never changes for a person. |
| project | name, repository URL, default branch, GitHub installation. Members have a role: **owner** (members, settings, repository, delete), **member** (create sessions, send, steer, approve), **viewer** (read only). A project always has an owner. |
| session | a thread. A project session is visible to every member; it is *stored* under the login of its creator, and members act on it through the web layer, which checks membership (404 for non-members, 403 for a role that is too low) and records the real actor. Personal sessions (no project) stay private to their owner. |
| message author | `store.Message.AuthorLogin / AuthorKind / OnBehalfOf`: the user who typed a message or steer, or the supervisor acting for a user. The UI shows it; in a session with several speakers the model also sees `[alice] …` before each user message. Single-author sessions keep their old prompts. |
| audit | `GET /api/projects/{id}/audit`: who sent, steered, approved (with the tool), cancelled, changed members or memory. |
| memory | `GET/POST /api/memory[?project=ID]`. Agents in a project session read and write the **project** memory (so no member's personal memory leaks into a shared session); in personal sessions and in the supervisor, the user's own. |
| live feed | `GET /api/events` (SSE): `thread.created`, `run.started`, `run.finished` (with status `waiting_approval`, …), `member.changed`… filtered by what the subscriber may see. `GET /api/overview` is the matching snapshot. Shared between replicas when `REDIS_HOST` is set (see *Several replicas*). |
| seen / unread | `GET /api/seen` → `{threadId: lastSeen}`, `POST /api/seen {threadId, at?}`: the caller's last visit to each thread, stored per user (Postgres table `work_thread_seen`, or `team.json`). A thread is unread when its `updatedAt` is later; one never visited counts as seen. `at` defaults to now and never moves backwards, so several devices converge on the latest visit. The bundled web UI reads the map from `GET /api/seen` and records a visit when a thread is opened (updating the dots at once, then `POST /api/seen`); only against a server without the endpoint (404/501, single-user mode) does it keep the map in the browser's local storage. |

Invitations: `POST /api/projects/{id}/invites {email, role}`. A user with that email already known is added at
once; otherwise the invite is claimed when the email logs in (only a **verified** email claims invites).

## Login (OIDC)

The server runs the authorization-code flow with PKCE (`/auth/login`, `/auth/callback`, `POST /auth/logout`) and
keeps a signed HttpOnly `SameSite=Lax` cookie, so the SSE streams (which cannot send headers) authenticate and no
token reaches JavaScript. `OIDC_ALLOWED_DOMAINS` restricts logins by email domain. `OIDC_SESSION_KEY` signs the
cookie; set it, or sessions end at every restart.

The web app has its own sign-in page: it lists the configured ways to sign in (`GET /auth/providers`) and a visitor
without a session lands on it instead of being redirected.

## Enterprise sign-in through a trusted gateway

A company that already authenticates people in front of its internal apps (oauth2-proxy, Pomerium, Cloudflare Access, an
API gateway in front of the identity provider) can pass who the person is in request headers, next to or instead of OIDC:

```sh
HARNESS_TRUST_IDENTITY_HEADERS=1                 # turn it on (team mode); the server refuses to start without the secret
HARNESS_IDENTITY_HEADER_SECRET=<32+ random chars> # the gateway sends it in X-Harness-Gateway-Secret on every request
HARNESS_IDENTITY_LOGIN_HEADER=X-Forwarded-User    # the user's login (required); default shown
HARNESS_IDENTITY_EMAIL_HEADER=X-Forwarded-Email   # optional; default shown
HARNESS_IDENTITY_NAME_HEADER=X-Forwarded-Name     # optional display name; default shown
HARNESS_IDENTITY_SECRET_HEADER=X-Harness-Gateway-Secret   # the name of the header that carries the secret
```

- A request is accepted as the named user only when it carries the shared secret (compared in constant time). Identity
  headers with **no** secret, or a wrong one, answer `401`: they are never read as anonymous and never fall through to the
  cookie login, so a client that reaches the server around the gateway cannot choose who it is. The secret must be at
  least 16 characters.
- A request with neither the secret nor the login header goes on to the session cookie (OIDC or GitHub sign-in, when
  configured), so both can run together; without them it is `401`.
- The first request of a person creates their account, **approved** (the gateway already admitted them); later changes of
  email or name are recorded. `HARNESS_ADMINS` names the administrators by login or email as usual. The login is lower-cased
  and must be one token without spaces.
- **The server must be reachable only through the gateway** (a private network, a firewall rule, or the gateway as the only
  published port). The shared secret is the only proof that a request came through it; rotate it by changing both sides.
  The gateway must also strip any identity headers a client sends itself before adding its own.
- With only this login configured, the server no longer needs `HARNESS_WEB_TOKEN` to listen on a public address.

## Sign-up with GitHub, and approval

Set `GITHUB_LOGIN_CLIENT_ID` and `GITHUB_LOGIN_CLIENT_SECRET` (a GitHub **OAuth App**, not the GitHub App below; its
callback URL is `$HARNESS_PUBLIC_URL/auth/signin/github/callback`, and `HARNESS_PUBLIC_URL` is required) to add
*Continue with GitHub* to the sign-in page. It works next to OIDC or alone, and shares the session cookie
(`OIDC_SESSION_KEY`, or `HARNESS_SESSION_KEY` when there is no OIDC).

- A GitHub account becomes the user `github_<username>`. The prefix keeps it from ever being taken for a login the identity
  provider hands out. If the **verified** primary email of the GitHub account is already the email of a user, that user is
  signed in instead (same person, same projects). A GitHub rename creates a new account.
- A new account is **pending**: the person gets a session, but every route except `GET /api/me` answers `403
  pending_approval`, and the app shows a "waiting for approval" screen until an admin approves. Accounts created by the
  identity provider (OIDC) are approved at once, as are the admins and every account that existed before approvals, unless
  `OIDC_REQUIRE_APPROVAL=1` (set it when the provider lets anyone register: Authentik, Zitadel, Keycloak...).
- `HARNESS_ADMINS` (comma-separated logins or emails) names the admins. They get an **Admin** page (`#/admin`) listing the
  accounts by status with *Approve* and *Reject* (`GET /api/admin/users?status=`, `POST /api/admin/users/{login}/approve|reject`).
  A rejected account stays rejected when it signs in again; an admin cannot be rejected.
- With `SMTP_HOST`, `SMTP_PORT` (587 STARTTLS, 465 TLS), `SMTP_USER`, `SMTP_PASSWORD` and `SMTP_FROM`, the admins are emailed
  when someone signs up (the emails in `HARNESS_ADMINS`, and the email of each admin named by login). Without SMTP the
  requests still appear in the panel.

Accounts without a picture get a generated avatar.

## Git hosts: GitLab, Gitea and plain git

Besides GitHub (through the GitHub App), projects can live on **GitLab**, **Gitea / Forgejo** and any plain git host over
HTTPS or SSH. It needs team mode and `HARNESS_SECRET_KEY` (tokens and SSH keys are sealed with it, like the connectors); the
migration `0800_git_hosts.sql` adds the registry table (without Postgres it is `githosts.json` beside `team.json`).

**Git host trust (Admin, Git hosts).** An administrator registers the hosts that may be used: the host name, its kind
(`gitlab`, `gitea`, `git`), the web address, the SSH host and port if they differ, and the **SSH host keys** (`known_hosts`
lines; *Read keys from the host* fetches them with the server's own SSH client for you to compare with what the host
publishes). An optional shared **service token** serves people who saved none of their own. Nothing else can be reached:

- a clone, fetch or push of a repository whose host is not registered is refused before any command runs (the repository
  is `host/group/project`; GitHub.com keeps `owner/name`);
- the GitLab and Gitea API clients only talk to the registered web address, never follow a redirect to another host, and
  send the token of the user on whose behalf they act;
- SSH connections use `StrictHostKeyChecking=yes` against the registered keys only, ignore the user's ssh config, and a host
  with no registered key is not reached over SSH;
- the page lists the host names the sandbox needs for each host and warns when `SANDBOX_EGRESS_ALLOWLIST` does not include them
  (the sandbox's network policy stays yours to configure: the registry cannot open a firewall).

**Profile, Git access.** Each person keeps a personal access token and/or an SSH key per host. A token is checked against
the host (`GET /user`) and sealed; an SSH key is generated on the server (ed25519), the **public key is shown** to add to the
account on the host and the private key never leaves the server in clear. Tokens and keys are never returned by any
endpoint, never logged, and masked in every tool result and error (`forge.Redact`, which also knows `glpat-` tokens). The
clone and push get them through the environment of the one command that needs them (never the command line, never a file
that outlives it); the agent holds no push credential.

**What the agent can do.** On a GitLab or Gitea repository `open_pr` (a merge request there), `pr_status`, `ci_log` and
`pr_comments` work as on GitHub: `forge.Multi` routes each repository to its provider behind the same `factory.Forge`
interface, and the pull request loop (CI, review, merge) runs on them too. GitLab CI is read from the head commit's
pipeline jobs and the failing job's trace; Gitea reports through commit statuses (its API serves no job logs, so `ci_log`
is empty there). Rebase merges merge as a merge commit on GitLab; Gitea takes squash, merge and rebase. A plain git host has
no API: the branch is pushed and a person opens the change. **Requirements** import issues from a project's repository on
any of them (`POST /api/projects/{pid}/requirements/import/issues`, dedupe by host, repository and issue number).

A project's repository URL may be `https://host/group/project`, `ssh://git@host:port/group/project` or `git@host:group/project.git`.

## GitHub

Set up a **GitHub App** (repository contents: read & write; pull requests: read & write if agents open them) and give
the server `GITHUB_APP_ID`, `GITHUB_APP_SLUG` and `GITHUB_APP_PRIVATE_KEY` (or `…_FILE`). A project owner sets the
repository URL, installs the App on that repository and presses *Check again*
(`POST /api/projects/{id}/github/connect`), which finds the installation. When a session's sandbox is created the
repository is cloned into `/workspace/repo` on a branch `har/<thread>`; the clone and pushes use a short-lived
installation token (never a member's personal token), kept in a credential file of the sandbox and renewed at the
start of each run. Public repositories clone without an App. The token is never placed on a command line.

## Projects, templates and preview

A project does not need a repository. Creating one from the UI offers a **template** (React + Vite, Astro, Python API with
FastAPI, Node API with Express, Slidev presentation, static website) or a blank project; `GET /api/templates` lists them and
`POST /api/projects` takes `"template": "<id>"` instead of `repoUrl`. A template is a directory under
`app/product/templates/` with a `template.json` (what the picker shows) and the files of the new project.

**Where the files live.** The sandbox is a working copy; the project's canonical copy is a git bundle in the blob store
(`projects/<id>/repo.bundle`). Every session of the project starts from it: `/workspace/repo` is a clone on the branch
`har/<thread>`, and when a run ends the session's changes are committed, merged with what other sessions saved meanwhile
and written back (under a lock, so parallel sessions cannot overwrite each other). A change that cannot be merged
cleanly keeps the session's work on a `conflict/har/<thread>` branch, which the next sessions are told about; main keeps the
other session's version. `node_modules`, `.venv` and `__pycache__` are never saved. A project with a repository URL is
unchanged: it is cloned from GitHub and pushed by the agent.

The blob store is the database by default. For S3, for example RustFS deployed on Dokploy, set `ARTIFACTS_S3_ENDPOINT`
(`http://rustfs:9000` on `dokploy-network`), `ARTIFACTS_S3_BUCKET`, `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`
(`ARTIFACTS_S3_CREATE_BUCKET=true` creates the bucket at startup); path-style addressing is the default. Artifacts and
the thread checkpoints use the same store. Keep a copy of the bucket off the Dokploy host: it is the only copy of the
projects' files. Deleting a project deletes its bundle.

**`.har/project.yaml`** says how a project runs. It is in the repository, so the agent can change it and it is versioned:

```yaml
install: npm install            # optional; re-run when package.json, a lock file or requirements.txt changes
run: npm run dev                # started in /workspace/repo as a detached process
port: 5173                      # the port the app listens on (0.0.0.0)
base: app                       # app: the app serves itself under $PREVIEW_BASE; strip (default): the proxy removes the prefix
```

**Preview.** The agent starts the app with its `preview_start` tool (and has `preview_logs` and `preview_stop`); it runs in
the sandbox the session already works in, so edits show through the dev server's own hot reload. The session page has a
*Preview* tab that frames `/preview/<thread>.<mac>/`, which harness-web proxies (HTTP and WebSocket) to the sandbox's port
(`sandbox.PortExposer`: Daytona preview links, OpenSandbox endpoints, the local backend's loopback). The preview lives as
long as the sandbox: when the sandbox is replaced or expires, ask the agent to start it again.

The app is code the agent wrote, so it is kept away from your session:
* the address is a bearer link (an HMAC of the thread id with `HARNESS_SECRET_KEY`); the UI shows it to members of the project;
* it is framed with `sandbox` (no `allow-same-origin`) and answered with a `Content-Security-Policy: sandbox` header, so it runs
  in an opaque origin and cannot call the product's API with your cookies; for the same reason `localStorage` and cookies are
  unavailable to it;
* the visitor's `Cookie` and `Authorization` headers are not forwarded to it and its `Set-Cookie` is dropped.

The sandbox's egress policy still applies: `SANDBOX_EGRESS_ALLOWLIST` must include the package registries the templates use
(`registry.npmjs.org`, `pypi.org`, `files.pythonhosted.org` are in the default list of `docker-compose.prod.yml`).

## My assistant (the supervisor)

`GET /api/supervisor` returns the caller's supervisor thread (kind `supervisor`), "My assistant". People reach it from
the web, Telegram and Slack; it tells them what needs them, who is already on something and how far along, what was
already done or decided against, unblocks stuck agents and starts work. It runs without a sandbox and **on the same
tools as the MCP server** (`docs/mcp.md`): `list_work`, `get_work`, `check_work`, `create_work`, `act_on_work`,
`list_projects`, `whats_waiting`, defined once in `app/product/mcpserver` and offered to the assistant through
`mcpserver.HarnessTools` (`app/product/assistant.go`). Everything goes through the work layer (`core/work.Service`) as
the user, recorded as done by the assistant on their behalf (messages, audit log):

* **The channel is the run's.** The bridges record the channel on the messages they put in the assistant thread
  (`harness.Author.Via` → the message's `via` metadata); a run acts as `work.Actor{Channel: telegram|slack}` when the
  person's latest message came from Telegram or Slack, otherwise (the web page, a `[watcher]` batch) as
  `ChannelAssistant`. Every one of them is remote, so each project's remote-approval setting decides what may be done
  from the chat: in a `safe` project a push is not approved from Telegram, the assistant gets the item's link instead.
* **Creating work goes through the server's check.** `create_work` creates nothing that duplicates work in progress,
  was already done or goes against a team decision until the person acknowledges the related work (the token of the
  check); the prompt has the assistant call `check_work` first and report what exists.
* **Acting is confirmed, call by call.** Approving, denying, retrying, raising a budget, passing or sending back a gate,
  merging and cancelling, steering someone else's work, and a `create_work` that acknowledges related work pause for
  the person's confirmation in the chat (a BeforeTool hook of the supervisor feature; Confirm / Cancel buttons in the
  web, Telegram and Slack, with a sentence saying what will happen). Reads, `check_work`, a clear `create_work`,
  steering one's own work and answering a question are not asked again; neither is an action the server would refuse
  from this channel (it fails with the web link). There is no "always" for the assistant: the confirmation is asked
  for every call whatever the run's mode, and the resume API drops `always` on the assistant's thread.

`PUT /api/supervisor/settings {watch, stuckMinutes}` turns on the watcher: work that waits for the user, fails,
or runs silently for `stuckMinutes` is queued and, in batches (at most every two minutes), put to the assistant
as a `[watcher]` message that it turns into one short message: what needs the person, each with a suggested action.

## Memory

Three layers, all with the same API (`/api/memory`): **project** (`?project=ID`, shared by members), **me in this
project** (`?project=ID&mine=1`, private; used when that user is the one asking) and **global** (no parameter,
personal sessions). In a shared session the agent sees the project layer and the asking user's private layer, never
another member's.

What an agent gets at the start of a run (`features/memory/recall.go`):

1. the **pinned** entries (`metadata.pinned`, up to 2,500 characters) of every layer: the always-on block. The
   repository's `AGENTS.md` (or `CLAUDE.md`) is imported as a pinned entry when a project is imported from GitHub
   and on demand (`POST /api/projects/{id}/memory/import-agents`); `GET /api/projects/{id}/memory/export` renders the
   memory as markdown to commit back;
2. the entries that **match the user's last message**, by words (with light stemming and stop-word filtering) and, with
   an embedder, by meaning; at most 6, within a character budget;
3. with no match, the latest decisions, facts and constraints.

Pending proposals are never recalled. The agent can also `memory_search` (both layers, results labelled) and
`memory_create` with `audience: "me"` for personal preferences.

**Learning.** After every completed run a model (`HARNESS_MEMORY_EXTRACT_MODEL`, default the run's own) reads the
exchange and proposes durable knowledge: decisions and their reason, conventions, constraints, commands that worked,
pitfalls, preferences. Each candidate is compared with the entries that look like it: a new fact is added, a changed
one becomes a **proposed update** of its entry, a known one is skipped. Everything arrives as `pending` and is used
only after a member keeps it in the review queue, unless `HARNESS_MEMORY_EXTRACT_AUTOCONFIRM=true`, which writes
them as active entries at once (nothing in the exchange is then checked by a human before it is recalled). On by default in team mode; `HARNESS_MEMORY_EXTRACT=false` turns it
off. An entry that changes keeps its previous versions in `metadata.history` (10 kept, newest first) with the thread
that changed it.

**Embeddings.** `HARNESS_MEMORY_EMBEDDING_BACKEND=openai` (with `_URL`, `_KEY`, `_MODEL`; the URL and key default to the
LLM's) gives entries and queries vectors from an OpenAI-compatible `/embeddings` endpoint; they are stored per entry
(`work_memory_embeddings`), recomputed when the text changes, and compared in the application, which is fine for the
few thousand entries a memory holds (move to pgvector beyond that). Without it the "simple" backend is word overlap.

**Measuring.** `GET /api/memory/stats` shows counts and what the service did (runs with recall, items recalled,
proposals made and skipped, embeddings). `go test ./features/memory -run Eval -v` prints recall@1, recall@3 and MRR on
a small paraphrase benchmark, for words alone and with embeddings (set `HARNESS_EVAL_EMBEDDING_URL` to try a real
model); regression floors fail the test if ranking gets worse. On that benchmark words alone find a paraphrased
question's memory in the top three only a third of the time, which is why embeddings matter.

**Storage.** Postgres, or with the local store the journal (`journal.jsonl`) now persists memory entries too (they were
volatile before). Coding agents need `MEMORY_IN_CODING=true`; team mode sets it.

## Profile and connectors

Each user has a **display name** (default: first and last name from the identity provider's `given_name` /
`family_name`, else `name`; their own choice survives later logins) and an uploaded **avatar** (PNG, JPEG, WebP or
GIF up to 512 KB, type checked from the bytes; no SVG), shown on every message, member list and session.
`PATCH /api/me/profile`, `PUT/DELETE /api/me/avatar`, `GET /api/users/{login}/avatar`.

**Connectors** (`GET /api/connectors`; tokens are stored encrypted with `HARNESS_SECRET_KEY`, else the OIDC session key):

* **GitHub — project import.** Give the GitHub App OAuth credentials (`GITHUB_APP_CLIENT_ID`,
  `GITHUB_APP_CLIENT_SECRET`; callback `<public url>/auth/github/callback`, set `HARNESS_PUBLIC_URL` behind a proxy).
  A user links their account; `GET /api/connectors/github/repos` lists the repositories they can reach through the
  App's installations and `POST /api/projects/import {repo}` creates the project already connected to its installation
  (the server looks the repository up with the user's own token; the client's word is not trusted).
* **Telegram — talk to your assistant.** Create a bot with @BotFather and set `TELEGRAM_BOT_TOKEN`
  (`TELEGRAM_BOT_USERNAME` optional). The profile page shows a deep link with a one-time code; `/start <code>`
  links the chat. Messages go to the assistant (steer, answer its question, or a new run), its replies come back,
  and an approval it waits for arrives with Approve / Deny buttons; `/status` lists sessions. Sessions that wait for
  a user with Telegram linked produce a short note (unless the watcher is on, which hands them to the assistant).
  The bot long-polls, so no public webhook is needed; run it in one replica only.
* **Slack — talk to your assistant.** Create a Slack app (api.slack.com/apps, "From scratch") and set
  `SLACK_BOT_TOKEN` (the `xoxb-` Bot User OAuth Token) and `SLACK_SIGNING_SECRET` (Basic Information). In the app:
  *OAuth & Permissions* → bot scopes `app_mentions:read`, `chat:write`, `im:history`, `im:write`, `users:read`, plus `channels:read`,
  `groups:read` and `channels:join` for project channels;
  *Event Subscriptions* → on, request URL `https://<host>/api/slack/events`, bot events `app_mention` and
  `message.im`; *Interactivity* → on, request URL `https://<host>/api/slack/interactive`; *App Home* → allow
  messages from the Messages tab. Install the app to the workspace (reinstall after changing scopes). Every request
  is checked against the signing secret. The profile page shows a one-time code: send `link <code>` to the app in a
  direct message. After that a direct message, or an `@mention` in a channel (answered in its thread), goes to the
  assistant exactly like a Telegram message; approvals and confirmations it waits for arrive as direct messages with
  Approve / Deny (Confirm / Cancel) buttons (never in a channel), `status` lists sessions, and sessions or factory tasks that need the user produce a
  direct message. Unlinked Slack users are told how to link. Slack calls the server, so it must be reachable from
  the internet; run the bridge in one replica only.
  **Project channel and choices.** An owner can set a *Slack channel* (`#name` or id) in the project's settings;
  the app joins a public channel (invite it to a private one) and says hello there. From then on the project's
  sessions are announced once in that channel, for the whole team: a question, a failure, a blocked factory task.
  A tool approval still goes to the person it concerns as a direct message. Without a channel every linked member
  gets a direct message. A question that offers choices (`ask_user` options) is rendered as one button per choice
  (a select menu past five); the owner and the members of the project may press one, and the press answers the
  session. A question that also takes free text says where to type it.

**Capabilities.** The Capabilities tab of a project (owners edit, members read) and the profile card manage the MCP servers a
run may use: a shipped catalog (Exa is on by default) plus custom servers, per project and per user. A project thread uses only the
project's servers, a personal thread only the user's own. Keys are sealed with the same `HARNESS_SECRET_KEY`. See
[marketplace.md](marketplace.md).

## Wiring it yourself

`harness.Options` gains `MemoryKey` (which memory a run uses) and `Tools`/`Features` for the supervisor and
`httpapi.RepoCheckout`; `httpapi.Options` gains `Team`, `OIDC`, `Supervisor` and `GitHub`.
`app/cmd/harness-web/build.go` is the reference composition.

## Several replicas

Starting work (web, MCP, the assistant and the triggers) is checked for duplicates under a per-project lock. With
Postgres the lock is also a Postgres advisory lock (`pg_advisory_lock`), so it holds across replicas; without it the
lock is the replica's own, which is enough with one replica.

Run `harness-web -team` behind a load balancer as several replicas with Postgres (`POSTGRES_HOST`, shared team
tables and sessions) and Redis (`REDIS_HOST`, plus the usual `REDIS_PORT`, `REDIS_PASSWORD`, `USE_SENTINEL`…).
With `REDIS_HOST` set, each replica publishes the feed events it produces on the Redis channel `work:feed` and
delivers those of the others, so a browser connected to replica B sees a run started through replica A, filtered
by what its user may see like any other event. Without `REDIS_HOST` the feed stays in the process (a single
replica, or the local file store), exactly as before.

* Delivery is best effort, like the feed itself (pub/sub, no replay): a client that was disconnected refetches
  `/api/overview` on reconnect.
* **Runs through a shared queue and workers.** By default each replica queues and executes its own runs in process. With
  `HARNESS_RUN_QUEUE=redis` (needs `REDIS_HOST` and Postgres) the run queue, the event log and the runtime coordination live in
  Redis, so any replica can stream, cancel or steer a run another process executes, and `harness-worker` processes
  (`hosts/worker`) consume the queue. `HARNESS_WEB_RUNS=0` makes a replica only queue (it never executes runs): the
  deployment shape "web replicas + workers". The workers need the same `POSTGRES_*`, `REDIS_*`, `HARNESS_SECRET_KEY` and
  `ARTIFACTS_S3_*` settings. A production-shaped suite of this topology: [e2e-stack.md](e2e-stack.md).
* The **watcher** runs in every replica and reacts to the events its own replica produced, so an attention note
  is queued once. Stuck-run reports are claimed in Redis (`work:feed:claim:stuck:<run>`, 24 h) so only one
  replica reports a run that went quiet.
* The Telegram and Slack bridges run in one replica only (Telegram long-polls; Slack's answers are matched with in-memory state); it still hears the events of the others.
* In code: `product.Options.Bus` takes any `product.FeedBus` (`redisx.NewFeedBus(rdb)` for Redis,
  `product.NewMemBus()` for tests and servers in one process).

## Known limits

* A thread stays stored under its creator's login; deleting that user's data would need a transfer step.

## Trying it locally with OIDC

`examples/dev-oidc/run.sh` starts Dex in Docker (users `alice@example.com` and `bob@example.com`, password
`password`) and `harness-web -local` on http://localhost:8080 with OIDC login (`OIDC_LOGIN_CLAIM=name`, so the
logins are `alice` and `bob`). A user's first login registers them; projects can then be shared by invite or by
login. With `-local` in team mode every session gets its own local sandbox directory.

## One command

`./start.sh` installs and runs the whole app on one machine (Postgres, Redis, Dex, harness-web) and writes a `.env` with
unique secrets: see [quickstart.md](quickstart.md).

## Docker Compose

`docker compose up --build` runs Postgres, Dex (OIDC; `alice@example.com` / `bob@example.com`, password `password`)
and harness-web on http://localhost:8080. `harness-web` shares Dex's network namespace so `localhost:5556` is the
same issuer URL for your browser and the server. Your model provider is read from `~/.har/config.yml` and
`~/.har/auth.json` (override with `HAR_CONFIG` / `HAR_AUTH`); agents run in the container's local sandbox, one
directory per session, kept in the `state` volume. Set `OIDC_SESSION_KEY` and the `GITHUB_APP_*` variables in your
environment or a `.env` file. For anything beyond local use, replace Dex with your identity provider and the
local sandbox with a remote one.

## Deploying on Dokploy

`docker-compose.prod.yml` is the production composition: harness-web in team mode (`-team`) with OIDC login, the
file store on the `harness-data` volume, agents in a remote OpenSandbox (`OPENSANDBOX_URL`, reached through the
server proxy) and the model from any OpenAI-compatible endpoint. Create a Dokploy *Compose* service from the GitHub
repository (compose path `./docker-compose.prod.yml`, auto deploy on push), put the variables listed at the top of
the file in its environment and point a domain at the `harness-web` service, port 8080. The identity provider must
have a client whose redirect URI is `https://<HARNESS_HOST>/auth/callback`. A public host name is fine behind OIDC
or a `HARNESS_WEB_TOKEN`; only the server with neither is limited to loopback host names.
