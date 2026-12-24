#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
BASE=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
[ -w "$BASE" ] || BASE=$(cd "${TMPDIR:-/tmp}" && pwd -P)
ROOT=$(mktemp -d "$BASE/pw.XXXXXX")
. test/fixtures/host_isolation.sh
. test/fixtures/broker_impl.sh
broker_cmd || exit 2
trap 'killgrp "${BROKER_PID:-}" "${PANE_PID:-}"; [ -n "${KEEP:-}" ] && echo "kept: $ROOT" || rm -rf "$ROOT"' EXIT

mkdir -p "$ROOT/broker" "$ROOT/run"
POLICY="$ROOT/broker/policy.yaml"
SOCK="$ROOT/run/exec.sock"
APPROVE="$ROOT/run/approve.sock"
AUDIT="$ROOT/run/audit.jsonl"
CALLS="$ROOT/calls.log"
: > "$CALLS"
printf 'default: ask\nrules:\n  - match: "echo *"\n    action: allow\n' > "$POLICY"
chmod 600 "$POLICY"
ORIGINAL=$(cat "$POLICY")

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
  BROKER_SOCKET="$SOCK" POLICY_PATH="$ROOT/broker/policy.yaml" GRANTS_PATH="$ROOT/broker/grants.json" AUDIT_PATH="$AUDIT" \
    QUEUE_PATH="$ROOT/run/queue.jsonl" APPROVE_SOCKET="$APPROVE" BROKER_ENV_FILE="$ROOT/none.env" \
    APPROVAL_TIMEOUT_MS=8000 \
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
pw_req() { python3 -I -c 'import json,sys; d={"policyWrite":{"content":sys.argv[1]},"reason":"e2e"}; d.update(json.loads(sys.argv[2]) if len(sys.argv) > 2 else {}); print(json.dumps(d))' "$@"; }
post() { curl -s --max-time 30 -w '\n%{http_code}' --unix-socket "$SOCK" http://localhost/exec -H 'content-type: application/json' -d "$1"; }
body_of() { printf '%s' "$1" | sed '$d'; }
code_of() { printf '%s' "$1" | tail -n 1; }
rpc() { python3 "$ROOT/rpc.py" "$APPROVE" "$1"; }
adds() { grep -c '^PANE-ADD' "$CALLS"; }
last_audit() { tail -n 1 "$AUDIT"; }
audit_has() { grep -q -- "$1" "$AUDIT" && echo 1 || echo 0; }

start_broker
echo approve > "$ROOT/pane-decision"
start_pane

NEW=$'default: ask\nrules:\n  - match: "echo *"\n    action: allow\n  - match: "date"\n    action: allow\n'
R=$(post "$(pw_req "$NEW")")
B=$(body_of "$R")
ok "PW1: an approved policy write lands and says so" "$([ "$(code_of "$R")" = 200 ] && [ "$(has "$B" '"policyWritten":true')" = 1 ] && [ "$(cat "$POLICY")" = "${NEW%$'\n'}" ] && echo 1 || echo 0)" "$R"
SHA=$(printf '%s' "$NEW" | shasum -a 256 | cut -d' ' -f1)
ok "PW1b: the response carries the sha256, the byte count and the backup path" "$([ "$(has "$B" "\"sha256\":\"$SHA\"")" = 1 ] && [ "$(has "$B" "\"bytes\":${#NEW}")" = 1 ] && [ "$(has "$B" "\"backup\":\"$POLICY.prev\"")" = 1 ] && echo 1 || echo 0)" "$B"
ok "PW1c: the previous policy was kept as policy.yaml.prev" "$([ "$(cat "$POLICY.prev")" = "$ORIGINAL" ] && echo 1 || echo 0)"
ok "PW1d: the file keeps its mode" "$([ "$(file_mode "$POLICY")" = 600 ] && echo 1 || echo 0)" "$(file_mode "$POLICY")"
ok "PW1e: no temp file is left behind" "$([ -z "$(ls -A "$ROOT/broker" | grep policy-write)" ] && echo 1 || echo 0)" "$(ls -A "$ROOT/broker")"
PROMPT=$(grep '^PANE-ADD' "$CALLS" | tail -1)
ok "PW1f: the approval card says POLICY CHANGE, lint OK, and shows the diff" "$([ "$(adds)" = 1 ] && [ "$(has "$PROMPT" 'POLICY CHANGE')" = 1 ] && [ "$(has "$PROMPT" 'lint OK')" = 1 ] && [ "$(has "$PROMPT" '+  - match: \"date\"')" = 1 ] && echo 1 || echo 0)" "$PROMPT"
POL=$(curl -s --max-time 10 --unix-socket "$SOCK" http://localhost/policy)
ok "PW1g: the new rule is live in the enforced policy without a restart" "$(has "$POL" 'date')" "$POL"
L=$(last_audit)
ok "PW1h: the audit line is policy-write, allow, with bytes and sha256" "$([ "$(has "$L" '"action":"policy-write"')" = 1 ] && [ "$(has "$L" '"decision":"allow"')" = 1 ] && [ "$(has "$L" "\"sha256\":\"$SHA\"")" = 1 ] && echo 1 || echo 0)" "$L"
ok "PW1i: the audit log never holds the policy text" "$([ "$(audit_has 'match: ')" = 0 ] && echo 1 || echo 0)"

BEFORE=$(adds)
R=$(post "$(pw_req "$NEW")")
ok "PW2: a candidate identical to the live policy is a 200 no-op and nobody is asked" "$([ "$(code_of "$R")" = 200 ] && [ "$(has "$R" '"unchanged":true')" = 1 ] && [ "$(adds)" = "$BEFORE" ] && echo 1 || echo 0)" "$R"

LIVE=$(cat "$POLICY")
for spec in 'default: allow\nrules: []\n|default' 'default: ask\nrules:\n  - match: "bash *"\n    action: allow\n|canar' 'default: ask\nrules:\n  - match: "id **"\n    action: allow\n    creds: ["*"]\n|wildcard'; do
  CAND=$(printf "${spec%%|*}")
  R=$(post "$(pw_req "$CAND")")
  ok "PW3: a candidate that fails lint is refused before anyone is asked (${spec##*|})" "$([ "$(code_of "$R")" = 403 ] && [ "$(has "$R" 'REFUSED by the linter')" = 1 ] && [ "$(adds)" = "$BEFORE" ] && [ "$(cat "$POLICY")" = "$LIVE" ] && echo 1 || echo 0)" "$R"
done
ok "PW3b: the lint refusal is audited as a deny with no content" "$(audit_has 'candidate failed linter')"

echo deny > "$ROOT/pane-decision"
R=$(post "$(pw_req $'default: ask\nrules:\n  - match: "ls"\n    action: allow\n')")
ok "PW4: a denied policy write is 403 and the file is unchanged" "$([ "$(code_of "$R")" = 403 ] && [ "$(has "$R" 'Policy change denied by the operator')" = 1 ] && [ "$(cat "$POLICY")" = "$LIVE" ] && echo 1 || echo 0)" "$R"
ok "PW4b: the denial is audited with bytes and sha256" "$(last_audit | grep -q '"action":"policy-write","reason":"e2e","decision":"denied".*"sha256"' && echo 1 || echo 0)" "$(last_audit)"

echo approve > "$ROOT/pane-decision"
BEFORE=$(adds)
R=$(post "$(pw_req $'default: ask\nrules:\n  - match: "ls"\n    action: allow\n' '{"autonomous":true}')")
ok "PW5: an autonomous policy write is refused, never queued, nobody is asked" "$([ "$(code_of "$R")" = 403 ] && [ "$(has "$R" 'NOT queued in autonomous mode')" = 1 ] && [ "$(adds)" = "$BEFORE" ] && [ ! -s "$ROOT/run/queue.jsonl" ] && [ "$(cat "$POLICY")" = "$LIVE" ] && echo 1 || echo 0)" "$R"

R=$(post '{"policyWrite":{"content":"   "}}')
ok "PW6: blank content is 400" "$([ "$(code_of "$R")" = 400 ] && [ "$(has "$R" 'policyWrite requires')" = 1 ] && echo 1 || echo 0)" "$R"
R=$(post '{"policyWrite":{}}')
ok "PW6b: missing content is 400" "$([ "$(code_of "$R")" = 400 ] && echo 1 || echo 0)" "$R"
python3 -I -c 'import json; print(json.dumps({"policyWrite":{"content":"#" * (1024 * 1024 + 1)}}))' > "$ROOT/big.json"
R=$(post "@$ROOT/big.json")
ok "PW6c: a candidate over 1 MiB is 400 and nothing is asked" "$([ "$(code_of "$R")" = 400 ] && [ "$(has "$R" 'too large')" = 1 ] && [ "$(adds)" = "$BEFORE" ] && echo 1 || echo 0)" "$(printf '%s' "$R" | cut -c1-160)"

echo always > "$ROOT/pane-decision"
CAND2=$'default: ask\nrules:\n  - match: "echo *"\n    action: allow\n  - match: "date"\n    action: allow\n  - match: "uname"\n    action: allow\n'
R=$(post "$(pw_req "$CAND2")")
ok "PW7: Allow Always on a policy write still writes once" "$([ "$(code_of "$R")" = 200 ] && [ "$(has "$R" '"policyWritten":true')" = 1 ] && echo 1 || echo 0)" "$R"
ok "PW7b: its audit line says Allow Always was refused" "$(last_audit | grep -q 'APPROVED once — Allow Always refused' && echo 1 || echo 0)" "$(last_audit)"
echo approve > "$ROOT/pane-decision"

M=$(rpc '{"type":"mode.set","mode":"lockdown"}')
LIVE=$(cat "$POLICY"); BEFORE=$(adds)
R=$(post "$(pw_req $'default: ask\nrules: []\n')")
ok "PW8: in lockdown a policy write is 403 and nobody is asked" "$([ "$(code_of "$R")" = 403 ] && [ "$(has "$R" 'lockdown')" = 1 ] && [ "$(adds)" = "$BEFORE" ] && [ "$(cat "$POLICY")" = "$LIVE" ] && echo 1 || echo 0)" "$R $M"
M=$(rpc '{"type":"mode.set","mode":"bypass","duration":300000}')
CAND3=$'default: ask\nrules:\n  - match: "echo *"\n    action: allow\n  - match: "uptime"\n    action: allow\n'
R=$(post "$(pw_req "$CAND3")")
ok "PW9: in bypass mode a lint-clean policy write lands with no prompt" "$([ "$(code_of "$R")" = 200 ] && [ "$(cat "$POLICY")" = "${CAND3%$'\n'}" ] && [ "$(adds)" = "$BEFORE" ] && echo 1 || echo 0)" "$R $M"
R=$(post "$(pw_req $'default: allow\nrules: []\n')")
ok "PW9b: bypass does not skip the linter" "$([ "$(code_of "$R")" = 403 ] && [ "$(has "$R" 'REFUSED by the linter')" = 1 ] && echo 1 || echo 0)" "$R"
rpc '{"type":"mode.set","mode":"normal"}' > /dev/null

killgrp "$PANE_PID"; wait "$PANE_PID" 2>/dev/null; PANE_PID=; sleep 0.5
LIVE=$(cat "$POLICY")
R=$(post "$(pw_req $'default: ask\nrules: []\n')")
ok "PW10: with no approval channel the write is 403 and the file is unchanged" "$([ "$(code_of "$R")" = 403 ] && [ "$(has "$R" 'no approval channel')" = 1 ] && [ "$(cat "$POLICY")" = "$LIVE" ] && echo 1 || echo 0)" "$R"

EXPECTED=26
echo
echo "$n assertions executed (expected $EXPECTED), $failed failed"
[ "$n" = "$EXPECTED" ] || { echo "HARNESS DEFECT: assertion count mismatch"; exit 2; }
[ "$failed" = "0" ] || exit 1
