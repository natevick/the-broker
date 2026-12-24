#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
. test/fixtures/portable.sh
. test/fixtures/host_isolation.sh
. test/fixtures/broker_impl.sh
. test/fixtures/gcp_fakes.sh

PEER=${BROKER_TEST_PEER_USER:-}
if [ -z "$PEER" ] || ! sudo -n -u "$PEER" true 2>/dev/null; then
  echo "SETUP: set BROKER_TEST_PEER_USER to a second local user reachable by sudo -n -u" >&2
  exit 2
fi
PEER_UID=$(id -u "$PEER") || exit 2
[ "$PEER_UID" != "$(id -u)" ] || { echo "SETUP: BROKER_TEST_PEER_USER must be a different real user" >&2; exit 2; }

ROOT=$(mktemp -d "$PWD/.gcp-clients-e2e.XXXXXX") || exit 2
ROOT=$(cd "$ROOT" && pwd -P)
BIN=$(mktemp -d /tmp/gcp-cli-bin.XXXXXX) || exit 2
chmod 755 "$BIN"
TOKBASE=$(mktemp -d /tmp/gcp-cli-tok.XXXXXX) || exit 2
chmod 1777 "$TOKBASE"
IAM_PID=""
BROKER_PID=""
CLIENT_PID=""
cleanup() {
  [ -n "$CLIENT_PID" ] && wait "$CLIENT_PID" 2>/dev/null
  killgrp "${BROKER_PID:-}"
  if [ -n "$IAM_PID" ]; then : > "$ROOT/fixture/iam-stop"; wait "$IAM_PID" 2>/dev/null; fi
  wait 2>/dev/null
  sudo -n -u "$PEER" find "$TOKBASE" -mindepth 1 -maxdepth 1 -exec rm -rf {} + 2>/dev/null
  if [ -n "${KEEP:-}" ]; then echo "kept: $ROOT $BIN $TOKBASE"; else rm -rf "$ROOT" "$BIN" "$TOKBASE"; fi
}
trap cleanup EXIT

CGO_ENABLED=0 go build -o "$BIN/execchild" ./test/execchild || { echo "FAIL: cannot build the exec child"; exit 2; }
chmod 755 "$BIN/execchild"
mkdir -p "$BIN/sync" "$ROOT/bin" "$ROOT/run" "$ROOT/fixture" "$ROOT/opconfig" "$ROOT/etc/curlhome" "$ROOT/broker"
chmod 777 "$BIN/sync"
chmod 755 "$ROOT/etc" "$ROOT/etc/curlhome"
for f in "$ROOT/etc/curlhome/.curlrc" "$ROOT/etc/gitconfig" "$ROOT/runner.py"; do printf 'x\n' > "$f"; chmod 644 "$f"; done

rand() { od -An -N12 -tx1 /dev/urandom | tr -d ' \n'; }
LOGIN_STATE="st$(rand)"
TUI_CODE="4/0Atui$(rand)"
WEB_CODE="4/0Aweb$(rand)"
printf 'ya29.minted%s' "$(rand)" > "$ROOT/fixture/minted"
printf 'ya29.operator%s' "$(rand)" > "$ROOT/fixture/operator-token"
printf '%s' "https://accounts.google.com/o/oauth2/auth?client_id=fake&state=$LOGIN_STATE" > "$ROOT/fixture/login-url"
echo ok > "$ROOT/fixture/iam-mode"
: > "$ROOT/fixture/iam-requests.jsonl"
write_umask_shim "$BIN/umask-exec"
write_fake_gcloud "$ROOT"
write_fake_iam "$ROOT"

cat > "$ROOT/broker/policy.yaml" <<POLICY
default: ask
rules:
  - match: "$BIN/execchild **"
    action: allow
    creds: [CLOUDSDK_AUTH_ACCESS_TOKEN_FILE, CLOUDSDK_CONFIG, CLOUDSDK_CORE_PROJECT, GOOGLE_OAUTH_ACCESS_TOKEN]
gcp_profiles:
  prod-ro:
    service_account: reader@my-project-1.iam.gserviceaccount.com
    project: my-project-1
    tier: allow
POLICY

python3 -I "$ROOT/fixture/iam.py" "$ROOT/fixture" > "$ROOT/iam.out" 2>&1 &
IAM_PID=$!
for _ in $(seq 1 100); do [ -s "$ROOT/fixture/iam-port" ] && break; sleep 0.1; done

broker_cmd || { echo "FAIL: cannot build the Go daemon"; exit 2; }
SOCK="$ROOT/run/exec.sock"
APPROVE="$ROOT/run/approve.sock"
BROKER_SOCKET="$SOCK" POLICY_PATH="$ROOT/broker/policy.yaml" AUDIT_PATH="$ROOT/run/audit.jsonl" \
  QUEUE_PATH="$ROOT/run/queue.jsonl" GRANTS_PATH="$ROOT/run/grants.json" APPROVE_SOCKET="$APPROVE" \
  OP_READ_STATE_PATH="$ROOT/run/op-reads.json" BROKER_ENV_FILE="$ROOT/none.env" BROKER_SITE_CONFIG=/nonexistent/site.json \
  BROKER_RUNNER_USER="$PEER" BROKER_RUNNER_HOME="/home/$PEER" BROKER_UMASK_WRAPPER="$BIN/umask-exec" \
  BROKER_RUNNER_PY="$ROOT/runner.py" BROKER_HOST_ETC="$ROOT/etc" BROKER_HOST_OWNER_UID="$(id -u)" \
  GCP_BIN="$ROOT/bin/gcloud" GCP_CONFIG_DIR="$ROOT/opconfig" GCP_IAM_CREDENTIALS_URL="http://127.0.0.1:$(cat "$ROOT/fixture/iam-port")" \
  GCP_LOGIN_TIMEOUT_MS=120000 GCP_TOKEN_DIR="$TOKBASE" APPROVAL_TIMEOUT_MS=60000 \
  setsid "${BROKER_CMD[@]}" > "$ROOT/broker.log" 2>&1 &
BROKER_PID=$!
for _ in $(seq 1 80); do [ -S "$SOCK" ] && [ "$(file_mode "$APPROVE" 2>/dev/null)" = 600 ] && break; sleep 0.25; done
if [ ! -S "$SOCK" ]; then echo "FAIL: broker never opened its sockets"; cat "$ROOT/broker.log"; exit 2; fi

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  - $3}"; fi; }
run() { env -u REX_BLOCK -u HERDR_PANE_ID -u CLAUDE_CODE_SESSION_ID BROKER_SOCKET="$SOCK" client/broker-run "$@" > "$ROOT/run.out" 2> "$ROOT/run.err"; RC=$?; }

login_with() {
  local dir=$1 test=$2 code=$3
  rm -f "$ROOT/fixture/got-code" "$ROOT/$dir.ready"
  (cd "$dir" && REAL_GCP_APPROVE_SOCK="$APPROVE" REAL_READY_FILE="$ROOT/$dir.ready" REAL_GCP_CODE="$code" \
    go test -count=1 -v -run "$test\$" .) > "$ROOT/$dir.out" 2>&1 &
  CLIENT_PID=$!
  for _ in $(seq 1 1200); do
    [ -e "$ROOT/$dir.ready" ] && break
    kill -0 "$CLIENT_PID" 2>/dev/null || break
    sleep 0.1
  done
  RC=99
  [ -e "$ROOT/$dir.ready" ] && run --gcp-login --reason "e2e $dir"
  wait "$CLIENT_PID"; CLIENT_RC=$?; CLIENT_PID=""
  cat "$ROOT/run.out" "$ROOT/run.err" >> "$ROOT/client-runs.log" 2>/dev/null
  ok "$dir: its own client code showed the link and sent the code (the test ran, it was not skipped)" \
    "$([ "$CLIENT_RC" = 0 ] && [ "$(grep -c -- "--- PASS: $test " "$ROOT/$dir.out")" = 1 ] && echo 1 || echo 0)" "$(tail -30 "$ROOT/$dir.out")"
  ok "$dir: gcloud read exactly that code from stdin" "$([ "$(cat "$ROOT/fixture/got-code" 2>/dev/null)" = "$code" ] && echo 1 || echo 0)"
  ok "$dir: broker-run --gcp-login ended 0 with the login refreshed" \
    "$([ "$RC" = 0 ] && [ "$(grep -c 'gcloud login refreshed' "$ROOT/run.out")" = 1 ] && echo 1 || echo 0)" "rc=$RC $(cat "$ROOT/run.err" 2>/dev/null)"
}

login_with tui TestRealBrokerTUIFinishesAGcloudLogin "$TUI_CODE"
login_with web TestRealBrokerWebFinishesAGcloudLogin "$WEB_CODE"

run --gcp-profiles
ok "broker-run --gcp-profiles lists the profile" "$([ "$RC" = 0 ] && [ "$(grep -c '^prod-ro  my-project-1  reader@my-project-1.iam.gserviceaccount.com  allow$' "$ROOT/run.out")" = 1 ] && echo 1 || echo 0)" "$(cat "$ROOT/run.out" "$ROOT/run.err")"

: > "$BIN/sync/release"
chmod 644 "$BIN/sync/release"
run --gcp prod-ro --reason "e2e run" -- "$BIN/execchild" "$BIN/sync/ready" "$BIN/sync/release"
ok "broker-run --gcp ran the command and got its output" "$([ "$RC" = 0 ] && [ "$(grep -c '^released pid' "$ROOT/run.out")" = 1 ] && echo 1 || echo 0)" "rc=$RC $(cat "$ROOT/run.err")"
ok "the command ran as the runner user with the profile's project and a token file" \
  "$(python3 -I - "$BIN/sync/ready" "$PEER_UID" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
env = dict(e.split("=", 1) for e in d["env"])
print(1 if d["uid"] == int(sys.argv[2]) and env.get("CLOUDSDK_CORE_PROJECT") == "my-project-1" and env.get("CLOUDSDK_AUTH_ACCESS_TOKEN_FILE") else 0)
PY
)"
ok "one token was minted, for that run" "$([ "$(grep -c . "$ROOT/fixture/iam-requests.jsonl")" = 1 ] && echo 1 || echo 0)"

printf '%s\n%s\n%s\n' "$TUI_CODE" "$WEB_CODE" "$LOGIN_STATE" > "$ROOT/fixture/secrets.list"
leaks() { cat "$@" 2>/dev/null | grep -cF -f "$ROOT/fixture/secrets.list" || true; }
ok "no code or link is in the audit, the daemon's log, the alert store or broker-run's output" \
  "$([ "$(leaks "$ROOT/run/audit.jsonl" "$ROOT/broker.log" "$ROOT/run/alerts.jsonl" "$ROOT/client-runs.log")" = 0 ] && [ -s "$ROOT/run/audit.jsonl" ] && [ -s "$ROOT/client-runs.log" ] && echo 1 || echo 0)"

EXPECTED=11
echo
echo "$n assertions executed (expected $EXPECTED), $failed failed"
[ "$n" = "$EXPECTED" ] || { echo "HARNESS DEFECT: assertion count mismatch"; exit 2; }
[ "$failed" = "0" ] || exit 1
