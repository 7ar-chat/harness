# Agent instructions

A Go monorepo with two modules joined by `go.work` (the SDK at the root, the product in `app/`) and a React UI in `web/`.
Read `CONTRIBUTING.md` first and `docs/architecture.md` before moving code between packages.

## Toolchain

- Go 1.26 and Node 22. If `go` is not on the PATH, say so before changing Go code; do not report untested Go changes as verified.
- Docker is only needed for some tests. Postgres tests skip unless `HARNESS_TEST_DATABASE_URL` is set.

## Commands

- `make build`: binaries into `bin/`. `make web`: the browser UI into `hosts/httpapi/ui` (Go tests of `hosts/httpapi` need it built).
- `make vet`: gofmt and go vet. `make test`: Go tests. `make ci`: vet, test, then the web typecheck, tests and build.
- In `web/`: `npm ci`, `npm run typecheck`, `npm test`, `npm run build`.

## Rules

- A change in behaviour comes with a test that fails without it, and updates the doc that describes it.
- Coverage is gated at 80% (`make coverage`).
- Layer rules are enforced by `layers_test.go`; `core/` imports only `core/`.
- After changing a DTO in `hosts/client` or a view in `app/product`, run `make gen`.
- One change per pull request. Say what it does and how you checked it. Explain any new dependency.
- Changes to the sandbox, secrets, authentication, the MCP guard or agent policy: state the threat you considered.
- Work on a branch and open a pull request; do not push to `main`.
- This repository is public: no secrets, private hostnames or personal data in code, commits or pull requests.
