#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
BASE=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
[ -w "$BASE" ] || BASE=$(cd "${TMPDIR:-/tmp}" && pwd -P)
ROOT=$(mktemp -d "$BASE/ca.XXXXXX")
. test/fixtures/host_isolation.sh
. test/fixtures/broker_impl.sh
broker_cmd || exit 2
setup_host_isolation "$ROOT"
BROKER_PID=""
TUI_PID=""
trap 'killgrp "${BROKER_PID:-}"; [ -n "$TUI_PID" ] && wait "$TUI_PID" 2>/dev/null; [ -n "${KEEP:-}" ] && echo "kept: $ROOT" || rm -rf "$ROOT"' EXIT

mkdir -p "$ROOT/bin" "$ROOT/broker" "$ROOT/run"
SOCK="$ROOT/run/exec.sock"
APPROVE="$ROOT/run/approve.sock"
AUDIT="$ROOT/run/audit.jsonl"
MARKER="rt-marker-$$"

cat > "$ROOT/bin/sudo" <<'EOF'
#!/bin/sh
[ "$1" = "-n" ] && shift
case "$1" in --preserve-env=*) shift;; esac
if [ "$1" = "-u" ]; then shift 2; [ "$1" = "--" ] && shift; exec "$@"; fi
exit 1
EOF
chmod +x "$ROOT/bin/sudo"
printf 'default: ask\nrules: []\n' > "$ROOT/broker/policy.yaml"

BROKER_SOCKET="$SOCK" POLICY_PATH="$ROOT/broker/policy.yaml" GRANTS_PATH="$ROOT/broker/grants.json" AUDIT_PATH="$AUDIT" \
  QUEUE_PATH="$ROOT/run/queue.jsonl" APPROVE_SOCKET="$APPROVE" BROKER_ENV_FILE="$ROOT/none.env" \
  PATH="$ROOT/bin:$PATH" APPROVAL_TIMEOUT_MS=60000 \
  setsid "${BROKER_CMD[@]}" > "$ROOT/broker.log" 2>&1 &
BROKER_PID=$!
for _ in $(seq 1 80); do [ -S "$SOCK" ] && [ "$(file_mode "$APPROVE" 2>/dev/null)" = 600 ] && break; sleep 0.25; done
if [ ! -S "$SOCK" ]; then echo "FAIL: broker never opened its sockets"; cat "$ROOT/broker.log"; exit 2; fi

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }

STATUS=$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 --unix-socket "$SOCK" http://localhost/gcp/profiles)
ok "R1: the daemon under test answers GET /gcp/profiles" "$([ "$STATUS" = 200 ] && echo 1 || echo 0)" "$STATUS"

(cd tui && REAL_APPROVE_SOCK="$APPROVE" REAL_READY_FILE="$ROOT/tui.ready" REAL_COMMAND_MARKER="$MARKER" \
  go test -count=1 -v -run 'TestRealBrokerTUIApprovesACommand$' .) > "$ROOT/tui.out" 2>&1 &
TUI_PID=$!
for _ in $(seq 1 1200); do
  [ -e "$ROOT/tui.ready" ] && break
  kill -0 "$TUI_PID" 2>/dev/null || break
  sleep 0.1
done
ok "R2: the TUI's own client is connected to approve.sock" "$([ -e "$ROOT/tui.ready" ] && echo 1 || echo 0)" "$(tail -20 "$ROOT/tui.out")"

OUT=$(env -u REX_BLOCK -u HERDR_PANE_ID -u CLAUDE_CODE_SESSION_ID BROKER_SOCKET="$SOCK" client/broker-run --reason "round trip" -- echo "$MARKER" 2> "$ROOT/run.err")
RC=$?
wait "$TUI_PID"; TUI_RC=$?; TUI_PID=""
ok "R3: the TUI showed the request and approved it (the test ran, it was not skipped)" \
  "$([ "$TUI_RC" = 0 ] && [ "$(grep -c -- '--- PASS: TestRealBrokerTUIApprovesACommand ' "$ROOT/tui.out")" = 1 ] && echo 1 || echo 0)" "$(tail -30 "$ROOT/tui.out")"
ok "R4: broker-run got the command's output and exit status back" "$([ "$RC" = 0 ] && [ "$OUT" = "$MARKER" ] && echo 1 || echo 0)" "rc=$RC out=$OUT err=$(cat "$ROOT/run.err")"
ok "R5: the audit records the approval and the run" \
  "$([ "$(grep -F "$MARKER" "$AUDIT" | grep -c '"decision":"allow"')" -ge 1 ] && [ "$(grep -F "$MARKER" "$AUDIT" | grep -c '"exitCode":0')" -ge 1 ] && echo 1 || echo 0)" "$(tail -3 "$AUDIT" 2>/dev/null)"

EXPECTED=5
echo
echo "$n assertions executed (expected $EXPECTED), $failed failed"
[ "$n" = "$EXPECTED" ] || { echo "HARNESS DEFECT: assertion count mismatch"; exit 2; }
[ "$failed" = "0" ] || exit 1
