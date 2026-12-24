#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
BASE=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
[ -w "$BASE" ] || BASE=$(cd "${TMPDIR:-/tmp}" && pwd -P)
ROOT=$(mktemp -d "$BASE/we.XXXXXX")
. test/fixtures/host_isolation.sh
. test/fixtures/broker_impl.sh
broker_cmd || exit 2
trap 'killgrp "${BROKER_PID:-}" "${PANE_PID:-}"; [ -n "${KEEP:-}" ] && echo "kept: $ROOT" || rm -rf "$ROOT"' EXIT

mkdir -p "$ROOT/broker" "$ROOT/run" "$ROOT/work/sub" "$ROOT/outside"
OUT=$(cd "$ROOT/work" && pwd -P)
OUTSIDE=$(cd "$ROOT/outside" && pwd -P)
SOCK="$ROOT/run/exec.sock"
APPROVE="$ROOT/run/approve.sock"
AUDIT="$ROOT/run/audit.jsonl"
CALLS="$ROOT/calls.log"
: > "$CALLS"
printf 'default: ask\nrules: []\n' > "$ROOT/broker/policy.yaml"

cat > "$ROOT/pane.py" <<'PY'
import json, socket, sys
root, calls = sys.argv[1], sys.argv[2]
s = socket.socket(socket.AF_UNIX)
s.connect(root + "/run/approve.sock")
open(root + "/pane-ready", "w").close()
for line in s.makefile("r"):
    m = json.loads(line)
    if m.get("type") != "add":
        continue
    with open(calls, "a") as o:
        o.write("PANE-ADD " + json.dumps({"action": m["action"], "details": m.get("details"), "reason": m.get("reason")}) + "\n")
    d = open(root + "/pane-decision").read().strip()
    s.sendall((json.dumps({"id": m["requestId"], "decision": d}) + "\n").encode())
PY

cat > "$ROOT/rpc.py" <<'PY'
import json, socket, sys
s = socket.socket(socket.AF_UNIX)
s.settimeout(30)
s.connect(sys.argv[1])
s.sendall((json.dumps({**json.loads(sys.argv[2]), "ref": 1}) + "\n").encode())
for line in s.makefile("r"):
    m = json.loads(line)
    if m.get("ref") == 1:
        print(json.dumps(m))
        break
PY

start_broker() {
  rm -f "$SOCK" "$APPROVE"
  local roots=$1
  BROKER_SOCKET="$SOCK" POLICY_PATH="$ROOT/broker/policy.yaml" GRANTS_PATH="$ROOT/broker/grants.json" AUDIT_PATH="$AUDIT" \
    QUEUE_PATH="$ROOT/run/queue.jsonl" APPROVE_SOCKET="$APPROVE" BROKER_ENV_FILE="$ROOT/none.env" \
    WRITE_ALLOW_ROOTS="$roots" APPROVAL_TIMEOUT_MS=8000 \
    setsid "${BROKER_CMD[@]}" >> "$ROOT/broker.log" 2>&1 &
  BROKER_PID=$!
  for _ in $(seq 1 60); do [ -S "$SOCK" ] && [ -S "$APPROVE" ] && break; sleep 0.25; done
  [ -S "$SOCK" ] || { echo "FAIL: broker never opened its socket"; cat "$ROOT/broker.log"; exit 2; }
}
start_pane() {
  rm -f "$ROOT/pane-ready"
  python3 "$ROOT/pane.py" "$ROOT" "$CALLS" &
  PANE_PID=$!
  for _ in $(seq 1 40); do [ -f "$ROOT/pane-ready" ] && break; sleep 0.25; done
}

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }
has() { case "$1" in *"$2"*) echo 1;; *) echo 0;; esac; }
write_req() { python3 -I -c 'import json,sys; print(json.dumps({"writeFile":{"path":sys.argv[1],"content":sys.argv[2]},"reason":"e2e"}))' "$1" "$2"; }
post() { curl -s --max-time 30 -w '\n%{http_code}' --unix-socket "$SOCK" http://localhost/exec -H 'content-type: application/json' -d "$1"; }
body_of() { printf '%s' "$1" | sed '$d'; }
code_of() { printf '%s' "$1" | tail -n 1; }
rpc() { python3 "$ROOT/rpc.py" "$APPROVE" "$1"; }
adds() { grep -c '^PANE-ADD' "$CALLS"; }
last_audit() { tail -n 1 "$AUDIT"; }
audit_has() { grep -q -- "$1" "$AUDIT" && echo 1 || echo 0; }

start_broker "$OUT"
echo approve > "$ROOT/pane-decision"
start_pane

R=$(post "$(write_req "$OUT/new.txt" $'hello\nworld\n')")
ok "W1: an approved write to a new file in an allowed root lands" "$([ "$(code_of "$R")" = 200 ] && [ "$(cat "$OUT/new.txt")" = $'hello\nworld' ] && echo 1 || echo 0)" "$R"
ok "W1b: the response names the real path and the byte count" "$(has "$(body_of "$R")" "\"written\":true,\"path\":\"$OUT/new.txt\",\"bytes\":12")" "$R"
PROMPT=$(grep '^PANE-ADD' "$CALLS" | tail -1)
ok "W1c: the approval was asked once and shows the path, size, new-file marker and diff" "$([ "$(adds)" = 1 ] && [ "$(has "$PROMPT" "write file: $OUT/new.txt")" = 1 ] && [ "$(has "$PROMPT" '12 bytes (new file)')" = 1 ] && [ "$(has "$PROMPT" '+hello')" = 1 ] && echo 1 || echo 0)" "$PROMPT"
ok "W1d: no temp file is left behind" "$([ -z "$(ls -A "$OUT" | grep broker-write)" ] && echo 1 || echo 0)" "$(ls -A "$OUT")"
ok "W1e: a new file gets mode 0644" "$([ "$(file_mode "$OUT/new.txt")" = 644 ] && echo 1 || echo 0)" "$(file_mode "$OUT/new.txt")"

printf 'one\ntwo\nthree\n' > "$OUT/exist.txt"; chmod 600 "$OUT/exist.txt"
R=$(post "$(write_req "$OUT/exist.txt" $'one\nTWO\nthree\n')")
ok "W2: an approved overwrite replaces the content" "$([ "$(code_of "$R")" = 200 ] && [ "$(cat "$OUT/exist.txt")" = $'one\nTWO\nthree' ] && echo 1 || echo 0)" "$R"
ok "W2b: an overwrite keeps the file's mode" "$([ "$(file_mode "$OUT/exist.txt")" = 600 ] && echo 1 || echo 0)" "$(file_mode "$OUT/exist.txt")"
PROMPT=$(grep '^PANE-ADD' "$CALLS" | tail -1)
ok "W2c: the overwrite approval shows removed and added lines, not new-file" "$([ "$(has "$PROMPT" '-two')" = 1 ] && [ "$(has "$PROMPT" '+TWO')" = 1 ] && [ "$(has "$PROMPT" '(new file)')" = 0 ] && echo 1 || echo 0)" "$PROMPT"

SECRET_CONTENT="top-secret-body-$$"
R=$(post "$(write_req "$OUT/audit.txt" "$SECRET_CONTENT")")
SHA=$(printf '%s' "$SECRET_CONTENT" | shasum -a 256 | cut -d' ' -f1)
L=$(last_audit)
ok "W3: the audit line records decision allow, byte count and sha256" "$([ "$(has "$L" '"decision":"allow"')" = 1 ] && [ "$(has "$L" "\"bytes\":${#SECRET_CONTENT}")" = 1 ] && [ "$(has "$L" "\"sha256\":\"$SHA\"")" = 1 ] && echo 1 || echo 0)" "$L"
ok "W3b: the audit log never holds the content" "$([ "$(audit_has "$SECRET_CONTENT")" = 0 ] && echo 1 || echo 0)"

echo deny > "$ROOT/pane-decision"
printf 'keep\n' > "$OUT/denied.txt"
R=$(post "$(write_req "$OUT/denied.txt" 'clobber')")
ok "W4: a denied write is 403 and leaves the file unchanged" "$([ "$(code_of "$R")" = 403 ] && [ "$(has "$R" 'Denied by the operator')" = 1 ] && [ "$(cat "$OUT/denied.txt")" = keep ] && echo 1 || echo 0)" "$R"
ok "W4b: the denial is audited with the byte count" "$(last_audit | grep -q '"decision":"denied".*"bytes":7' && echo 1 || echo 0)" "$(last_audit)"

echo always > "$ROOT/pane-decision"
R=$(post "$(write_req "$OUT/always.txt" 'x')")
ok "W5: Allow Always on a write still writes this once" "$([ "$(code_of "$R")" = 200 ] && [ "$(cat "$OUT/always.txt")" = x ] && echo 1 || echo 0)" "$R"
ok "W5a: its audit line says Allow Always was refused" "$(last_audit | grep -q 'APPROVED once — Allow Always refused' && echo 1 || echo 0)" "$(last_audit)"
POL=$(curl -s --max-time 10 --unix-socket "$SOCK" http://localhost/policy)
ok "W5b: no runtime allow rule exists afterwards" "$(has "$POL" '"runtimeRules":[]')" "$POL"

echo approve > "$ROOT/pane-decision"
BEFORE=$(adds)
R=$(post "$(write_req "$OUTSIDE/x.txt" 'x')")
ok "W6: a path outside every allowed root is 403 and nobody is asked" "$([ "$(code_of "$R")" = 403 ] && [ "$(has "$R" 'path not in an allowed write root')" = 1 ] && [ "$(adds)" = "$BEFORE" ] && [ ! -e "$OUTSIDE/x.txt" ] && echo 1 || echo 0)" "$R"

mkdir -p "$OUT/.ssh"
R=$(post "$(write_req "$OUT/.ssh/authorized_keys" 'x')")
ok "W7: a boundary path inside an allowed root is 403 and nobody is asked" "$([ "$(code_of "$R")" = 403 ] && [ "$(has "$R" 'boundary file')" = 1 ] && [ "$(adds)" = "$BEFORE" ] && [ ! -e "$OUT/.ssh/authorized_keys" ] && echo 1 || echo 0)" "$R"
R=$(post "$(write_req "$OUT/prod.env" 'K=V')")
ok "W7b: a *.env file is a boundary anywhere" "$([ "$(code_of "$R")" = 403 ] && [ "$(has "$R" 'boundary file')" = 1 ] && [ ! -e "$OUT/prod.env" ] && echo 1 || echo 0)" "$R"

ln -s "$OUTSIDE" "$OUT/escape"
R=$(post "$(write_req "$OUT/escape/x.txt" 'x')")
ok "W8: a symlinked directory is resolved, so it cannot reach outside the root" "$([ "$(code_of "$R")" = 403 ] && [ ! -e "$OUTSIDE/x.txt" ] && [ "$(adds)" = "$BEFORE" ] && echo 1 || echo 0)" "$R"

R=$(post "$(write_req "$OUT/no-such-dir/x.txt" 'x')")
ok "W9: a missing parent directory is 400 and nobody is asked" "$([ "$(code_of "$R")" = 400 ] && [ "$(has "$R" 'does the parent directory exist')" = 1 ] && [ "$(adds)" = "$BEFORE" ] && echo 1 || echo 0)" "$R"

R=$(post '{"writeFile":{"path":"","content":"x"}}')
ok "W10: an empty path is 400" "$([ "$(code_of "$R")" = 400 ] && [ "$(has "$R" 'writeFile requires')" = 1 ] && echo 1 || echo 0)" "$R"
R=$(post '{"writeFile":{"path":"/x"}}')
ok "W10b: missing content is 400" "$([ "$(code_of "$R")" = 400 ] && [ "$(has "$R" 'writeFile requires')" = 1 ] && echo 1 || echo 0)" "$R"

BEFORE=$(adds)
R=$(post "$(python3 -I -c 'import json; print(json.dumps({"writeFile":{"path":"'"$OUT"'/q.txt","content":"queued body"},"autonomous":True}))')")
ok "W11: an autonomous write is queued (202), not written, and nobody is asked" "$([ "$(code_of "$R")" = 202 ] && [ "$(has "$R" '"queued":true')" = 1 ] && [ ! -e "$OUT/q.txt" ] && [ "$(adds)" = "$BEFORE" ] && echo 1 || echo 0)" "$R"
ok "W11b: the queue holds the write by its resolved path" "$(grep -q "write $OUT/q.txt" "$ROOT/run/queue.jsonl" && echo 1 || echo 0)" "$(cat "$ROOT/run/queue.jsonl" 2>/dev/null)"

M=$(rpc '{"type":"mode.set","mode":"lockdown"}')
R=$(post "$(write_req "$OUT/lock.txt" 'x')")
ok "W12: in lockdown a write is 403 and nobody is asked" "$([ "$(code_of "$R")" = 403 ] && [ "$(has "$R" 'lockdown')" = 1 ] && [ ! -e "$OUT/lock.txt" ] && [ "$(adds)" = "$BEFORE" ] && echo 1 || echo 0)" "$R $M"
ok "W12b: the lockdown refusal is audited as lockdown" "$(last_audit | grep -q 'write .*"decision":"lockdown"' && echo 1 || echo 0)" "$(last_audit)"

M=$(rpc '{"type":"mode.set","mode":"bypass","duration":300000}')
R=$(post "$(write_req "$OUT/bypass.txt" 'free')")
ok "W13: in bypass mode the write lands with no prompt" "$([ "$(code_of "$R")" = 200 ] && [ "$(cat "$OUT/bypass.txt")" = free ] && [ "$(adds)" = "$BEFORE" ] && echo 1 || echo 0)" "$R $M"
ok "W13b: the bypass write is audited as allow with the bypass reason" "$(last_audit | grep -q '"decision":"allow".*Bypass mode active' && echo 1 || echo 0)" "$(last_audit)"
rpc '{"type":"mode.set","mode":"normal"}' > /dev/null

killgrp "$PANE_PID"; wait "$PANE_PID" 2>/dev/null; PANE_PID=; sleep 0.5
R=$(post "$(write_req "$OUT/nochan.txt" 'x')")
ok "W14: with no approval channel the write is 403 and nothing lands" "$([ "$(code_of "$R")" = 403 ] && [ "$(has "$R" 'no approval channel')" = 1 ] && [ ! -e "$OUT/nochan.txt" ] && echo 1 || echo 0)" "$R"

killgrp "$BROKER_PID"; BROKER_PID=
start_broker ""
echo approve > "$ROOT/pane-decision"
start_pane
R=$(post "$(write_req "$OUT/noroots.txt" 'x')")
ok "W15: with no write roots configured every write is 403" "$([ "$(code_of "$R")" = 403 ] && [ "$(has "$R" 'no write roots configured')" = 1 ] && [ ! -e "$OUT/noroots.txt" ] && echo 1 || echo 0)" "$R"

EXPECTED=30
echo
echo "$n assertions executed (expected $EXPECTED), $failed failed"
[ "$n" = "$EXPECTED" ] || { echo "HARNESS DEFECT: assertion count mismatch"; exit 2; }
[ "$failed" = "0" ] || exit 1
