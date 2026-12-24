#!/usr/bin/env bash
set -euo pipefail
cd -P "$(dirname "$0")/../.."
accept=()
if [ "${1:-}" = --accept ]; then accept=(-accept); shift; fi
work=$(mktemp -d "${TMPDIR:-/tmp}/broker-diff.XXXXXX")
trap 'rm -rf "$work"' EXIT

export CGO_ENABLED=0 TZ=UTC
unit_rc=0
go test ./internal/... ./cmd/... ./test/diff/compare/ || unit_rc=$?
go build -o "$work/godriver" ./test/diff/godriver
go build -o "$work/compare" ./test/diff/compare
diff_rc=0
"$work/compare" -driver "$work/godriver" -filter "${1:-}" ${accept[@]+"${accept[@]}"} || diff_rc=$?
[ "$unit_rc" -eq 0 ] && exit "$diff_rc"
exit "$unit_rc"
