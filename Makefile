# Small, stripped binaries: -s -w drops the symbol table and DWARF (44 MB -> 30 MB for app/cmd/harness).
GOFLAGS_BUILD = -trimpath -ldflags='-s -w'

# Two Go modules: the root one (the SDK: engine, features, adapters, hosts) and app/ (the product and the commands),
# which uses the root through a replace directive, so it always builds against this checkout.
.PHONY: build test coverage e2e e2e-stack check-embed bench-offline vet web ci gen
build:
	cd app && go build $(GOFLAGS_BUILD) -o ../bin/harness ./cmd/harness
	cd app && go build $(GOFLAGS_BUILD) -o ../bin/harness-web ./cmd/harness-web
	cd app && go build $(GOFLAGS_BUILD) -o ../bin/bench ./cmd/bench

vet:
	gofmt -l . | (! grep .) && go vet ./... && (cd app && go vet ./...)

test:
	go test ./...
	cd app && go test ./...   # the product and the commands, a module of their own

# What .github/workflows/ci.yml runs; pgstore tests run when HARNESS_TEST_DATABASE_URL points at a Postgres.
ci: vet test
	cd web && npm ci && npm run typecheck && npm test && npm run build

# Statement coverage of the production code over both modules, failing below COVERAGE_MIN (default 80). Postgres tests count
# when HARNESS_TEST_DATABASE_URL is set (CI sets it). Writes coverage.out; `go tool cover -html=coverage.out` shows the gaps.
coverage:
	bash scripts/coverage.sh $(COVERAGE_MIN)

# End-to-end scenarios on the real stack with a scripted model: the HTTP conversation, tool runs and artifact versions, approvals,
# cancel and steer, user isolation and auth, restart, the web+worker split over Postgres and Redis, the CLI, and the browser UI.
# The Postgres suites run when HARNESS_TEST_DATABASE_URL is set, the browser run needs the built UI (make web) and Chromium.
e2e:
	cd app && go test -race -count=1 -timeout 5m ./integration/...
	cd web && npm run e2e

# The production-shaped browser suite (opt-in, about 6 minutes): real OIDC sign-in (Dex), several people, two harness-web
# replicas, a separate harness-worker, Postgres + Redis + S3 in Docker. Skips with a message when Docker is missing.
# See docs/e2e-stack.md.
e2e-stack:
	cd web && npm run e2e:stack

# Embeds the harness from an empty directory with a clean module cache and no replace directives, against the PUBLISHED
# root module (default: the latest v* tag; make check-embed VERSION=main for the branch head), and runs a conversation.
check-embed:
	bash scripts/check-embed.sh $(VERSION)

# Everything the benchmark proves without a model: fixtures fail untouched and pass with their solutions.
bench-offline:
	go test ./bench ./longtest

# web/src/api/generated.ts holds the TypeScript types of the wire format, written from the Go types (app/cmd/gen-ts).
# Run this after changing a DTO of hosts/client, a view of product or a type they embed; `go test ./cmd/gen-ts` in app/
# (part of `make test` and CI) fails while the committed file is stale.
gen:
	cd app && go run ./cmd/gen-ts -o ../web/src/api/generated.ts

# The browser UI (web/) builds into hosts/httpapi/ui, which the Go binary embeds.
web:
	find hosts/httpapi/ui -mindepth 1 -not -name .gitkeep -delete
	cd web && npm ci && npm run build
