#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
BASE=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
[ -w "$BASE" ] || BASE=$(cd "${TMPDIR:-/tmp}" && pwd -P)
ROOT=$(mktemp -d "$BASE/cu.XXXXXX")
. test/fixtures/host_isolation.sh
BROKER_PID=""
trap 'killgrp "${BROKER_PID:-}"; [ -n "${KEEP:-}" ] && echo "kept: $ROOT" || rm -rf "$ROOT"' EXIT

mkdir -p "$ROOT/run" "$ROOT/out"
SOCK="$ROOT/run/exec.sock"
APPROVE="$ROOT/run/approve.sock"
AUDIT="$ROOT/run/audit.jsonl"

setsid python3 -I test/fixtures/broker_without_gcp.py "$SOCK" "$APPROVE" "$AUDIT" > "$ROOT/broker.log" 2>&1 &
BROKER_PID=$!
for _ in $(seq 1 80); do [ -S "$SOCK" ] && [ "$(file_mode "$APPROVE" 2>/dev/null)" = 600 ] && break; sleep 0.25; done
if [ ! -S "$SOCK" ]; then echo "FAIL: broker never opened its sockets"; cat "$ROOT/broker.log"; exit 2; fi

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }
run() { env -u REX_BLOCK -u HERDR_PANE_ID -u CLAUDE_CODE_SESSION_ID BROKER_SOCKET="$SOCK" client/broker-run "$@" > "$ROOT/run.out" 2> "$ROOT/run.err"; RC=$?; }
said() { grep -cF "$1" "$ROOT/run.err" | head -1; }
audit_lines() { if [ -s "$AUDIT" ]; then grep -c . "$AUDIT"; else echo 0; fi; }

STATUS=$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 --unix-socket "$SOCK" http://localhost/gcp/profiles)
ok "N0: this broker is one from before gcloud support, with no /gcp/profiles" "$([ "$STATUS" = 404 ] && echo 1 || echo 0)" "$STATUS"
run -- touch "$ROOT/out/control"
ok "N1: control: the same command without --gcp runs" "$([ "$RC" = 0 ] && [ -e "$ROOT/out/control" ] && echo 1 || echo 0)" "$RC $(cat "$ROOT/run.err")"
BEFORE=$(audit_lines)

run --gcp prod-ro -- touch "$ROOT/out/with-profile"
ok "N2: --gcp fails and says the broker has no gcloud support" "$([ "$RC" = 1 ] && [ "$(said 'has no gcloud support')" = 1 ] && [ "$(said 'Nothing was run')" = 1 ] && echo 1 || echo 0)" "$RC $(cat "$ROOT/run.err")"
ok "N3: the command behind --gcp did not run" "$([ ! -e "$ROOT/out/with-profile" ] && echo 1 || echo 0)"

run --gcp-login --reason e2e
ok "N4: --gcp-login fails the same way" "$([ "$RC" = 1 ] && [ "$(said 'has no gcloud support')" = 1 ] && echo 1 || echo 0)" "$RC $(cat "$ROOT/run.err")"
ok "N5: neither reached /exec: the audit did not grow" "$([ "$BEFORE" -ge 1 ] && [ "$(audit_lines)" = "$BEFORE" ] && echo 1 || echo 0)" "$BEFORE -> $(audit_lines)"

run --gcp-profiles
ok "N6: --gcp-profiles says the broker has no such route" "$([ "$RC" = 1 ] && [ "$(said 'no /gcp/profiles route')" = 1 ] && echo 1 || echo 0)" "$RC $(cat "$ROOT/run.err")"

EXPECTED=7
echo
echo "$n assertions executed (expected $EXPECTED), $failed failed"
[ "$n" = "$EXPECTED" ] || { echo "HARNESS DEFECT: assertion count mismatch"; exit 2; }
[ "$failed" = "0" ] || exit 1
