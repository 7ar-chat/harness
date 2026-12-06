#!/usr/bin/env bash
# Vet and test every Go module on its own (workspace off): it must build with only the modules it declares.
# A module that requires a sibling module of this repository gets a temporary local replace, because the published tag
# of the sibling can be older than the code in the checkout (releases are cut by scripts/release-modules.sh). The
# committed go.mod files are never touched: the replaces live in a throwaway -modfile.
#   scripts/test-modules.sh MODULE...
set -euo pipefail
cd "$(dirname "$0")/.."
root=$PWD
PREFIX=github.com/7ar-chat/harness
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
for m in "$@"; do
  echo "== $m"
  mf="$tmp/$(echo "$m" | tr / _).mod"
  cp "$m/go.mod" "$mf"
  [ -f "$m/go.sum" ] && cp "$m/go.sum" "${mf%.mod}.sum"
  for dep in "$@" .; do
    [ "$dep" = "$m" ] && continue
    p=$PREFIX/$dep
    [ "$dep" = . ] && p=$PREFIX
    if grep -qE "^[[:space:]]*(require[[:space:]]+)?$p[[:space:]]" "$m/go.mod"; then
      (cd "$m" && go mod edit -modfile="$mf" -replace="$p=$root/$dep")
    fi
  done
  (cd "$m" && GOWORK=off GOFLAGS=-mod=mod go vet -modfile="$mf" ./... && GOWORK=off GOFLAGS=-mod=mod go test -modfile="$mf" ./...)
done
