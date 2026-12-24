#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
. test/fixtures/portable.sh
. test/fixtures/host_isolation.sh
. test/fixtures/broker_impl.sh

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

ROOT=$(mktemp -d "$PWD/.aws-go-e2e.XXXXXX") || exit 2
ROOT=$(cd "$ROOT" && pwd -P)
BIN=$(mktemp -d /tmp/aws-go-bin.XXXXXX) || exit 2
chmod 755 "$BIN"
OIDC_PID=""
PORTAL_PID=""
BROKER_PID=""
RELEASES=()
cleanup() {
  for r in "${RELEASES[@]:-}"; do [ -n "$r" ] && : > "$r"; done
  killgrp "${BROKER_PID:-}"
  if [ -n "$PORTAL_PID" ]; then : > "$ROOT/fixture/portal-release"; : > "$ROOT/fixture/portal-stop"; wait "$PORTAL_PID" 2>/dev/null; fi
  if [ -n "$OIDC_PID" ]; then : > "$ROOT/oidc/stop"; wait "$OIDC_PID" 2>/dev/null; fi
  wait 2>/dev/null
  if [ -n "${KEEP:-}" ]; then echo "kept: $ROOT $BIN"; else rm -rf "$ROOT" "$BIN"; fi
}
trap cleanup EXIT

CGO_ENABLED=0 go build -o "$BIN/awsprobe" ./test/awsprobe || { echo "FAIL: cannot build the aws probe"; exit 2; }
CGO_ENABLED=0 go build -o "$BIN/execchild" ./test/execchild || { echo "FAIL: cannot build the exec child"; exit 2; }
chmod 755 "$BIN/awsprobe" "$BIN/execchild"

mkdir -p "$BIN/sync" "$ROOT/bin" "$ROOT/run" "$ROOT/tmp" "$ROOT/fixture" "$ROOT/oidc" "$ROOT/home" "$ROOT/aws" "$ROOT/sso-cache" "$ROOT/etc/curlhome"
chmod 777 "$BIN/sync"
chmod 700 "$ROOT/tmp"
chmod 755 "$ROOT/etc" "$ROOT/etc/curlhome"
for f in "$ROOT/etc/curlhome/.curlrc" "$ROOT/etc/gitconfig" "$ROOT/runner.py"; do printf 'x\n' > "$f"; chmod 644 "$f"; done

cat > "$BIN/umask-exec" <<'SH'
#!/bin/sh
umask 0077
while [ $# -gt 0 ]; do
  case "$1" in
    --setenv) export "$2"; shift 2 ;;
    --fresh-dir) shift 2 ;;
    --) shift; break ;;
    *) break ;;
  esac
done
exec "$@"
SH
chmod 755 "$BIN/umask-exec"

rand() { od -An -N12 -tx1 /dev/urandom | tr -d ' \n'; }
KEY_ID="AKIAFAKE$(rand)"
SECRET="fake-secret-$(rand)"
SESSION_TOKEN="fake-session-$(rand)"
EXPIRATION="2099-01-01T00:00:00Z"
printf '{"roleCredentials":{"accessKeyId":"%s","secretAccessKey":"%s","sessionToken":"%s","expiration":"%s"}}' "$KEY_ID" "$SECRET" "$SESSION_TOKEN" "$EXPIRATION" > "$ROOT/fixture/creds.json"

DEVICE_URL="https://us-east-1.signin.aws/platform/authorize?request_uri=urn%3Aietf%3Aparams%3Aoauth%3Arequest_uri%3AFAKE$(rand)"
DEVICE_CODE="QWER-TYUI"
cat > "$ROOT/fixture/login-output.txt" <<TXT
Browser will not be automatically opened.
Please visit the following URL:

$DEVICE_URL

Then enter the code:

$DEVICE_CODE
TXT

cat > "$ROOT/aws/config" <<'CFG'
[sso-session ops]
sso_start_url = https://example.awsapps.com/start
sso_region = eu-west-1

[profile corp-prd-ro]
sso_session = ops
sso_account_id = 111111111111
sso_role_name = CorpEngineeringReadOnly
region = eu-west-1
CFG

CACHE_FILE="$ROOT/sso-cache/$(printf %s ops | shasum | cut -d' ' -f1).json"

cat > "$ROOT/bin/aws" <<SH
#!/bin/sh
root="$ROOT"
echo "\$*" >> "\$root/fixture/aws-calls.log"
case "\$1 \$2" in
  "sso login")
    echo \$\$ >> "\$root/fixture/login-pids"
    cat "\$root/fixture/login-output.txt"
    case "\$(cat "\$root/fixture/login-mode")" in
      write) sleep 0.4; cp "\$root/fixture/login-token.json" "$CACHE_FILE" ;;
      hang) exec sleep 300 ;;
    esac ;;
  *) exit 9 ;;
esac
SH
chmod 755 "$ROOT/bin/aws"

SAFE_PATH="$ROOT/bin:/usr/bin:/bin:/usr/sbin:/sbin"
RESOLVED_AWS=$(PATH="$SAFE_PATH" command -v aws)

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  - $3}"; fi; }
has() { case "$1" in *"$2"*) echo 1;; *) echo 0;; esac; }
count_lines() { if [ -s "$1" ]; then grep -c . "$1"; else echo 0; fi; }
count_matching() { if [ -s "$1" ]; then grep -c -e "$2" "$1" || true; else echo 0; fi; }
py() { python3 -I - "$@"; }

ok "the aws the broker will find on PATH is the fake one in the test dir" "$([ "$RESOLVED_AWS" = "$ROOT/bin/aws" ] && echo 1 || echo 0)" "$RESOLVED_AWS"

"$BIN/awsprobe" oidc "$ROOT/oidc" > "$ROOT/oidc/out" 2>&1 &
OIDC_PID=$!
for _ in $(seq 1 100); do [ -s "$ROOT/oidc/port" ] && break; sleep 0.1; done
ok "the fake OIDC endpoint is listening" "$([ -s "$ROOT/oidc/port" ] && echo 1 || echo 0)" "$(head -c 300 "$ROOT/oidc/out")"
OIDC_URL="http://127.0.0.1:$(cat "$ROOT/oidc/port")/token"

"$BIN/awsprobe" portal "$ROOT/fixture" > "$ROOT/portal.out" 2>&1 &
PORTAL_PID=$!
for _ in $(seq 1 100); do [ -s "$ROOT/fixture/portal-port" ] && break; sleep 0.1; done
ok "the fake SSO portal is listening" "$([ -s "$ROOT/fixture/portal-port" ] && echo 1 || echo 0)" "$(head -c 300 "$ROOT/portal.out")"
PORTAL_URL="http://127.0.0.1:$(cat "$ROOT/fixture/portal-port")/federation/credentials"

write_token() {
  py "$CACHE_FILE" "$1" "$2" "$3" <<'PY'
import datetime, json, os, sys

path, access, refresh, state = sys.argv[1:5]
now = datetime.datetime.now(datetime.timezone.utc)
delta = datetime.timedelta(hours=8) if state == "fresh" else -datetime.timedelta(hours=1)
body = {
    "accessToken": access,
    "expiresAt": (now + delta).strftime("%Y-%m-%dT%H:%M:%SZ"),
    "refreshToken": refresh,
    "clientId": "cid-fixture",
    "clientSecret": "csec-fixture",
    "region": "eu-west-1",
    "startUrl": "https://example.awsapps.com/start",
    "sessionName": "ops",
}
with open(path, "w") as f:
    json.dump(body, f)
os.chmod(path, 0o644)
PY
}

cache_field() { py "$CACHE_FILE" "$1" <<'PY'
import json, sys
print(json.load(open(sys.argv[1])).get(sys.argv[2]))
PY
}

reset_run() {
  : > "$ROOT/fixture/aws-calls.log"
  : > "$ROOT/fixture/portal-requests.jsonl"
  : > "$ROOT/fixture/login-pids"
  rm -f "$ROOT/delivered.jsonl"
}

probe() {
  local out=$1; shift
  env -i PATH="$SAFE_PATH" HOME="$ROOT/home" TMPDIR="$ROOT/tmp" \
    AWS_HOME="$ROOT/home/.aws" AWS_CONFIG_FILE="$ROOT/aws/config" AWS_SHARED_CREDENTIALS_FILE="$ROOT/aws/credentials" \
    AWS_SSO_CACHE_DIR="$ROOT/sso-cache" AWSPROBE_OIDC_URL="$OIDC_URL" AWSPROBE_PORTAL_URL="$PORTAL_URL" ${PROBE_ENV:-} \
    "$BIN/awsprobe" "$@" > "$ROOT/$out.out" 2> "$ROOT/$out.err"
}

has_creds() { grep -qF -e "$KEY_ID" -e "$SECRET" -e "$SESSION_TOKEN" "$@" 2>/dev/null && echo 1 || echo 0; }
has_refresh_material() { grep -qF -e "refresh-" -e "csec-fixture" "$@" 2>/dev/null && echo 1 || echo 0; }
has_device_material() { grep -qF -e "$DEVICE_CODE" -e "$DEVICE_URL" -e "request_uri" "$@" 2>/dev/null && echo 1 || echo 0; }
jf() { py "$1" "$2" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
print(eval(sys.argv[2]))
PY
}

scan_files() {
  grep -rIlF --exclude-dir=fixture --exclude-dir=sync -e "$KEY_ID" -e "$SECRET" -e "$SESSION_TOKEN" "$ROOT" "$BIN" 2>/dev/null | tr '\n' ' '
}

ok "the credential scan can see the credentials where they are stored" "$([ "$(has_creds "$ROOT/fixture/creds.json")" = 1 ] && echo 1 || echo 0)"

reset_run
write_token access-1 refresh-1 fresh
echo access-1 > "$ROOT/fixture/expect-token"
probe mint-fresh mint corp-prd-ro 1
ok "a mint with a valid cached token succeeds" "$([ "$(jf "$ROOT/mint-fresh.out" 'd["ok"]')" = 1 ] && echo 1 || echo 0)" "$(head -c 300 "$ROOT/mint-fresh.out" "$ROOT/mint-fresh.err")"
ok "the portal got one GET with the role and the account in the query and the SSO access token in a header, not in the URL" \
  "$(py "$ROOT/fixture/portal-requests.jsonl" <<'PY'
import json, sys
rows = [json.loads(l) for l in open(sys.argv[1]) if l.strip()]
r = rows[0] if len(rows) == 1 else {}
good = r.get("method") == "GET" and r.get("path") == "/federation/credentials" and r.get("role") == "CorpEngineeringReadOnly" and r.get("account") == "111111111111" and r.get("tokenOK") is True and r.get("tokenInURL") is False
print(1 if good else 0)
PY
)" "$(cat "$ROOT/fixture/portal-requests.jsonl")"
ok "aws was not run to mint" "$([ "$(count_matching "$ROOT/fixture/aws-calls.log" 'get-role-credentials')" = 0 ] && echo 1 || echo 0)" "$(cat "$ROOT/fixture/aws-calls.log")"
ok "a valid token does not touch the OIDC endpoint" "$([ "$(count_lines "$ROOT/oidc/requests.jsonl")" = 0 ] && echo 1 || echo 0)"
ok "the minted credentials are not in the probe's stdout or stderr" "$([ "$(has_creds "$ROOT/mint-fresh.out" "$ROOT/mint-fresh.err")" = 0 ] && echo 1 || echo 0)"
ok "the minted credentials are not argv to aws" "$([ "$(has_creds "$ROOT/fixture/aws-calls.log")" = 0 ] && echo 1 || echo 0)"

reset_run
write_token access-1 refresh-1 expired
echo access-2 > "$ROOT/fixture/expect-token"
probe refresh mint corp-prd-ro 8
ok "eight concurrent mints with an expired token all succeed" "$([ "$(jf "$ROOT/refresh.out" 'd["ok"]')" = 8 ] && [ "$(jf "$ROOT/refresh.out" 'len(d["failed"])')" = 0 ] && echo 1 || echo 0)" "$(head -c 400 "$ROOT/refresh.out" "$ROOT/refresh.err")"
ok "the refresh was single-flight: one request reached the OIDC endpoint" "$([ "$(count_lines "$ROOT/oidc/requests.jsonl")" = 1 ] && echo 1 || echo 0)" "$(cat "$ROOT/oidc/requests.jsonl")"
ok "the request was a JSON refresh_token grant carrying the cached refresh token" \
  "$(py "$ROOT/oidc/requests.jsonl" <<'PY'
import json, sys
rows = [json.loads(l) for l in open(sys.argv[1]) if l.strip()]
r = rows[0]
good = r["method"] == "POST" and r["path"] == "/token" and r["contentType"] == "application/json" and r["grantType"] == "refresh_token" and r["clientId"] == "cid-fixture" and r["refreshToken"] == "refresh-1" and r["accepted"]
print(1 if good else 0)
PY
)"
ok "the mint was single-flight too: the portal was called once, with the refreshed access token" \
  "$([ "$(count_lines "$ROOT/fixture/portal-requests.jsonl")" = 1 ] && [ "$(count_matching "$ROOT/fixture/portal-requests.jsonl" '"tokenOK":true')" = 1 ] && echo 1 || echo 0)" "$(cat "$ROOT/fixture/portal-requests.jsonl")"
ok "the rotated token was written back with the new access token and the new refresh token" \
  "$([ "$(cache_field accessToken)" = access-2 ] && [ "$(cache_field refreshToken)" = refresh-2 ] && echo 1 || echo 0)" "$(cat "$CACHE_FILE")"
ok "the write-back kept the other keys" "$([ "$(cache_field clientId)" = cid-fixture ] && [ "$(cache_field region)" = eu-west-1 ] && [ "$(cache_field sessionName)" = ops ] && echo 1 || echo 0)"
ok "the written cache file is mode 0600 although it was 0644 before" "$([ "$(file_mode "$CACHE_FILE")" = 600 ] && echo 1 || echo 0)" "$(file_mode "$CACHE_FILE")"
ok "no temp file is left in the cache directory" "$([ "$(ls "$ROOT/sso-cache" | wc -l | tr -d ' ')" = 1 ] && echo 1 || echo 0)" "$(ls "$ROOT/sso-cache")"
ok "neither the refresh token nor the client secret is in the probe's stdout or stderr" "$([ "$(has_refresh_material "$ROOT/refresh.out" "$ROOT/refresh.err")" = 0 ] && echo 1 || echo 0)"

reset_run
write_token access-2 refresh-2 expired
echo access-3 > "$ROOT/fixture/expect-token"
probe rotate mint corp-prd-ro 1
ok "a second process refreshes with the rotated token" \
  "$([ "$(jf "$ROOT/rotate.out" 'd["ok"]')" = 1 ] && [ "$(count_matching "$ROOT/oidc/requests.jsonl" '"refreshToken":"refresh-2","accepted":true')" = 1 ] && [ "$(cache_field refreshToken)" = refresh-3 ] && echo 1 || echo 0)" "$(cat "$ROOT/oidc/requests.jsonl")"

reset_run
write_token access-3 refresh-stale expired
before=$(count_lines "$ROOT/oidc/requests.jsonl")
probe stale mint corp-prd-ro 1
ok "a refresh the endpoint refuses fails the mint with the login hint" \
  "$([ "$(jf "$ROOT/stale.out" 'd["ok"]')" = 0 ] && [ "$(has "$(cat "$ROOT/stale.out")" "expired and could not be refreshed")" = 1 ] && echo 1 || echo 0)" "$(head -c 400 "$ROOT/stale.out")"
ok "the refused refresh was attempted once and the portal was never called" \
  "$([ "$(($(count_lines "$ROOT/oidc/requests.jsonl") - before))" = 1 ] && [ "$(count_lines "$ROOT/fixture/portal-requests.jsonl")" = 0 ] && echo 1 || echo 0)"
ok "the refused refresh leaves no token or secret in the probe's stdout or stderr" "$([ "$(has_refresh_material "$ROOT/stale.out" "$ROOT/stale.err")" = 0 ] && echo 1 || echo 0)" "$(head -c 300 "$ROOT/stale.err")"

write_login_token() { py "$ROOT/fixture/login-token.json" <<'PY'
import datetime, json, sys

now = datetime.datetime.now(datetime.timezone.utc)
body = {
    "accessToken": "access-login",
    "expiresAt": (now + datetime.timedelta(hours=8)).strftime("%Y-%m-%dT%H:%M:%SZ"),
    "startUrl": "https://example.awsapps.com/start",
    "sessionName": "ops",
}
json.dump(body, open(sys.argv[1], "w"))
PY
}
write_login_token

reset_run
write_token access-3 refresh-3 expired
echo write > "$ROOT/fixture/login-mode"
probe login login ops 3 "$ROOT/delivered.jsonl"
ok "three concurrent logins for one session share one result and it is a refresh" \
  "$([ "$(jf "$ROOT/login.out" 'len(d["results"])')" = 3 ] && [ "$(jf "$ROOT/login.out" 'sum(1 for r in d["results"] if r["refreshed"])')" = 3 ] && echo 1 || echo 0)" "$(head -c 400 "$ROOT/login.out" "$ROOT/login.err")"
ok "one aws sso login ran, with the device-code flags" \
  "$([ "$(count_lines "$ROOT/fixture/login-pids")" = 1 ] && [ "$(count_matching "$ROOT/fixture/aws-calls.log" '^sso login --sso-session ops --use-device-code --no-browser$')" = 1 ] && echo 1 || echo 0)" "$(cat "$ROOT/fixture/aws-calls.log")"
ok "the device code was parsed and pushed exactly once" \
  "$([ "$(count_lines "$ROOT/delivered.jsonl")" = 1 ] && [ "$(has "$(cat "$ROOT/delivered.jsonl")" "\"userCode\":\"$DEVICE_CODE\"")" = 1 ] && [ "$(has "$(cat "$ROOT/delivered.jsonl")" "\"verificationUrl\":\"$DEVICE_URL\"")" = 1 ] && echo 1 || echo 0)" "$(cat "$ROOT/delivered.jsonl" 2>/dev/null)"
ok "neither the URL nor the code is in the result or in the probe's stderr" "$([ "$(has_device_material "$ROOT/login.out" "$ROOT/login.err")" = 0 ] && echo 1 || echo 0)"

reset_run
write_token access-3 refresh-3 expired
echo none > "$ROOT/fixture/login-mode"
probe noop login ops 1 "$ROOT/delivered.jsonl"
ok "a login that exits 0 without a fresh cache token is not reported as refreshed" \
  "$([ "$(jf "$ROOT/noop.out" 'd["results"][0]["refreshed"]')" = False ] && [ "$(has "$(cat "$ROOT/noop.out")" "no unexpired token is in the cache")" = 1 ] && echo 1 || echo 0)" "$(head -c 400 "$ROOT/noop.out")"

reset_run
write_token access-3 refresh-3 expired
echo hang > "$ROOT/fixture/login-mode"
start=$(date +%s)
PROBE_ENV="AWS_LOGIN_TIMEOUT_MS=1500" probe hang login ops 1 "$ROOT/delivered.jsonl"
elapsed=$(( $(date +%s) - start ))
hang_pid=$(tail -1 "$ROOT/fixture/login-pids")
ok "a login that never completes is reported as timed out, not refreshed" \
  "$([ "$(jf "$ROOT/hang.out" 'd["results"][0]["refreshed"]')" = False ] && [ "$(has "$(cat "$ROOT/hang.out")" "timed out after")" = 1 ] && echo 1 || echo 0)" "$(head -c 400 "$ROOT/hang.out")"
ok "the timeout came from the 1500 ms limit, not from the fake's 300 s sleep" "$([ "$elapsed" -lt 30 ] && echo 1 || echo 0)" "${elapsed}s"
ok "the code was pushed once before the timeout" "$([ "$(count_lines "$ROOT/delivered.jsonl")" = 1 ] && echo 1 || echo 0)"
ok "the recorded aws login pid was real and is gone" "$([ -n "$hang_pid" ] && ! kill -0 "$hang_pid" 2>/dev/null && echo 1 || echo 0)" "pid=$hang_pid"
ok "the timeout result carries no URL or code" "$([ "$(has_device_material "$ROOT/hang.out" "$ROOT/hang.err")" = 0 ] && echo 1 || echo 0)"

TOKEN="AQoDfake$(rand)$(rand)"
count_token() { cat "$@" 2>/dev/null | grep -cF -e "$TOKEN" || true; }
argv_table() {
  ps -axww -o args= 2>/dev/null
  if [ "$OS" = Linux ]; then cat /proc/[0-9]*/cmdline 2>/dev/null | tr '\0' '\n'; fi
}

python3 -c 'import time; time.sleep(120)' "$TOKEN" &
CONTROL_PID=$!
sleep 0.5
control_table=$(argv_table)
kill "$CONTROL_PID" 2>/dev/null
wait "$CONTROL_PID" 2>/dev/null
ok "control: the argv scan finds a token that really is in a process's argv" "$([ "$(printf '%s\n' "$control_table" | grep -cF "$TOKEN")" -ge 1 ] && echo 1 || echo 0)"

reset_run
write_token "$TOKEN" refresh-3 fresh
echo "$TOKEN" > "$ROOT/fixture/expect-token"
echo ok > "$ROOT/fixture/portal-mode"
rm -f "$ROOT/fixture/portal-entered" "$ROOT/fixture/portal-release"
: > "$ROOT/fixture/portal-hold"
probe held mint corp-prd-ro 1 &
HELD_PID=$!
for _ in $(seq 1 100); do [ -e "$ROOT/fixture/portal-entered" ] && break; sleep 0.1; done
held_table=$(argv_table)
ok "the mint was in flight at the portal while the process table was read" "$([ -e "$ROOT/fixture/portal-entered" ] && echo 1 || echo 0)"
ok "the process table lists the probe that is minting" "$([ "$(has "$held_table" "$BIN/awsprobe mint corp-prd-ro")" = 1 ] && echo 1 || echo 0)"
ok "no process on the machine has the SSO access token in its argv during a mint" "$([ "$(printf '%s\n' "$held_table" | grep -cF "$TOKEN")" = 0 ] && echo 1 || echo 0)"
: > "$ROOT/fixture/portal-release"
wait "$HELD_PID"
rm -f "$ROOT/fixture/portal-hold" "$ROOT/fixture/portal-release"
ok "the held mint then succeeded and the portal was given the token in its header" \
  "$([ "$(jf "$ROOT/held.out" 'd["ok"]')" = 1 ] && [ "$(count_matching "$ROOT/fixture/portal-requests.jsonl" '"tokenOK":true,"tokenInURL":false')" = 1 ] && echo 1 || echo 0)" "$(head -c 300 "$ROOT/held.out" "$ROOT/held.err")"
ok "the access token is not in the probe's stdout or stderr after a successful mint" "$([ "$(count_token "$ROOT/held.out" "$ROOT/held.err")" = 0 ] && echo 1 || echo 0)"

mkdir -p "$ROOT/broker"
cat > "$ROOT/broker/policy.yaml" <<'POLICY'
default: ask
rules:
  - match: "aws sts get-caller-identity **"
    action: allow
    creds: [AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY, AWS_SESSION_TOKEN]
aws_profiles:
  corp-prd-ro: allow
POLICY
broker_cmd || { echo "FAIL: cannot build the Go daemon"; exit 2; }
DAEMON_SOCK="$ROOT/run/daemon.sock"
BROKER_SOCKET="$DAEMON_SOCK" POLICY_PATH="$ROOT/broker/policy.yaml" AUDIT_PATH="$ROOT/run/audit.jsonl" \
  QUEUE_PATH="$ROOT/run/queue.jsonl" APPROVE_SOCKET="$ROOT/run/approve.sock" \
  BROKER_ENV_FILE="$ROOT/none.env" AWS_HOME="$ROOT/aws" AWS_CONFIG_FILE="$ROOT/aws/config" \
  AWS_SSO_CACHE_DIR="$ROOT/sso-cache" AWS_BIN="$ROOT/bin/aws" AWS_SSO_PORTAL_URL="$PORTAL_URL" \
  setsid "${BROKER_CMD[@]}" > "$ROOT/broker.log" 2>&1 &
BROKER_PID=$!
for _ in $(seq 1 60); do [ -S "$DAEMON_SOCK" ] && break; sleep 0.25; done
ok "the Go daemon is listening" "$([ -S "$DAEMON_SOCK" ] && echo 1 || echo 0)" "$(head -c 400 "$ROOT/broker.log")"

for code in 403 500; do
  reset_run
  echo "$code" > "$ROOT/fixture/portal-mode"
  probe "fail$code" mint corp-prd-ro 1
  RESPONSE=$(curl -s --max-time 30 --unix-socket "$DAEMON_SOCK" http://localhost/exec -H 'content-type: application/json' -d '{"command":"aws","args":["sts","get-caller-identity"],"awsProfile":"corp-prd-ro","reason":"e2e"}')
  ok "a $code from the portal fails the mint and the probe names the status" \
    "$([ "$(jf "$ROOT/fail$code.out" 'd["ok"]')" = 0 ] && [ "$(has "$(cat "$ROOT/fail$code.out")" "SSO portal answered HTTP $code")" = 1 ] && echo 1 || echo 0)" "$(head -c 400 "$ROOT/fail$code.out" "$ROOT/fail$code.err")"
  ok "the portal was given the token, and echoed it back in the $code body" \
    "$([ "$(count_matching "$ROOT/fixture/portal-requests.jsonl" '"tokenOK":true')" = 2 ] && echo 1 || echo 0)" "$(cat "$ROOT/fixture/portal-requests.jsonl")"
  ok "the SSO access token is not in the probe's stdout or stderr after a $code" "$([ "$(count_token "$ROOT/fail$code.out" "$ROOT/fail$code.err")" = 0 ] && echo 1 || echo 0)"
  ok "the daemon's answer to /exec after a $code names the status" "$([ "$(has "$RESPONSE" "HTTP $code")" = 1 ] && echo 1 || echo 0)" "$RESPONSE"
  ok "the daemon's answer to /exec after a $code carries no SSO access token" "$([ "$(has "$RESPONSE" "$TOKEN")" = 0 ] && echo 1 || echo 0)"
  ok "the audit log records the failed mint with its status and has no SSO access token after a $code" "$([ "$(count_token "$ROOT/run/audit.jsonl")" = 0 ] && [ "$(count_matching "$ROOT/run/audit.jsonl" "SSO portal answered HTTP $code")" -ge 1 ] && echo 1 || echo 0)" "$(tail -2 "$ROOT/run/audit.jsonl" | head -c 600)"
  ok "the daemon's own log has no SSO access token after a $code" "$([ "$(count_token "$ROOT/broker.log")" = 0 ] && echo 1 || echo 0)"
done
echo ok > "$ROOT/fixture/portal-mode"

child_environment() {
  if [ "$OS" = Linux ]; then
    sudo -n -u "$PEER" cat "/proc/$1/environ" 2>/dev/null | tr '\0' '\n'
  else
    sudo -n -u "$PEER" ps -ww -E -o command= -p "$1" 2>/dev/null | tr ' ' '\n'
  fi
}

reset_run
write_token access-3 refresh-3 fresh
echo access-3 > "$ROOT/fixture/expect-token"
mkdir -p "$ROOT/case"
SYNC="$BIN/sync/run"
mkdir -p "$SYNC"
chmod 777 "$SYNC"
RELEASES+=("$SYNC/release")
PROBE_ENV="BROKER_SOCKET=$ROOT/run/exec.sock BROKER_SITE_CONFIG=/nonexistent/site.json BROKER_RUNNER_USER=$PEER BROKER_RUNNER_HOME=/home/$PEER BROKER_UMASK_WRAPPER=$BIN/umask-exec BROKER_RUNNER_PY=$ROOT/runner.py BROKER_HOST_ETC=$ROOT/etc BROKER_HOST_OWNER_UID=$(id -u)" \
  probe run run corp-prd-ro -- "$BIN/execchild" "$SYNC/ready" "$SYNC/release" &
PROBE=$!
for _ in $(seq 1 200); do
  [ -s "$SYNC/ready" ] && break
  kill -0 "$PROBE" 2>/dev/null || break
  sleep 0.1
done
if [ ! -s "$SYNC/ready" ]; then
  : > "$SYNC/release"
  wait "$PROBE"
  ok "the child came up with the minted credentials" 0 "$(cat "$ROOT/run.out" "$ROOT/run.err" 2>/dev/null | head -c 600)"
else
  CHILD_PID=$(jf "$SYNC/ready" 'd["pid"]')
  envtext=$(child_environment "$CHILD_PID")
  argvtext=$(ps -ww -o args= -p "$CHILD_PID" 2>/dev/null)
  tabletext=$(ps -axww -o args= 2>/dev/null)
  ok "the process table was read and lists the child" "$([ "$(has "$tabletext" "$BIN/execchild")" = 1 ] && echo 1 || echo 0)"
  ok "the credentials are in the child's own environment ($([ "$OS" = Linux ] && echo "/proc/$CHILD_PID/environ" || echo "ps -E as the peer"))" \
    "$([ "$(printf '%s\n' "$envtext" | grep -Fxc -e "AWS_ACCESS_KEY_ID=$KEY_ID" -e "AWS_SECRET_ACCESS_KEY=$SECRET" -e "AWS_SESSION_TOKEN=$SESSION_TOKEN")" = 3 ] && echo 1 || echo 0)" "$(printf '%s' "$envtext" | wc -c) bytes read"
  ok "the child's argv is exactly the command that was asked for" "$([ "$argvtext" = "$BIN/execchild $SYNC/ready $SYNC/release" ] && echo 1 || echo 0)" "$argvtext"
  ok "no process on the machine has a credential in its argv" "$([ "$(printf '%s' "$tabletext" | grep -cF -e "$KEY_ID" -e "$SECRET" -e "$SESSION_TOKEN")" = 0 ] && echo 1 || echo 0)"
  ok "no file under the test or broker directories holds a credential while the child runs" "$([ -z "$(scan_files)" ] && echo 1 || echo 0)" "$(scan_files)"
  : > "$SYNC/release"
  wait "$PROBE"
  rc=$?
  ok "the probe exited cleanly" "$([ "$rc" = 0 ] && echo 1 || echo 0)" "rc=$rc $(head -c 400 "$ROOT/run.err")"
  ok "the child ran as the peer user" "$([ "$(jf "$SYNC/ready" 'd["uid"]')" = "$PEER_UID" ] && echo 1 || echo 0)"
  ok "the child's own report has the credentials in env and not in argv" \
    "$(py "$SYNC/ready" "$KEY_ID" "$SECRET" "$SESSION_TOKEN" <<'PY'
import json, sys

d = json.load(open(sys.argv[1]))
key, secret, token = sys.argv[2:5]
env = dict(e.split("=", 1) for e in d["env"] if "=" in e)
good = env.get("AWS_ACCESS_KEY_ID") == key and env.get("AWS_SECRET_ACCESS_KEY") == secret and env.get("AWS_SESSION_TOKEN") == token
good = good and not any(key in a or secret in a or token in a for a in d["argv"])
print(1 if good else 0)
PY
)"
  ok "the result the probe prints has the child's exit code and none of the credentials" \
    "$([ "$(jf "$ROOT/run.out" 'd["exitCode"]')" = 0 ] && [ "$(has_creds "$ROOT/run.out" "$ROOT/run.err")" = 0 ] && echo 1 || echo 0)" "$(head -c 300 "$ROOT/run.out")"
  ok "no file under the test or broker directories holds a credential afterwards" "$([ -z "$(scan_files)" ] && echo 1 || echo 0)" "$(scan_files)"
fi
ok "aws never received a credential as an argument in any case" "$([ "$(has_creds "$ROOT/fixture/aws-calls.log")" = 0 ] && echo 1 || echo 0)"

echo "aws go e2e: $n checks, $failed failed (user $PEER, $OS)"
[ "$failed" = 0 ]
