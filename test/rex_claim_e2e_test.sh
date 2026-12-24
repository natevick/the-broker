#!/usr/bin/env bash
set -uo pipefail
umask 022
cd "$(dirname "$0")/.." || exit 2
CACHE=${XDG_CACHE_HOME:-$HOME/.cache}
mkdir -p "$CACHE"
ROOT=$(mktemp -d "$CACHE/rexclaim.XXXXXX")
ROOT=$(cd "$ROOT" && pwd -P)
. test/fixtures/host_isolation.sh
. test/fixtures/broker_impl.sh
broker_cmd || exit 2
setup_host_isolation "$ROOT"
trap 'killgrp "${BROKER_PID:-}" "${PANE_PID:-}"; wait 2>/dev/null; [ -n "${KEEP:-}" ] && echo "kept: $ROOT" || rm -rf "$ROOT"' EXIT

mkdir -p "$ROOT/broker" "$ROOT/run" "$ROOT/tmp"
cat > "$ROOT/bin/sudo" <<'STUB'
#!/bin/sh
while [ $# -gt 0 ]; do
  case "$1" in
    -n|--preserve-env=*) shift ;;
    -u) shift 2 ;;
    --) shift; break ;;
    *) break ;;
  esac
done
exec "$@"
STUB
chmod +x "$ROOT/bin/sudo"
cat > "$ROOT/broker/policy.yaml" <<POLICY
default: deny
rules:
  - match: "pwd -L"
    action: ask
POLICY

SOCK="$ROOT/run/exec.sock"
FRAMES="$ROOT/frames.jsonl"
: > "$FRAMES"

cat > "$ROOT/pane.py" <<'PY'
import json, socket, sys
root, frames = sys.argv[1:3]
s = socket.socket(socket.AF_UNIX)
s.connect(root + "/run/approve.sock")
open(root + "/pane-ready", "w").close()
for line in s.makefile("r"):
    m = json.loads(line)
    if m.get("type") != "add":
        continue
    with open(frames, "a") as o:
        o.write(json.dumps(m) + "\n")
    s.sendall((json.dumps({"id": m["requestId"], "decision": "approve"}) + "\n").encode())
PY

PATH="$ROOT/bin:$PATH" TMPDIR="$ROOT/tmp" BROKER_SOCKET="$SOCK" POLICY_PATH="$ROOT/broker/policy.yaml" AUDIT_PATH="$ROOT/run/audit.jsonl" \
  QUEUE_PATH="$ROOT/run/queue.jsonl" ASKS_PATH="$ROOT/run/asks.jsonl" GRANTS_PATH="$ROOT/broker/grants.json" \
  APPROVE_SOCKET="$ROOT/run/approve.sock" BROKER_ENV_FILE="$ROOT/none.env" APPROVAL_TIMEOUT_MS=8000 \
  setsid "${BROKER_CMD[@]}" > "$ROOT/broker.log" 2>&1 &
BROKER_PID=$!
for _ in $(seq 1 80); do [ -S "$SOCK" ] && [ -S "$ROOT/run/approve.sock" ] && break; sleep 0.25; done
if [ ! -S "$SOCK" ]; then echo "FAIL: broker never opened its socket"; cat "$ROOT/broker.log"; exit 2; fi
python3 "$ROOT/pane.py" "$ROOT" "$FRAMES" &
PANE_PID=$!
for _ in $(seq 1 40); do [ -f "$ROOT/pane-ready" ] && break; sleep 0.25; done

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }
frame_pane() { python3 -I -c 'import json,sys; f=[json.loads(l) for l in open(sys.argv[1])]; print((f[int(sys.argv[2])].get("session") or {}).get("herdrPane", "<none>"))' "$FRAMES" "$1"; }
audit_panes() { python3 -I -c 'import json,sys; print(",".join((json.loads(l).get("session") or {}).get("herdrPane", "<none>") for l in open(sys.argv[1]) if json.loads(l).get("decision") == "allow"))' "$ROOT/run/audit.jsonl"; }
run_client() { env -u HERDR_PANE_ID -u REX_BLOCK "$@" BROKER_SOCKET="$SOCK" ./client/broker-run -- pwd -L 2>&1; }

BLOCK=${REX_E2E_BLOCK:-block:$(python3 -I -c 'import uuid; print(uuid.uuid4())')}

OUT=$(run_client REX_BLOCK="$BLOCK"); RC=$?
ok "R1: broker-run under REX_BLOCK is approved and runs" "$([ "$RC" = 0 ] && echo 1 || echo 0)" "rc=$RC $OUT"
ok "R2: the approval frame carries the rex block id as session.herdrPane" "$([ "$(frame_pane 0)" = "$BLOCK" ] && echo 1 || echo 0)" "$(frame_pane 0)"
ok "R3: the audit line for the run carries it too" "$([ "$(audit_panes)" = "$BLOCK" ] && echo 1 || echo 0)" "$(audit_panes)"
[ -n "${REX_E2E_FRAME_OUT:-}" ] && head -n 1 "$FRAMES" > "$REX_E2E_FRAME_OUT"

OUT=$(run_client REX_BLOCK="$BLOCK" HERDR_PANE_ID=w1:p1); RC=$?
ok "R4: HERDR_PANE_ID still wins when both are set" "$([ "$RC" = 0 ] && [ "$(frame_pane 1)" = "w1:p1" ] && echo 1 || echo 0)" "rc=$RC $(frame_pane 1)"

for bad in "-rf" "block:$(printf 'a%.0s' $(seq 1 70))" "block:a b"; do
  OUT=$(run_client REX_BLOCK="$bad"); RC=$?
  ok "R5: a REX_BLOCK of '${bad:0:20}' is dropped as a label, not forwarded" "$([ "$RC" = 0 ] && [ "$(frame_pane -1)" = "<none>" ] && echo 1 || echo 0)" "rc=$RC $(frame_pane -1)"
done

echo
echo "$((n - failed))/$n passed"
[ "$failed" = 0 ]
