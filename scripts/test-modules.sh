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
# Each module is vetted and tested in its own process, all at once (go shares the build cache); the output of each
# is printed whole when it ends, and the script fails when any module did.
one() {
  local m=$1 mf dep p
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
}
pids=()
for m in "$@"; do
  # the modules are passed along so each one knows its siblings
  ( one "$m" "${@}" ) >"$tmp/$(echo "$m" | tr / _).log" 2>&1 &
  pids+=($!)
done
fail=0
i=0
for m in "$@"; do
  wait "${pids[$i]}" || fail=1
  echo "== $m"
  cat "$tmp/$(echo "$m" | tr / _).log"
  i=$((i + 1))
done
exit $fail
