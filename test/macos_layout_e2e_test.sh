#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
if [ "$(uname -s)" != Darwin ]; then
  echo "SKIP: this is the directory layout deploy/macos/install.sh makes; there is nothing to test on $(uname -s)"
  exit 0
fi
. test/fixtures/portable.sh
. test/fixtures/host_isolation.sh
. test/fixtures/broker_impl.sh

PEER=${BROKER_TEST_PEER_USER:-}
if [ -z "$PEER" ] || ! sudo -n -u "$PEER" true 2>/dev/null || [ "$(id -u "$PEER")" = "$(id -u)" ]; then
  echo "SETUP: set BROKER_TEST_PEER_USER to a second local user reachable by sudo -n -u" >&2
  exit 2
fi
GROUP=""
for g in $(id -G); do
  [[ " $(id -G "$PEER") " == *" $g "* ]] || { GROUP=$g; break; }
done
[ -n "$GROUP" ] || { echo "SETUP: $(id -un) needs a group that $PEER is not in" >&2; exit 2; }

ROOT=$(mktemp -d "$(cd "$(getconf DARWIN_USER_TEMP_DIR)/.." && pwd -P)/macos-layout-e2e.XXXXXX") || exit 2
ROOT=$(cd "$ROOT" && pwd -P)
BROKER_PID=""
cleanup() {
  killgrp "$BROKER_PID"
  if [ -n "${KEEP:-}" ]; then echo "kept: $ROOT"; else rm -rf "$ROOT"; fi
}
trap cleanup EXIT

RUN=$ROOT/state/run
HOME_DIR=$ROOT/state/operator
SOCK=$RUN/exec.sock
APPROVE=$RUN/approve.sock
PIN=$RUN/empty-cwd
chmod 755 "$ROOT"
mkdir -p "$RUN" "$HOME_DIR/run" "$ROOT/tmp"
chmod 755 "$ROOT/state"
chmod 700 "$HOME_DIR" "$ROOT/tmp"
chgrp "$GROUP" "$RUN"
chmod 750 "$RUN"
printf 'default: ask\nrules:\n  - match: "pwd -P"\n    action: allow\n  - match: "id -u"\n    action: allow\n' > "$HOME_DIR/policy.yaml"
setup_host_isolation "$ROOT"
cp host/runner.py "$ROOT/bin/runner.py"
chmod 755 "$ROOT/bin" "$ROOT/bin/runner.py"
sed "s#/usr/local/lib/the-broker/runner.py#$ROOT/bin/runner.py#" host/broker-umask-exec > "$BROKER_UMASK_WRAPPER"
BROKER_RUNNER_PY=$ROOT/bin/runner.py
broker_cmd || { echo "SETUP: cannot build the broker" >&2; exit 2; }

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }
as_peer() { (cd / && sudo -n -u "$PEER" -- "$@") 2>&1; }
connect() { as_peer /usr/bin/python3 -I -c 'import socket,sys; sys.exit(socket.socket(socket.AF_UNIX).connect_ex(sys.argv[1]))' "$1" >/dev/null; echo $?; }
ask() {
  curl -s --max-time 30 --unix-socket "$SOCK" -H 'Content-Type: application/json' -d "$1" http://localhost/exec
}
field() { python3 -I -c 'import json,sys; print(json.load(sys.stdin).get(sys.argv[1], ""))' "$1" 2>/dev/null; }

HOME="$HOME_DIR" TMPDIR="$ROOT/tmp" \
  BROKER_SOCKET="$SOCK" APPROVE_SOCKET="$APPROVE" BROKER_SITE_CONFIG=/nonexistent/site.json BROKER_ENV_FILE="$HOME_DIR/.env" \
  POLICY_PATH="$HOME_DIR/policy.yaml" GRANTS_PATH="$HOME_DIR/grants.json" AUDIT_PATH="$HOME_DIR/run/audit.jsonl" QUEUE_PATH="$HOME_DIR/run/queue.jsonl" \
  ASKS_PATH="$HOME_DIR/run/asks.jsonl" ALERTS_PATH="$HOME_DIR/run/alerts.jsonl" OP_READ_STATE_PATH="$HOME_DIR/run/op-reads.json" \
  BROKER_RUNNER_USER="$PEER" BROKER_RUNNER_HOME="$(dscl . -read "/Users/$PEER" NFSHomeDirectory | sed 's/^[^ ]* //')" \
  BROKER_UMASK_WRAPPER="$BROKER_UMASK_WRAPPER" BROKER_RUNNER_PY="$BROKER_RUNNER_PY" BROKER_HOST_ETC="$BROKER_HOST_ETC" BROKER_HOST_OWNER_UID="$BROKER_HOST_OWNER_UID" \
  setsid "${BROKER_CMD[@]}" > "$ROOT/daemon.out" 2>&1 &
BROKER_PID=$!
for _ in $(seq 1 150); do
  [ -S "$SOCK" ] && [ -S "$APPROVE" ] && [ "$(curl -s --unix-socket "$SOCK" -o /dev/null -w '%{http_code}' http://localhost/status)" = 200 ] && break
  sleep 0.1
done
ok "the daemon starts in the installed layout" "$([ -S "$SOCK" ] && [ -S "$APPROVE" ] && echo 1 || echo 0)" "$(tail -5 "$ROOT/daemon.out")"

ok "control: the runner can reach the directory above it" "$(as_peer /bin/ls "$ROOT/state" >/dev/null && echo 1 || echo 0)"
ok "control: without the search entry the runner cannot reach the pinned directory" "$(as_peer /bin/test -d "$PIN" >/dev/null && echo 0 || echo 1)"
chmod +a "user:$PEER allow search" "$RUN"
ok "with it the runner can" "$(as_peer /bin/test -d "$PIN" >/dev/null && echo 1 || echo 0)"

REPLY=$(ask '{"command":"id","args":["-u"]}')
ok "a brokered command runs as the runner" "$([ "$(field stdout <<<"$REPLY")" = "$(id -u "$PEER")" ] && echo 1 || echo 0)" "$REPLY $(tail -3 "$ROOT/daemon.out")"
REPLY=$(ask '{"command":"pwd","args":["-P"]}')
ok "it works in the pinned empty directory" "$([ "$(field stdout <<<"$REPLY")" = "$PIN" ] && echo 1 || echo 0)" "$REPLY"
REPLY=$(cd "$PIN" && sudo -n -u "$PEER" -- /usr/bin/git rev-parse --git-dir 2>&1)
ok "git finds its working directory from there" "$(grep -q 'not a git repository' <<<"$REPLY" && echo 1 || echo 0)" "$REPLY"

ok "the runner cannot list the run directory" "$(as_peer /bin/ls "$RUN" >/dev/null && echo 0 || echo 1)"
ok "the runner cannot write in the run directory or the pinned one" "$(as_peer /usr/bin/touch "$RUN/x" >/dev/null || as_peer /usr/bin/touch "$PIN/x" >/dev/null; [ ! -e "$RUN/x" ] && [ ! -e "$PIN/x" ] && echo 1 || echo 0)"
ok "the runner cannot open approve.sock or exec.sock" "$([ "$(connect "$APPROVE")" = 13 ] && [ "$(connect "$SOCK")" = 13 ] && echo 1 || echo 0)" "$(connect "$APPROVE") $(connect "$SOCK")"
ok "the runner cannot read the operator's home" "$(as_peer /bin/cat "$HOME_DIR/policy.yaml" >/dev/null && echo 0 || echo 1)"
ok "exec.sock takes the run directory's group, and only its owner can open approve.sock" \
  "$([ "$(/usr/bin/stat -f '%g %Lp' "$SOCK")" = "$GROUP 660" ] && [ "$(/usr/bin/stat -f %Lp "$APPROVE")" = 600 ] && echo 1 || echo 0)" "$(/usr/bin/stat -f '%g %Lp' "$SOCK" "$APPROVE" | tr '\n' ' ')"

echo "$n assertions executed (expected 12), $failed failed"
[ "$failed" = 0 ] && [ "$n" = 12 ]
