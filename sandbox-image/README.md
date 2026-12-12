# Sandbox definition

What the agent's tools run in: an [OpenSandbox](https://github.com/alibaba/OpenSandbox)
container per thread, created by the harness (`sandbox.OpenSandbox`, selected by
`OPENSANDBOX_URL`).

| File | Purpose |
|---|---|
| `Dockerfile` | The sandbox images (`OPENSANDBOX_IMAGE`), two targets sharing layers: `base` (what every sandbox needs) and `dev` (base plus Go, Node, make and a C compiler, for coding tasks: without it `gofmt` is missing and a task's pull request fails CI; the default build). Optional extra CA certificates in `certs/`, mirrors through build args (see the header of the file). |
| `browser/` | The browser service (`harness-browser`): headless Chromium behind the Playwright MCP server, run by `docker-compose.prod.yml` next to `harness-web`. See [../docs/browser.md](../docs/browser.md). |
| `browser-sandbox/` | The browser of a browser sandbox (`BROWSER_BACKEND=daytona\|e2b\|opensandbox`): Steel's Chromium with the Playwright MCP server attached to it, started on demand with `browser-up`. Steel's session viewer shows what the agent does. See [browser-sandbox/README.md](browser-sandbox/README.md). |
| `steel/` | The Steel browser image (`harness-steel`) and its compose file: a Chromium the agent drives over a session API and CDP. Not a sandbox profile: it runs as its own service. See [steel/README.md](steel/README.md). |
| `opensandbox.toml` | Lifecycle server configuration for a local Docker runtime. |

Build and run locally:

```sh
docker build --target base -t harness-sandbox:base .
docker build --target dev  -t harness-sandbox:dev .   # also what a plain `docker build .` makes; Daytona: `daytona snapshot create harness-dev --image harness-sandbox:dev`, then DAYTONA_SNAPSHOT=harness-dev
# run the OpenSandbox lifecycle server with opensandbox.toml (see its docs), then:
export OPENSANDBOX_URL=http://127.0.0.1:18090
export OPENSANDBOX_IMAGE=harness-sandbox:dev
```

`base` was built and smoke-tested on linux/arm64 and linux/amd64 (tool presence, GNU `realpath -m -z`, `mv -f -T`, `stat -c`,
`base64 -w0`, a writable `/workspace`). Neither target has run under a live OpenSandbox lifecycle server yet.

## Isolation model

- The Docker runtime always publishes each sandbox's execd port on a host port, so the
  server publishes them on `127.0.0.1` only and sandboxes cannot reach host-loopback ports.
- Every sandbox is created with a network policy (`SANDBOX_EGRESS_ALLOWLIST`, deny by
  default, DNS + nftables via the egress sidecar). That policy is also what stops sandboxes
  reaching each other, the host and sibling containers: a sandbox created **without** a
  policy sits on the default bridge and can reach other sandboxes' execd.
- Containers run with dropped capabilities, `no-new-privileges` and a pids limit.

## Workspace layout (what the prompts and tools advertise)

```
/workspace            working directory
/workspace/outputs    final deliverables
/workspace/.work      scratch (never saved), tool-output spills
/skills/<name>        installed skills (load_skill / lazy install)
```

The harness' own sandbox contract is the `sandbox.Sandbox` interface (Exec, ReadFile,
WriteFile, MkdirAll, List, Stat) — implement `sandbox.Backend` to run the tools on anything
else (a VM, Firecracker, a remote dev box). `core/sandbox/sandboxtest` is an in-memory fake.
