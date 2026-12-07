---
title: "Module map"
description: "The repository is two Go modules: the SDK at the root and the product in app/."
---

The repository holds two Go modules.

| Module | Path | What it is |
|---|---|---|
| SDK | `github.com/7ar-chat/harness` | The engine, features, adapters, hosts and the facade. This is what other programs import. |
| Product | `github.com/7ar-chat/harness/app` | Teams, identity, connectors and the commands. An application, not a library: nothing imports it and it is not tagged. |

Most programs import the facade, `github.com/7ar-chat/harness/sdk` (package `harness`). `ai`, `core`, `modelinfo`, `hosts/client`, `hosts/tui` and `adapters/sandbox` are ordinary packages of the SDK module, so you can import any of them directly without pulling in a second module.

Inside the checkout `go.work` joins the two modules and `app/go.mod` has `replace github.com/7ar-chat/harness => ../`, so `go build ./...` always uses the local source. `layers_test.go` (in `sdk/`) enforces which package may import which.
