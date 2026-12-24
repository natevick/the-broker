#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
BASE=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
[ -w "$BASE" ] || BASE=$(cd "${TMPDIR:-/tmp}" && pwd -P)
ROOT=$(mktemp -d "$BASE/gs.XXXXXX")
. test/fixtures/host_isolation.sh
. test/fixtures/broker_impl.sh
PIDS=()
trap 'killgrp "${PIDS[@]:-}"; [ -n "${KEEP:-}" ] && echo "kept: $ROOT" || rm -rf "$ROOT"' EXIT

broker_cmd || { echo "FAIL: cannot build the Go daemon"; exit 2; }
WANT=test/fixtures/status

mkdir -p "$ROOT/conf"
printf 'default: ask\nrules:\n  - match: "echo *"\n    action: allow\n' > "$ROOT/conf/policy.yaml"
printf 'OP_SECRET_HOLD_TTL_MS="1234"\nLE_ONLY=x\n' > "$ROOT/e.env"

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }
req() { curl -s --max-time 15 -w '\n%{http_code}' --unix-socket "$1" "${@:2}"; }
body_of() { printf '%s' "$1" | sed '$d'; }
code_of() { printf '%s' "$1" | tail -n 1; }
jf() { python3 -I -c 'import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))' "$1"; }
has() { case "$1" in *"$2"*) echo 1;; *) echo 0;; esac; }
skeleton() {
  python3 -I -c '
import json, sys
def shape(v):
    if isinstance(v, dict): return [[k, shape(x)] for k, x in v.items()]
    if isinstance(v, list): return ["list", sorted({json.dumps(shape(x)) for x in v})]
    return type(v).__name__
print(json.dumps(shape(json.load(sys.stdin))))'
}

ENVFILE="$ROOT/none.env"
start() {
  BROKER_SOCKET="$1/exec.sock" POLICY_PATH="${POLICY_FILE:-$ROOT/conf/policy.yaml}" GRANTS_PATH="$ROOT/conf/grants.json" AUDIT_PATH="${STATE:-$1}/audit.jsonl" \
    QUEUE_PATH="${STATE:-$1}/queue.jsonl" APPROVE_SOCKET="$1/approve.sock" BROKER_ENV_FILE="$ENVFILE" BROKER_SITE_CONFIG="$PWD/test/fixtures/site.json" \
    setsid "${BROKER_CMD[@]}" >> "$2" 2>&1 &
  LAST_PID=$!
  PIDS+=("$LAST_PID")
}
await_ready() {
  for _ in $(seq 1 80); do
    [ -S "$1/exec.sock" ] && [ -S "$1/approve.sock" ] && [ "$(code_of "$(req "$1/exec.sock" http://localhost/status)")" = 200 ] && return 0
    sleep 0.25
  done
  return 1
}
await_exit() {
  AWAITED=alive
  for _ in $(seq 1 80); do
    if ! kill -0 "$1" 2>/dev/null; then wait "$1"; AWAITED=$?; return 0; fi
    sleep 0.25
  done
  return 1
}

RUN="$ROOT/run"; RUN_E="$ROOT/run-e"; RUN_W="$ROOT/run-w"; RUN_S="$ROOT/run-s"; RUN_L="$ROOT/run-l"; RUN_P="$ROOT/run-p"
RUN_M="$ROOT/missing/run-m"; RUN_N="$ROOT/missing2/run-n"
mkdir -p "$RUN" "$RUN_E" "$RUN_W" "$RUN_L" "$RUN_P" "$RUN_S"
NOW_MS=$(python3 -I -c 'import time; print(int(time.time() * 1000))')
printf '{"fake":[%s,%s,%s],"other":[%s]}\n' "$((NOW_MS - 1000))" "$((NOW_MS - 2000))" "$((NOW_MS - 700000))" "$((NOW_MS - 3000))" > "$RUN_P/op-reads.json"
mkdir -p "$ROOT/conf-lint"
printf 'default: allow\nrules:\n  - match: "bash **"\n    action: allow\n  - match: "echo *"\n    action: allow\n' > "$ROOT/conf-lint/policy.yaml"

start "$RUN" "$ROOT/main.log"; MAIN_PID=$LAST_PID
POLICY_FILE="$ROOT/conf-lint/policy.yaml"
start "$RUN_L" "$ROOT/l.log"
unset POLICY_FILE
ENVFILE="$ROOT/e.env"
start "$RUN_E" "$ROOT/e.log"
export OP_SECRET_HOLD_TTL_MS=77
start "$RUN_W" "$ROOT/w.log"
unset OP_SECRET_HOLD_TTL_MS
export OP_ACCOUNT_FAKE_TOKEN=fake-token-one OP_PROFILE_ALPHA_ACCOUNT=fake OP_PROFILE_ALPHA_ENV=env-alpha OP_PROFILE_BROKEN_ACCOUNT=missing OP_PROFILE_BROKEN_ENV=env-broken OP_PROFILE_ZED_ACCOUNT=fake OP_PROFILE_ZED_ENV=env-zed
start "$RUN_P" "$ROOT/p.log"
unset OP_ACCOUNT_FAKE_TOKEN OP_PROFILE_ALPHA_ACCOUNT OP_PROFILE_ALPHA_ENV OP_PROFILE_BROKEN_ACCOUNT OP_PROFILE_BROKEN_ENV OP_PROFILE_ZED_ACCOUNT OP_PROFILE_ZED_ENV
ENVFILE="$ROOT/none.env"
python3 -I -c 'import socket,sys; socket.socket(socket.AF_UNIX).bind(sys.argv[1])' "$RUN_S/exec.sock"
python3 -I -c 'import socket,sys; socket.socket(socket.AF_UNIX).bind(sys.argv[1])' "$RUN_S/approve.sock"
STALE_BEFORE=$([ -S "$RUN_S/exec.sock" ] && [ -S "$RUN_S/approve.sock" ] && echo 1 || echo 0)
start "$RUN_S" "$ROOT/s.log"
start "$RUN_M" "$ROOT/m.log"
STATE="$ROOT/state-n"; start "$RUN_N" "$ROOT/n.log"
unset STATE
printf 'not a directory\n' > "$ROOT/afile"
start "$ROOT/afile/sub" "$ROOT/fatal.log"; FATAL_PID=$LAST_PID

for run in "$RUN_L" "$RUN" "$RUN_E" "$RUN_W" "$RUN_P" "$RUN_S"; do
  await_ready "$run" || { echo "FAIL: no answer from the daemon on $run"; cat "$ROOT"/*.log; exit 2; }
done
SOCK="$RUN/exec.sock"

status_of() { body_of "$(req "$1/exec.sock" http://localhost/status)"; }
STARTUP=$(cat "$WANT/startup.json")
with_ttl() { printf '%s' "$STARTUP" | sed "s/\"ttlMs\":600000/\"ttlMs\":$1/"; }

R=$(req "$SOCK" http://localhost/status)
ok "S1: GET /status is 200" "$([ "$(code_of "$R")" = 200 ] && echo 1 || echo 0)" "$(code_of "$R")"
ok "S2: /status has the recorded field names, order and value types" "$([ -n "$STARTUP" ] && [ "$(body_of "$R" | skeleton)" = "$(printf '%s' "$STARTUP" | skeleton)" ] && echo 1 || echo 0)" "$(body_of "$R" | skeleton)"
ok "S3: the startup values are the recorded ones, byte for byte" "$([ "$(body_of "$R")" = "$STARTUP" ] && echo 1 || echo 0)" "$(body_of "$R")"
ok "S4: the default secret-hold TTL is 600000" "$([ "$(body_of "$R" | jf "d['op']['secretHold']['ttlMs']")" = 600000 ] && echo 1 || echo 0)"
CONTENT_TYPE=$(curl -s -o /dev/null -D - --unix-socket "$SOCK" http://localhost/status | tr -d '\r' | grep -i '^content-type:')
ok "S5: /status answers Content-Type: application/json" "$([ "$CONTENT_TYPE" = 'Content-Type: application/json' ] && echo 1 || echo 0)" "$CONTENT_TYPE"

E=$(status_of "$RUN_E")
ok "E1: a value from the .env file reaches /status, quotes removed" "$([ "$E" = "$(with_ttl 1234)" ] && [ "$(echo "$E" | jf "d['op']['secretHold']['ttlMs']")" = 1234 ] && echo 1 || echo 0)" "$E"
W=$(status_of "$RUN_W")
ok "E2: the real environment wins over the .env file" "$([ "$W" = "$(with_ttl 77)" ] && [ "$(echo "$W" | jf "d['op']['secretHold']['ttlMs']")" = 77 ] && echo 1 || echo 0)" "$W"
P=$(status_of "$RUN_P")
ok "O1: configured profiles, a profile with no account token and a seeded op-reads.json give the recorded /status, byte for byte" "$([ "$P" = "$(cat "$WANT/profiles.json")" ] && [ "$(echo "$P" | jf "[p['name'] for p in d['op']['profiles']]")" = "['alpha', 'zed']" ] && [ "$(echo "$P" | jf "len(d['op']['warnings'])")" = 1 ] && [ "$(echo "$P" | jf "d['op']['secretHold']['readsLast10m']")" = "{'fake': 2, 'other': 1}" ] && echo 1 || echo 0)" "$P"
mode_line() { grep '^mode=' "$1"; }
ok "O2: the startup line lists the profiles" "$([ "$(mode_line "$ROOT/p.log")" = 'mode=normal  profiles=alpha, zed' ] && [ "$(mode_line "$ROOT/main.log")" = 'mode=normal  profiles=(none configured)' ] && echo 1 || echo 0)" "$(mode_line "$ROOT/p.log") / $(mode_line "$ROOT/main.log")"
env_line() { grep '^\[env\]' "$1" | sed "s#$ROOT#<root>#g"; }
ok "E3: the [env] summary line counts 2 loaded, then 1 when the real environment wins" "$([ "$(env_line "$ROOT/e.log")" = "[env] loaded 2 vars from <root>/e.env" ] && [ "$(env_line "$ROOT/w.log")" = "[env] loaded 1 vars from <root>/e.env" ] && echo 1 || echo 0)" "$(env_line "$ROOT/e.log") / $(env_line "$ROOT/w.log")"
ok "E4: a missing .env file is silent" "$([ -s "$ROOT/main.log" ] && [ -z "$(env_line "$ROOT/main.log")" ] && echo 1 || echo 0)"

LINT=$(status_of "$RUN_L")
WANT_LINT=$(cat "$WANT/lint.json")
ok "P1: a policy that fails lint gives the recorded /status, byte for byte, with ok false" "$([ "$LINT" = "$WANT_LINT" ] && [ "$(has "$LINT" '"ok":false')" = 1 ] && [ "$(has "$LINT" 'default: allow')" = 1 ] && [ "$(has "$LINT" 'canary')" = 1 ] && echo 1 || echo 0)" "$LINT"
LOGGED=$(grep '^\[policy\]' "$ROOT/l.log")
WANT_LOGGED=$(python3 -I -c 'import json,sys; e=json.load(open(sys.argv[1]))["policyLint"]["errors"]; print("\n".join((e + [sys.argv[2]]) * 2))' "$WANT/lint.json" '[policy] No previously-validated policy — FAILING CLOSED (deny all) until a valid policy loads.')
ok "P2: each of the 2 /status requests so far logged the recorded [policy] lines for that policy" "$([ -n "$LOGGED" ] && [ "$LOGGED" = "$WANT_LOGGED" ] && echo 1 || echo 0)" "$(printf '%s\n' "$LOGGED" | wc -l) lines: $(printf '%s\n' "$LOGGED" | head -3)"

answers() {
  local label=$1 code=$2 body=$3 got; shift 3
  got=$(req "$SOCK" "$@")
  ok "$label" "$([ "$(code_of "$got")" = "$code" ] && [ "$(body_of "$got")" = "$body" ] && echo 1 || echo 0)" "[$got]"
}
NOT_FOUND='{"error":"Not found"}'
NO_GRANTS='{"error":"Grants can only be created, edited, extended or revoked by a human on the approval socket."}'
answers "N1: an unknown path is a 404" 404 "$NOT_FOUND" http://localhost/nope
answers "N2: / is a 404" 404 "$NOT_FOUND" http://localhost/
answers "N3: a query string on /status is a 404" 404 "$NOT_FOUND" "http://localhost/status?x=1"
answers "N4: a trailing slash on /status is a 404" 404 "$NOT_FOUND" http://localhost/status/
answers "N5: POST /status is a 404, not a 405" 404 "$NOT_FOUND" -X POST -d '{}' http://localhost/status
answers "N6: GET /exec is a 404" 404 "$NOT_FOUND" http://localhost/exec
answers "N7: PUT /policy is a 404" 404 "$NOT_FOUND" -X PUT http://localhost/policy
answers "N8: GET /notify is a 404" 404 "$NOT_FOUND" http://localhost/notify
answers "N9: POST /aws/profiles is a 404" 404 "$NOT_FOUND" -X POST -d '{}' http://localhost/aws/profiles
answers "N10: a percent-encoded /status is a 404" 404 "$NOT_FOUND" --path-as-is http://localhost/st%61tus
for method in POST PUT DELETE PATCH; do
  answers "G1: $method /grants is a 403" 403 "$NO_GRANTS" -X "$method" -H 'content-type: application/json' -d '{"id":"x"}' http://localhost/grants
done
answers "G2: GET /grants/x is a 403" 403 "$NO_GRANTS" http://localhost/grants/x

skeleton_of_reply() { local r; r=$(cat); printf '%s %s' "$(code_of "$r")" "$(body_of "$r" | skeleton)"; }

error_string_500() {
  [ "$(code_of "$1")" = 500 ] && [ "$(body_of "$1" | jf "type(d['error']).__name__ + str(list(d))")" = "str['error']" ] && echo 1 || echo 0
}
for url in exec notify; do
  BAD=$(req "$SOCK" -X POST -H 'content-type: application/json' -d '{' "http://localhost/$url")
  ok "J1: malformed JSON on POST /$url is a 500 with an error string" "$(error_string_500 "$BAD")" "[$BAD]"
done

python3 -I -c 'import sys; sys.stdout.write("{\"command\":\"" + "a" * (5 << 20))' > "$ROOT/big-malformed.json"
BIG=$(req "$SOCK" -X POST -H 'content-type: application/json' --data-binary @"$ROOT/big-malformed.json" http://localhost/exec)
ok "J2: a 5 MiB malformed body is a 500, not a size refusal" "$(error_string_500 "$BIG")" "$(code_of "$BIG")"

EXEC=$(req "$SOCK" -X POST -H 'content-type: application/json' -d '{"command":"echo"}' http://localhost/exec | sed -E 's/"requestId":[0-9]+/"requestId":N/g')
ok "J3: a valid POST /exec with nobody to approve it gets the recorded refusal" "$([ "$(code_of "$EXEC")" = 403 ] && [ "$(body_of "$EXEC")" = '{"error":"This action requires approval, but no approval channel is configured. NOT executed.","requestId":N}' ] && echo 1 || echo 0)" "[$EXEC]"
SHAPES=""
while IFS=$'\t' read -r route shape; do
  data=()
  case "$route" in 'POST ask') data=(-d '{}') ;; 'POST notify') data=(-d '{"text":"x"}') ;; esac
  got=$(req "$SOCK" -X "${route% *}" ${data[@]+"${data[@]}"} "http://localhost/${route#* }" | skeleton_of_reply)
  [ -n "$shape" ] && [ "$got" = "$shape" ] && SHAPES="$SHAPES+" || SHAPES="$SHAPES [$route: $got]"
done < "$WANT/shapes.tsv"
ok "J4: every other route answers with the recorded status and field shape" "$([ "$SHAPES" = +++++++ ] && echo 1 || echo 0)" "$SHAPES"

modes() { echo "$(file_mode "$1/exec.sock") $(file_mode "$1/approve.sock") $(file_mode "$1/empty-cwd")"; }
ok "F1: exec.sock is 660, approve.sock 600 and the pinned cwd 755" "$([ "$(modes "$RUN")" = "660 600 755" ] && echo 1 || echo 0)" "$(modes "$RUN")"
ok "F2: both sockets are owned by the daemon's user" "$([ "$(file_uid "$RUN/exec.sock") $(file_uid "$RUN/approve.sock")" = "$(id -u) $(id -u)" ] && echo 1 || echo 0)"
for _ in $(seq 1 80); do [ -S "$RUN_M/exec.sock" ] && [ -S "$RUN_N/exec.sock" ] && break; sleep 0.25; done
DEFAULT_MODE=$(mkdir "$ROOT/plain" && file_mode "$ROOT/plain")
ok "F3: a missing socket directory is created with mkdir -p and the default mode, and both sockets come up, when the audit and queue paths share it" "$([ -S "$RUN_M/exec.sock" ] && [ -S "$RUN_M/approve.sock" ] && [ "$(file_mode "$RUN_M")" = "$DEFAULT_MODE" ] && echo 1 || echo 0)" "$(file_mode "$RUN_M")"
ok "F4: with the audit and queue paths elsewhere, a missing socket directory gets exec.sock but no approve.sock (the bind comes before the mkdir)" "$([ -S "$RUN_N/exec.sock" ] && [ ! -e "$RUN_N/approve.sock" ] && [ "$(file_mode "$RUN_N")" = "$DEFAULT_MODE" ] && [ "$(file_mode "$ROOT/state-n")" = "$DEFAULT_MODE" ] && echo 1 || echo 0)" "$(ls "$RUN_N")"

STARTED=$(sed "s#$RUN/#<run>/#g; s#$PWD/#<repo>/#g" "$ROOT/main.log" | grep -E '^(\[pane\] approval socket|the-broker listening|mode=|site:)')
WANT_STARTED='[pane] approval socket <run>/approve.sock (0600)
the-broker listening on <run>/exec.sock (mode 0660)
mode=normal  profiles=(none configured)
site: <repo>/test/fixtures/site.json (work profile workco, Fly apps app-prod, app-staging)'
ok "L1: the startup log lines are the recorded ones, paths aside" "$([ "$STARTED" = "$WANT_STARTED" ] && echo 1 || echo 0)" "$STARTED"

APPROVE_HOLD=$(python3 -I - "$RUN/approve.sock" <<'PY'
import socket, sys
s = socket.socket(socket.AF_UNIX)
s.connect(sys.argv[1])
s.sendall(b'{"type":"noop"}\n')
s.settimeout(0.5)
try:
    print("closed" if s.recv(100) == b"" else "frame")
except socket.timeout:
    print("held")
PY
)
ok "A1: approve.sock accepts a connection and keeps it open" "$([ "$APPROVE_HOLD" = held ] && echo 1 || echo 0)" "$APPROVE_HOLD"

ok "T1: a stale socket file is replaced at start, and both sockets then work" "$([ "$STALE_BEFORE" = 1 ] && [ "$(modes "$RUN_S" | cut -d' ' -f1-2)" = "660 600" ] && echo 1 || echo 0)" "before=$STALE_BEFORE $(modes "$RUN_S")"

cat > "$ROOT/listeners.py" <<'PY'
import os, subprocess, sys
group = int(sys.argv[1])
if sys.platform == "darwin":
    out = subprocess.run(["/usr/sbin/lsof", "-nP", "-a", "-i", "-g", str(group)], capture_output=True, text=True).stdout
    print(len(out.splitlines()[1:]))
    sys.exit()
inodes = set()
for pid in filter(str.isdigit, os.listdir("/proc")):
    try:
        if os.getpgid(int(pid)) == group:
            inodes |= {os.readlink(f"/proc/{pid}/fd/{fd}") for fd in os.listdir(f"/proc/{pid}/fd")}
    except OSError:
        continue
found = 0
for table in ("tcp", "tcp6", "udp", "udp6"):
    with open(f"/proc/net/{table}") as rows:
        found += sum(f"socket:[{row.split()[9]}]" in inodes for row in rows.readlines()[1:])
print(found)
PY
setsid python3 -I -c 'import socket, time
s = socket.create_server(("127.0.0.1", 0))
print("up", flush=True)
time.sleep(60)' > "$ROOT/control.log" & CONTROL_PID=$!
for _ in $(seq 100); do [ -s "$ROOT/control.log" ] && break; sleep 0.05; done
NET_CONTROL=$(python3 -I "$ROOT/listeners.py" "$CONTROL_PID")
NET=$(python3 -I "$ROOT/listeners.py" "$MAIN_PID")
killgrp "$CONTROL_PID"
ok "T4: the daemon has no network socket, and the probe sees one in a process that does" "$([ "$NET_CONTROL" = 1 ] && [ "$NET" = 0 ] && echo 1 || echo 0)" "control=$NET_CONTROL daemon=$NET"

start "$RUN" "$ROOT/main.log"; SECOND_PID=$LAST_PID
sleep 4
ALIVE=$(kill -0 "$SECOND_PID" 2>/dev/null && echo 1 || echo 0)
ok "T2: a second daemon on a live socket does not refuse to start" "$ALIVE" "$(tail -2 "$ROOT/main.log")"
killgrp "$MAIN_PID"
await_ready "$RUN"; READY=$?
ok "T3: the second daemon took over the path: it answers after the first one is gone" "$([ "$READY" = 0 ] && echo 1 || echo 0)" "$READY"

await_exit "$FATAL_PID"
ok "X1: an unresolvable socket directory exits 1 with a FATAL line, and no exec.sock" "$([ "$AWAITED" = 1 ] && [ "$(sed "s#$ROOT#<root>#g" "$ROOT/fatal.log" | grep -c 'FATAL: cannot resolve the socket directory <root>/afile/sub, so the pinned cwd <root>/afile/sub/empty-cwd cannot be checked')" = 1 ] && [ ! -e "$ROOT/afile/sub/exec.sock" ] && echo 1 || echo 0)" "$AWAITED $(tail -2 "$ROOT/fatal.log")"

ok "I2: broker_cmd builds and names the daemon binary" "$([ "${BROKER_CMD[0]##*/}" = the-broker ] && [ -x "${BROKER_CMD[0]}" ] && echo 1 || echo 0)" "${BROKER_CMD[*]}"

expected=45
echo "$n assertions executed (expected $expected), $failed failed"
[ "$n" = "$expected" ] && [ "$failed" = 0 ]
