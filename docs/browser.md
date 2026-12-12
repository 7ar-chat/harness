# Browser

The agent can drive a web browser, to research on live sites and to fill in web forms.

## The browser

`docker-compose.prod.yml` runs a second service, `browser` (`sandbox-image/browser/`): headless Chromium behind the
[Playwright MCP server](https://github.com/microsoft/playwright-mcp). `HARNESS_BROWSER_URL` (default `http://browser:8931/mcp`)
adds it to the agent's tools as the MCP server `browser`. Empty it to turn the browser off.

### Choosing where the browser runs: `BROWSER_BACKEND`

The code sandboxes (`SANDBOX_BACKEND`) and the browser are chosen separately, so the code can run on Daytona while the
browser runs on E2B:

| `BROWSER_BACKEND` | The browser is |
|---|---|
| `service` (default) | the always-on container above, at `HARNESS_BROWSER_URL`. Its state does not carry from one message to the next |
| `daytona`, `e2b`, `opensandbox` | a sandbox on that provider, one per conversation, started on the first use and deleted after `BROWSER_IDLE_MINUTES` (20) without use. Image `BROWSER_IMAGE` (default `harness-browser`: a Daytona snapshot, an E2B template or an OpenSandbox image of that name), built from [`sandbox-image/browser-sandbox`](../sandbox-image/browser-sandbox/README.md) |
| `none` | no browser |

A browser sandbox runs [Steel](https://github.com/steel-dev/steel-browser) (its Chromium, session API and live viewer) with the Playwright MCP server attached to that Chromium, so what the agent does shows in Steel's viewer, and
the page, the cookies and a half-filled form are still there in the conversation's next message. The provider's
access token (Daytona's preview token, E2B's traffic token) is sent with every MCP request; it never reaches the model.

Browser sandboxes get **open internet access** whatever `SANDBOX_EGRESS_ALLOWLIST` says for the code sandboxes (private and
link-local ranges stay denied), because a browser must reach any site. The provider must be able to expose a port of a
sandbox (Daytona preview links, E2B ports and OpenSandbox endpoints can). Daytona tiers 1 and 2 restrict sandbox internet
access to a fixed list of hosts, so there `BROWSER_BACKEND=daytona` cannot reach arbitrary sites; use `e2b` or the `service`.

The sandboxes are tracked in the memory of one harness process: with several replicas each keeps its own, and a restart
leaves the running ones to the provider's own sandbox timeout (`SANDBOX_TIMEOUT_SECONDS`).

**Why the default is a service and not part of the code sandbox.** The sandbox's network is deny-by-default (Daytona tiers 1 and 2 allow
package registries, Git hosts and AI APIs only), and a browser has to reach arbitrary websites. The MCP calls come from the harness
process, so the sandbox rules do not apply to them.

| | |
|---|---|
| Tools the agent gets | navigate, snapshot, click, type, fill form, select, key, hover, wait, tabs, screenshot, file upload, dialog, find, close (`config.BrowserTools`). `browser_run_code_unsafe`, `browser_evaluate`, the network log and the console are not offered |
| Session | one throw-away browser profile per run (`--isolated`): no cookies or logins carry over between runs, users or conversations |
| Network | the service is on its own network (`browser-net`); only `harness-web` joins it. A page cannot reach the database, the identity provider or the model router. It can reach the internet and the host's other private addresses; block those at the firewall if the host has services that trust its network |
| Container | all capabilities dropped, `no-new-privileges`, 3 GB, 2 CPUs, 512 processes |

What it cannot do: log in to a site for the user (LinkedIn, Indeed and similar ban automated sessions and use CAPTCHAs; the
agent is told to stop and hand over the link), solve a CAPTCHA, or keep a page open between two messages.

## Configuration

| Variable | Default | |
|---|---|---|
| `HARNESS_BROWSER_URL` | `http://browser:8931/mcp` (production compose) | MCP endpoint of the browser service (`BROWSER_BACKEND=service`); empty: no browser |
| `BROWSER_BACKEND` | `service` | `service`, `daytona`, `e2b`, `opensandbox` or `none`: where the browser runs, independently of `SANDBOX_BACKEND` |
| `BROWSER_IMAGE` | `harness-browser` | image/template/snapshot of browser sandboxes on the provider named by `BROWSER_BACKEND` |
| `BROWSER_IDLE_MINUTES` | `20` | minutes a conversation's browser sandbox is kept after its last use |
