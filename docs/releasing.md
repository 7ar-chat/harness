# Releasing

The root module (`github.com/7ar-chat/harness`) is the SDK: it is what other programs import, and it is released with one
tag, `vX.Y.Z`. `app/` is the product and the commands: an application nothing imports, so it is not tagged. It builds
against the checkout (`replace github.com/7ar-chat/harness => ../` in `app/go.mod`).

1. Make sure `main` is green: `make ci` locally, or the `ci` workflow on the commit.
2. Tag and push:

   ```sh
   git tag -a v0.9.0 -m "v0.9.0" && git push origin v0.9.0
   ```
3. The `embed` job runs on the tag: it builds a program in an empty directory against the published module (clean module
   cache, `GOWORK=off`, no replace directive) and runs a conversation through it. `make check-embed VERSION=v0.9.0` does the
   same by hand.

The import path of the facade is `github.com/7ar-chat/harness/sdk` (package `harness`). Tags before `v0.9.0` had it at the
module root.
