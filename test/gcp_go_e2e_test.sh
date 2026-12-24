#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
. test/fixtures/portable.sh
. test/fixtures/host_isolation.sh
. test/fixtures/broker_impl.sh
. test/fixtures/gcp_fakes.sh

PEER=${BROKER_TEST_PEER_USER:-}
if [ -z "$PEER" ]; then
  echo "SETUP: set BROKER_TEST_PEER_USER to a second local user reachable by sudo -n -u" >&2
  exit 2
fi
if ! sudo -n -u "$PEER" true 2>/dev/null; then
  echo "SETUP: sudo -n -u $PEER failed; BROKER_TEST_PEER_USER must be a second local user reachable without a password" >&2
  exit 2
fi
PEER_UID=$(id -u "$PEER") || exit 2
if [ "$PEER_UID" = "$(id -u)" ]; then
  echo "SETUP: BROKER_TEST_PEER_USER must be a different real user than $(id -un)" >&2
  exit 2
fi
OS=$(uname -s)

ROOT=$(mktemp -d "$PWD/.gcp-go-e2e.XXXXXX") || exit 2
ROOT=$(cd "$ROOT" && pwd -P)
BIN=$(mktemp -d /tmp/gcp-go-bin.XXXXXX) || exit 2
chmod 755 "$BIN"
TOKBASE=$(mktemp -d /tmp/gcp-go-tok.XXXXXX) || exit 2
chmod 1777 "$TOKBASE"
IAM_PID=""
BROKER_PID=""
SAMPLER_PID=""
PANE_CLIENT_PID=""
RELEASES=()
as_peer() { sudo -n -u "$PEER" "$@"; }
if [ "$OS" = Linux ]; then DEFAULT_BASE=/dev/shm; else DEFAULT_BASE=$(as_peer /usr/bin/getconf DARWIN_USER_TEMP_DIR | sed 's#/$##'); fi
cleanup() {
  for r in "${RELEASES[@]:-}"; do [ -n "$r" ] && : > "$r"; done
  rm -f "$ROOT/sampler-run"
  [ -n "$SAMPLER_PID" ] && wait "$SAMPLER_PID" 2>/dev/null
  killgrp "${BROKER_PID:-}"
  [ -n "$PANE_CLIENT_PID" ] && wait "$PANE_CLIENT_PID" 2>/dev/null
  if [ -n "$IAM_PID" ]; then : > "$ROOT/fixture/iam-stop"; wait "$IAM_PID" 2>/dev/null; fi
  wait 2>/dev/null
  as_peer find "$TOKBASE" -mindepth 1 -maxdepth 1 -exec rm -rf {} + 2>/dev/null
  [ -n "$DEFAULT_BASE" ] && as_peer find "$DEFAULT_BASE" -mindepth 1 -maxdepth 1 -name 'broker-gcp-*' -exec rm -rf {} + 2>/dev/null
  if [ -n "${KEEP:-}" ]; then echo "kept: $ROOT $BIN $TOKBASE"; else rm -rf "$ROOT" "$BIN" "$TOKBASE"; fi
}
trap cleanup EXIT

CGO_ENABLED=0 go build -o "$BIN/execchild" ./test/execchild || { echo "FAIL: cannot build the exec child"; exit 2; }
chmod 755 "$BIN/execchild"

mkdir -p "$BIN/sync" "$ROOT/bin" "$ROOT/run" "$ROOT/fixture" "$ROOT/opconfig" "$ROOT/etc/curlhome"
chmod 777 "$BIN/sync"
chmod 755 "$ROOT/etc" "$ROOT/etc/curlhome"
for f in "$ROOT/etc/curlhome/.curlrc" "$ROOT/etc/gitconfig" "$ROOT/runner.py"; do printf 'x\n' > "$f"; chmod 644 "$f"; done

write_umask_shim "$BIN/umask-exec"

rand() { od -An -N12 -tx1 /dev/urandom | tr -d ' \n'; }
OP_TOKEN="ya29.operator$(rand)"
MINTED="ya29.minted$(rand)"
LOGIN_STATE="st$(rand)"
LOGIN_URL="https://accounts.google.com/o/oauth2/auth?client_id=fake&state=$LOGIN_STATE"
LOGIN_CODE="4/0A$(rand)"
READ_SA="reader@my-project-1.iam.gserviceaccount.com"
BATCH_SA="batchrun@my-project-1.iam.gserviceaccount.com"
printf '%s' "$MINTED" > "$ROOT/fixture/minted"
printf '%s' "$OP_TOKEN" > "$ROOT/fixture/operator-token"
printf '%s' "$LOGIN_URL" > "$ROOT/fixture/login-url"
printf '%s' "$LOGIN_CODE" > "$ROOT/fixture/login-code"
echo ok > "$ROOT/fixture/iam-mode"
: > "$ROOT/fixture/iam-requests.jsonl"

write_fake_gcloud "$ROOT"

write_fake_iam "$ROOT"

cat > "$ROOT/fixture/pane.py" <<'PY'
import json, os, socket, sys, time

sock_path, out_path, code_path = sys.argv[1:4]
code = open(code_path).read()
expected_url = open(os.path.join(os.path.dirname(code_path), "login-url")).read()
deadline = time.time() + 90
conn = socket.socket(socket.AF_UNIX)
conn.connect(sock_path)
reader = conn.makefile("r")
summary = {"asked": None, "alert": None, "codeResult": None, "frames": 0}


def send(obj):
    conn.sendall((json.dumps(obj) + "\n").encode())


send({"type": "alerts.subscribe", "ref": 1})
open(out_path + ".ready", "w").write("1")
while time.time() < deadline:
    line = reader.readline()
    if not line:
        break
    summary["frames"] += 1
    frame = json.loads(line)
    kind = frame.get("type")
    if kind == "add" and summary["asked"] is None:
        summary["asked"] = frame.get("action")
        send({"type": "decision", "id": frame["requestId"], "decision": "approve"})
    elif kind == "alerts":
        for item in frame.get("deviceCodes", []):
            if item.get("kind") == "gcp-login" and summary["alert"] is None:
                summary["alert"] = {"urlOK": item.get("verificationUrl") == expected_url, "userCode": item.get("userCode")}
                send({"type": "gcp.login.code", "code": code, "ref": 2})
    elif kind == "gcp.login.result":
        summary["codeResult"] = frame
        break
json.dump(summary, open(out_path, "w"))
PY

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  - $3}"; fi; }
has() { case "$1" in *"$2"*) echo 1;; *) echo 0;; esac; }
count_lines() { if [ -s "$1" ]; then grep -c . "$1"; else echo 0; fi; }
py() { python3 -I - "$@"; }
jf() { py "$1" "$2" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
print(eval(sys.argv[2]))
PY
}
printf '%s\n%s\n' "$MINTED" "$OP_TOKEN" > "$ROOT/fixture/tokens.list"
printf '%s\n%s\n%s\n%s\n%s\n' "$MINTED" "$OP_TOKEN" "$LOGIN_CODE" "$LOGIN_URL" "$LOGIN_STATE" > "$ROOT/fixture/secrets.list"
secret_count() { cat "$@" 2>/dev/null | grep -cF -f "$ROOT/fixture/secrets.list" || true; }
token_count() { cat "$@" 2>/dev/null | grep -cF -f "$ROOT/fixture/tokens.list" || true; }
argv_table() {
  ps -axww -o args= 2>/dev/null
  if [ "$OS" = Linux ]; then cat /proc/[0-9]*/cmdline 2>/dev/null | tr '\0' '\n'; fi
}
scan_files() {
  grep -rIlF --exclude-dir=fixture --exclude-dir=sync -f "$ROOT/fixture/secrets.list" "$ROOT" "$BIN" 2>/dev/null | tr '\n' ' '
}
run_dirs() { as_peer find "$1" -mindepth 1 -maxdepth 1 -name 'broker-gcp-*' 2>/dev/null; }
mode_of() { as_peer ls -ld "$1" 2>/dev/null | awk '{print substr($1, 1, 10) " " $3}'; }

"$ROOT/bin/gcloud" auth print-access-token > /dev/null
: > "$ROOT/fixture/gcloud-config-dirs"
: > "$ROOT/fixture/gcloud-calls.log"

python3 -I "$ROOT/fixture/iam.py" "$ROOT/fixture" > "$ROOT/iam.out" 2>&1 &
IAM_PID=$!
for _ in $(seq 1 100); do [ -s "$ROOT/fixture/iam-port" ] && break; sleep 0.1; done
ok "the fake IAM Credentials endpoint is listening on loopback" "$([ -s "$ROOT/fixture/iam-port" ] && echo 1 || echo 0)" "$(head -c 300 "$ROOT/iam.out")"
IAM_URL="http://127.0.0.1:$(cat "$ROOT/fixture/iam-port")"

python3 -c 'import time; time.sleep(120)' "$MINTED" &
CONTROL_PID=$!
sleep 0.5
control_table=$(argv_table)
kill "$CONTROL_PID" 2>/dev/null
wait "$CONTROL_PID" 2>/dev/null
ok "control: the argv scan finds a token that really is in a process's argv" "$([ "$(printf '%s\n' "$control_table" | grep -cF -f "$ROOT/fixture/tokens.list")" -ge 1 ] && echo 1 || echo 0)"

mkdir -p "$ROOT/broker"
cat > "$ROOT/broker/policy.yaml" <<POLICY
default: ask
rules:
  - match: "$BIN/execchild **"
    action: allow
    creds: [CLOUDSDK_AUTH_ACCESS_TOKEN_FILE, CLOUDSDK_CONFIG, CLOUDSDK_CORE_PROJECT, GOOGLE_OAUTH_ACCESS_TOKEN]
gcp_profiles:
  prod-ro:
    service_account: $READ_SA
    project: my-project-1
    tier: allow
  batchrun:
    service_account: $BATCH_SA
    project: my-project-1
    tier: allow
  frozen:
    service_account: frozen@my-project-1.iam.gserviceaccount.com
    project: my-project-1
    tier: deny
POLICY

as_peer mkdir -m 0700 "$TOKBASE/broker-gcp-00000000000000000000000000000001"
printf 'stale' | as_peer tee "$TOKBASE/broker-gcp-00000000000000000000000000000001/token" > /dev/null
as_peer mkdir -m 0700 "$TOKBASE/keep-me"
as_peer mkdir -m 0700 "$TOKBASE/link-target"
as_peer ln -s "$TOKBASE/link-target" "$TOKBASE/broker-gcp-00000000000000000000000000000002"

broker_cmd || { echo "FAIL: cannot build the Go daemon"; exit 2; }
DAEMON_SOCK="$ROOT/run/daemon.sock"
PIN="$ROOT/run/empty-cwd"
mkdir -p "$PIN"

start_daemon() {
  local base=$1 timeout=$2
  rm -f "$DAEMON_SOCK"
  if [ -n "$base" ]; then export GCP_TOKEN_DIR=$base; else unset GCP_TOKEN_DIR; fi
  if [ -n "$timeout" ]; then export GCP_EXEC_TIMEOUT_MS=$timeout; else unset GCP_EXEC_TIMEOUT_MS; fi
  BROKER_SOCKET="$DAEMON_SOCK" POLICY_PATH="$ROOT/broker/policy.yaml" AUDIT_PATH="$ROOT/run/audit.jsonl" \
    QUEUE_PATH="$ROOT/run/queue.jsonl" GRANTS_PATH="$ROOT/run/grants.json" APPROVE_SOCKET="$ROOT/run/approve.sock" \
    OP_READ_STATE_PATH="$ROOT/run/op-reads.json" BROKER_ENV_FILE="$ROOT/none.env" BROKER_SITE_CONFIG=/nonexistent/site.json \
    BROKER_RUNNER_USER="$PEER" BROKER_RUNNER_HOME="/home/$PEER" BROKER_UMASK_WRAPPER="$BIN/umask-exec" \
    BROKER_RUNNER_PY="$ROOT/runner.py" BROKER_HOST_ETC="$ROOT/etc" BROKER_HOST_OWNER_UID="$(id -u)" \
    GCP_BIN="$ROOT/bin/gcloud" GCP_CONFIG_DIR="$ROOT/opconfig" GCP_IAM_CREDENTIALS_URL="$IAM_URL" \
    GCP_LOGIN_TIMEOUT_MS=60000 \
    setsid "${BROKER_CMD[@]}" > "$ROOT/broker.log" 2>&1 &
  BROKER_PID=$!
  for _ in $(seq 1 60); do [ -S "$DAEMON_SOCK" ] && break; sleep 0.25; done
}
stop_daemon() { killgrp "${BROKER_PID:-}"; BROKER_PID=""; }
api() { curl -s --max-time 60 --unix-socket "$DAEMON_SOCK" "$@"; }
exec_post() { api -w '\n%{http_code}' http://localhost/exec -H 'content-type: application/json' -d "$1"; }
body_of() { printf '%s' "${1%$'\n'*}"; }
code_of() { printf '%s' "${1##*$'\n'}"; }

touch "$ROOT/sampler-run"
(while [ -e "$ROOT/sampler-run" ]; do argv_table >> "$ROOT/argv.samples"; done) &
SAMPLER_PID=$!

start_daemon "$TOKBASE" ""
ok "the Go daemon is listening" "$([ -S "$DAEMON_SOCK" ] && echo 1 || echo 0)" "$(head -c 400 "$ROOT/broker.log")"

ok "startup swept the leftover token directory" "$([ -z "$(as_peer ls -d "$TOKBASE/broker-gcp-00000000000000000000000000000001" 2>/dev/null)" ] && echo 1 || echo 0)" "$(run_dirs "$TOKBASE")"
ok "startup left a directory that does not look like a token directory alone" "$([ -n "$(as_peer ls -d "$TOKBASE/keep-me" 2>/dev/null)" ] && echo 1 || echo 0)"
ok "startup did not follow a symlink named like a token directory" "$([ -n "$(as_peer ls -d "$TOKBASE/link-target" 2>/dev/null)" ] && [ -n "$(as_peer ls -d "$TOKBASE/broker-gcp-00000000000000000000000000000002" 2>/dev/null)" ] && echo 1 || echo 0)"
ok "the sweep was logged by count only" "$([ "$(has "$(cat "$ROOT/broker.log")" "[gcp] startup — removed 1 leftover token director(ies)")" = 1 ] && [ "$(has "$(cat "$ROOT/broker.log")" "broker-gcp-0000")" = 0 ] && echo 1 || echo 0)" "$(head -c 400 "$ROOT/broker.log")"
as_peer rm -f "$TOKBASE/broker-gcp-00000000000000000000000000000002"

PROFILES=$(api http://localhost/gcp/profiles)
ok "GET /gcp/profiles lists the three profiles with their tiers and nothing secret" \
  "$([ "$(has "$PROFILES" "\"name\":\"batchrun\"")" = 1 ] && [ "$(has "$PROFILES" "\"serviceAccount\":\"$READ_SA\"")" = 1 ] && [ "$(has "$PROFILES" "\"policy\":\"deny\"")" = 1 ] && [ "$(token_count <<< "$PROFILES")" = 0 ] && echo 1 || echo 0)" "$PROFILES"

R=$(exec_post '{"command":"'"$BIN"'/execchild","args":["x"],"gcpProfile":"nope","reason":"e2e"}')
ok "an unknown profile is refused with 400 and nothing is minted" "$([ "$(code_of "$R")" = 400 ] && [ "$(has "$R" "Unknown GCP profile")" = 1 ] && [ "$(count_lines "$ROOT/fixture/iam-requests.jsonl")" = 0 ] && echo 1 || echo 0)" "$R"
R=$(exec_post '{"command":"'"$BIN"'/execchild","args":["x"],"gcpProfile":"frozen","reason":"e2e"}')
ok "a deny-tier profile is refused with 403 and nothing is minted" "$([ "$(code_of "$R")" = 403 ] && [ "$(count_lines "$ROOT/fixture/iam-requests.jsonl")" = 0 ] && echo 1 || echo 0)" "$R"
R=$(exec_post '{"command":"'"$BIN"'/execchild","args":["x"],"gcpProfile":"prod-ro","credentials":["K"],"reason":"e2e"}')
ok "a profile mixed with credentials is refused with 400" "$([ "$(code_of "$R")" = 400 ] && echo 1 || echo 0)" "$R"

echo 403 > "$ROOT/fixture/iam-mode"
R=$(exec_post '{"command":"'"$BIN"'/execchild","args":["x"],"gcpProfile":"batchrun","reason":"e2e"}')
echo ok > "$ROOT/fixture/iam-mode"
ok "a 403 from IAM fails the mint with 502 that names the status and the profile" \
  "$([ "$(code_of "$R")" = 502 ] && [ "$(has "$R" "HTTP 403")" = 1 ] && [ "$(has "$R" "'batchrun'")" = 1 ] && echo 1 || echo 0)" "$R"
ok "the IAM endpoint echoed both tokens in its 403 body and neither is in the daemon's answer" "$([ "$(token_count <<< "$R")" = 0 ] && echo 1 || echo 0)" "$R"
ok "the audit records the failed mint with no token" "$([ "$(has "$(cat "$ROOT/run/audit.jsonl")" "GCP mint failed")" = 1 ] && [ "$(token_count "$ROOT/run/audit.jsonl")" = 0 ] && echo 1 || echo 0)"
ok "the daemon's log has no token after the failed mint" "$([ "$(token_count "$ROOT/broker.log")" = 0 ] && echo 1 || echo 0)"
ok "the failed mint left no token directory" "$([ -z "$(run_dirs "$TOKBASE")" ] && echo 1 || echo 0)" "$(run_dirs "$TOKBASE")"
: > "$ROOT/fixture/iam-requests.jsonl"

run_child() {
  local name=$1 profile=$2
  local sync="$BIN/sync/$name"
  rm -rf "$sync"; mkdir -p "$sync"; chmod 777 "$sync"
  RELEASES+=("$sync/release")
  exec_post '{"command":"'"$BIN"'/execchild","args":["'"$sync"'/ready","'"$sync"'/release"],"gcpProfile":"'"$profile"'","reason":"e2e '"$name"'"}' > "$ROOT/$name.resp" 2>&1 &
  RUN_WAIT=$!
  for _ in $(seq 1 200); do
    [ -s "$sync/ready" ] && break
    kill -0 "$RUN_WAIT" 2>/dev/null || break
    sleep 0.1
  done
  RUN_READY="$sync/ready"
  [ -s "$sync/ready" ]
}

if ! run_child normal prod-ro; then
  : > "$BIN/sync/normal/release"
  wait "$RUN_WAIT"
  ok "the child came up with the minted token" 0 "$(cat "$ROOT/normal.resp" | head -c 600)"
else
  READY="$RUN_READY"
  CHILD_PID=$(jf "$READY" 'd["pid"]')
  FILE=$(jf "$READY" '[e for e in d["env"] if e.startswith("CLOUDSDK_AUTH_ACCESS_TOKEN_FILE=")][0].split("=",1)[1]')
  DIR=$(dirname "$FILE")
  ok "the child ran as the peer user" "$([ "$(jf "$READY" 'd["uid"]')" = "$PEER_UID" ] && echo 1 || echo 0)"
  ok "the token file sits in a per-run directory under the configured base" "$([ "$(dirname "$DIR")" = "$TOKBASE" ] && [ "$(basename "$FILE")" = token ] && [ "$(has "$(basename "$DIR")" broker-gcp-)" = 1 ] && echo 1 || echo 0)" "$FILE"
  ok "the directory is 0700 and owned by the runner" "$([ "$(mode_of "$DIR")" = "drwx------ $PEER" ] && echo 1 || echo 0)" "$(mode_of "$DIR")"
  ok "the token file is 0600 and owned by the runner" "$([ "$(mode_of "$FILE")" = "-rw------- $PEER" ] && echo 1 || echo 0)" "$(mode_of "$FILE")"
  ok "the per-run config directory is 0700, owned by the runner and empty" "$([ "$(mode_of "$DIR/config")" = "drwx------ $PEER" ] && [ -z "$(as_peer ls -A "$DIR/config")" ] && echo 1 || echo 0)" "$(mode_of "$DIR/config")"
  ok "control: the runner can read the token file and it holds the minted token" "$([ "$(as_peer cat "$FILE" 2>/dev/null)" = "$MINTED" ] && echo 1 || echo 0)"
  ok "the operator cannot read the token file" "$(cat "$FILE" > /dev/null 2>&1 && echo 0 || echo 1)"
  ok "the child's environment carries the project, the per-run config and the token" \
    "$(MINTED=$MINTED py "$READY" "$DIR" <<'PY'
import json, os, sys

d = json.load(open(sys.argv[1]))
minted, run = os.environ["MINTED"], sys.argv[2]
env = dict(e.split("=", 1) for e in d["env"] if "=" in e)
good = env.get("GOOGLE_OAUTH_ACCESS_TOKEN") == minted and env.get("CLOUDSDK_CORE_PROJECT") == "my-project-1"
good = good and env.get("CLOUDSDK_CONFIG") == run + "/config" and env.get("CLOUDSDK_AUTH_ACCESS_TOKEN_FILE") == run + "/token"
good = good and not any(minted in a for a in d["argv"])
print(1 if good else 0)
PY
)"
  ok "the operator's gcloud configuration directory and token are not in the child's environment" \
    "$(OP_TOKEN=$OP_TOKEN py "$READY" "$ROOT/opconfig" <<'PY'
import json, os, sys

d = json.load(open(sys.argv[1]))
blob = json.dumps(d["env"])
print(0 if sys.argv[2] in blob or os.environ["OP_TOKEN"] in blob else 1)
PY
)"
  held_table=$(argv_table)
  ok "the process table lists the child that holds the token" "$([ "$(has "$held_table" "$BIN/execchild")" = 1 ] && echo 1 || echo 0)"
  ok "no process on the machine has a token in its argv while the child runs" "$([ "$(printf '%s\n' "$held_table" | grep -cF -f "$ROOT/fixture/tokens.list")" = 0 ] && echo 1 || echo 0)"
  ok "no file outside the private directory holds a token while the child runs" "$([ -z "$(scan_files)" ] && echo 1 || echo 0)" "$(scan_files)"
  : > "$BIN/sync/normal/release"
  wait "$RUN_WAIT"
  R=$(cat "$ROOT/normal.resp")
  ok "the run answered 200 with the child's exit code 0" "$([ "$(code_of "$R")" = 200 ] && [ "$(has "$R" '"exitCode":0')" = 1 ] && echo 1 || echo 0)" "$R"
  ok "the response has no token" "$([ "$(token_count "$ROOT/normal.resp")" = 0 ] && echo 1 || echo 0)"
  ok "the token directory is gone after a normal exit" "$([ -z "$(run_dirs "$TOKBASE")" ] && [ -z "$(as_peer ls -d "$DIR" 2>/dev/null)" ] && echo 1 || echo 0)" "$(run_dirs "$TOKBASE")"
fi

ok "IAM was asked once with the operator token in the header and the right path and body" \
  "$(py "$ROOT/fixture/iam-requests.jsonl" "$READ_SA" <<'PY'
import json, sys

rows = [json.loads(l) for l in open(sys.argv[1]) if l.strip()]
r = rows[0] if len(rows) == 1 else {}
body = json.loads(r.get("body") or "{}")
good = r.get("method") == "POST" and r.get("path") == "/v1/projects/-/serviceAccounts/%s:generateAccessToken" % sys.argv[2]
good = good and r.get("authOK") is True and r.get("tokenInURL") is False and r.get("tokenInBody") is False
good = good and body.get("scope") == ["https://www.googleapis.com/auth/cloud-platform"] and body.get("lifetime") == "3600s"
print(1 if good else 0)
PY
)" "$(cat "$ROOT/fixture/iam-requests.jsonl")"
ok "the operator's token came from gcloud run with a private configuration directory" \
  "$([ "$(count_lines "$ROOT/fixture/gcloud-calls.log")" -ge 1 ] && [ "$(sort -u "$ROOT/fixture/gcloud-config-dirs" | grep -c .)" -ge 1 ] && [ "$(grep -cvF "$ROOT/opconfig" "$ROOT/fixture/gcloud-config-dirs")" = 0 ] && echo 1 || echo 0)" "$(sort -u "$ROOT/fixture/gcloud-config-dirs")"

if run_child killed prod-ro; then
  KILLED_PID=$(jf "$RUN_READY" 'd["pid"]')
  KILLED_DIR=$(dirname "$(jf "$RUN_READY" '[e for e in d["env"] if e.startswith("CLOUDSDK_AUTH_ACCESS_TOKEN_FILE=")][0].split("=",1)[1]')")
  ok "the second run reused the cached token: IAM was not asked again" "$([ "$(count_lines "$ROOT/fixture/iam-requests.jsonl")" = 1 ] && echo 1 || echo 0)"
  ok "the second run has its own directory" "$([ -n "$(as_peer ls -d "$KILLED_DIR" 2>/dev/null)" ] && [ "$KILLED_DIR" != "$DIR" ] && echo 1 || echo 0)"
  as_peer kill -9 "$KILLED_PID"
  wait "$RUN_WAIT"
  R=$(cat "$ROOT/killed.resp")
  ok "a killed child ends the run with a non-zero result" "$([ "$(has "$R" '"exitCode":0')" = 0 ] && [ "$(code_of "$R")" != 000 ] && echo 1 || echo 0)" "$R"
  ok "the token directory is gone after the child was killed" "$([ -z "$(run_dirs "$TOKBASE")" ] && echo 1 || echo 0)" "$(run_dirs "$TOKBASE")"
else
  : > "$BIN/sync/killed/release"
  wait "$RUN_WAIT"
  ok "the second child came up" 0 "$(head -c 400 "$ROOT/killed.resp")"
fi

LINES_BEFORE=$(count_lines "$ROOT/run/audit.jsonl")
AUDIT=$(cat "$ROOT/run/audit.jsonl")
ok "the audit names the profile, the service account and the project" \
  "$([ "$(has "$AUDIT" '"gcpProfile":"prod-ro"')" = 1 ] && [ "$(has "$AUDIT" "\"gcpServiceAccount\":\"$READ_SA\"")" = 1 ] && [ "$(has "$AUDIT" '"gcpProject":"my-project-1"')" = 1 ] && echo 1 || echo 0)"
ok "the audit has no token" "$([ "$(token_count "$ROOT/run/audit.jsonl")" = 0 ] && echo 1 || echo 0)"
ok "the daemon's log has no token" "$([ "$(token_count "$ROOT/broker.log")" = 0 ] && echo 1 || echo 0)"

rm -f "$ROOT/fixture/got-code" "$ROOT/pane.out" "$ROOT/pane.out.ready"
python3 -I "$ROOT/fixture/pane.py" "$ROOT/run/approve.sock" "$ROOT/pane.out" "$ROOT/fixture/login-code" > "$ROOT/pane.err" 2>&1 &
PANE_CLIENT_PID=$!
for _ in $(seq 1 100); do [ -e "$ROOT/pane.out.ready" ] && break; sleep 0.1; done
R=$(exec_post '{"gcpLogin":true,"reason":"e2e login"}')
wait "$PANE_CLIENT_PID"
PANE_CLIENT_PID=""
ok "gcp login: the pane was asked for approval first" "$([ "$(has "$(cat "$ROOT/pane.out" 2>/dev/null)" "Log in the operator's gcloud account?")" = 1 ] && echo 1 || echo 0)" "$(head -c 400 "$ROOT/pane.out" "$ROOT/pane.err")"
ok "gcp login: the sign-in link reached the subscriber and carries no user code" \
  "$([ "$(jf "$ROOT/pane.out" 'd["alert"]["urlOK"]')" = True ] && [ "$(jf "$ROOT/pane.out" 'd["alert"]["userCode"]')" = "" ] && echo 1 || echo 0)" "$(head -c 400 "$ROOT/pane.out")"
ok "gcp login: the code frame was accepted" "$([ "$(jf "$ROOT/pane.out" 'd["codeResult"]["ok"]')" = True ] && echo 1 || echo 0)" "$(head -c 400 "$ROOT/pane.out")"
ok "gcp login: gcloud read the code from stdin" "$([ "$(cat "$ROOT/fixture/got-code" 2>/dev/null)" = "$LOGIN_CODE" ] && echo 1 || echo 0)"
ok "gcp login: the daemon answered 200 with the login refreshed" "$([ "$(code_of "$R")" = 200 ] && [ "$(has "$R" '"refreshed":true')" = 1 ] && echo 1 || echo 0)" "$R"
ok "gcp login: neither the link nor the code is in the answer, the audit or the daemon's log" \
  "$([ "$(secret_count <<< "$R")" = 0 ] && [ "$(secret_count "$ROOT/run/audit.jsonl")" = 0 ] && [ "$(secret_count "$ROOT/broker.log")" = 0 ] && echo 1 || echo 0)"
ok "gcp login: the audit has the three steps" \
  "$([ "$(has "$(cat "$ROOT/run/audit.jsonl")" 'gcp-login requested')" = 1 ] && [ "$(has "$(cat "$ROOT/run/audit.jsonl")" 'gcp-login approved')" = 1 ] && [ "$(has "$(cat "$ROOT/run/audit.jsonl")" 'gcp-login refreshed')" = 1 ] && echo 1 || echo 0)"
ok "gcp login: gcloud was started with --no-launch-browser" "$([ "$(grep -c '^auth login --no-launch-browser$' "$ROOT/fixture/gcloud-calls.log")" = 1 ] && echo 1 || echo 0)" "$(cat "$ROOT/fixture/gcloud-calls.log")"

stop_daemon
start_daemon "" 2000
ok "the daemon restarted with a 2 s run limit and the default token base" "$([ -S "$DAEMON_SOCK" ] && echo 1 || echo 0)" "$(head -c 300 "$ROOT/broker.log")"
if run_child timeout prod-ro; then
  T_PID=$(jf "$RUN_READY" 'd["pid"]')
  T_FILE=$(jf "$RUN_READY" '[e for e in d["env"] if e.startswith("CLOUDSDK_AUTH_ACCESS_TOKEN_FILE=")][0].split("=",1)[1]')
  T_DIR=$(dirname "$T_FILE")
  T_BASE=$DEFAULT_BASE
  ok "the default base is $T_BASE" "$([ "$(dirname "$T_DIR")" = "$T_BASE" ] && echo 1 || echo 0)" "$T_FILE"
  started=$(date +%s)
  wait "$RUN_WAIT"
  elapsed=$(( $(date +%s) - started ))
  ok "the run ended because of the 2 s limit, not the child's own 60 s wait" "$([ "$elapsed" -lt 30 ] && echo 1 || echo 0)" "${elapsed}s"
  ok "the token directory is gone after the timeout" "$([ -z "$(as_peer ls -d "$T_DIR" 2>/dev/null)" ] && echo 1 || echo 0)" "$T_DIR"
  ok "the timed-out child is gone" "$(as_peer kill -0 "$T_PID" 2>/dev/null && echo 0 || echo 1)" "pid=$T_PID"
else
  : > "$BIN/sync/timeout/release"
  wait "$RUN_WAIT"
  ok "the child came up under the short limit" 0 "$(head -c 400 "$ROOT/timeout.resp")"
fi
stop_daemon

rm -f "$ROOT/sampler-run"
wait "$SAMPLER_PID" 2>/dev/null
SAMPLER_PID=""
ok "the sampler read the process table many times during the runs" "$([ "$(wc -l < "$ROOT/argv.samples" | tr -d ' ')" -gt 200 ] && echo 1 || echo 0)" "$(wc -l < "$ROOT/argv.samples" | tr -d ' ') lines"
ok "no process had a token, a login code or a sign-in link in its argv at any sampled moment" "$([ "$(secret_count "$ROOT/argv.samples")" = 0 ] && echo 1 || echo 0)"
ok "no token directory is left anywhere under the base" "$([ -z "$(run_dirs "$TOKBASE")" ] && echo 1 || echo 0)" "$(run_dirs "$TOKBASE")"
ok "no file under the test directories holds a token or a code at the end" "$([ -z "$(scan_files)" ] && echo 1 || echo 0)" "$(scan_files)"

echo "gcp go e2e: $n checks, $failed failed (user $PEER, $OS)"
[ "$failed" = 0 ]
