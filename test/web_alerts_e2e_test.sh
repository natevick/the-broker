#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
REPO=$PWD
BASE=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
[ -w "$BASE" ] || BASE=$(cd "${TMPDIR:-/tmp}" && pwd -P)
ROOT=$(mktemp -d "$BASE/wa.XXXXXX")
. test/fixtures/host_isolation.sh
. test/fixtures/broker_impl.sh
broker_cmd || exit 2
setup_host_isolation "$ROOT"
trap 'killgrp "${BROKER_PID:-}"; [ -n "${KEEP:-}" ] && echo "kept: $ROOT" || rm -rf "$ROOT"' EXIT

mkdir -p "$ROOT/broker" "$ROOT/run" "$ROOT/aws/sso/cache"
SOCK="$ROOT/run/exec.sock"
APPROVE="$ROOT/run/approve.sock"
FINISH="$ROOT/finish"
TOKEN="$ROOT/aws/sso/cache/$(python3 -c 'import hashlib; print(hashlib.sha1(b"ops").hexdigest())').json"
CODE="WXYZ-ABCD"
TEXT="The agent: 3 PRs open, 1 failing check <b>not bold</b>"

cat > "$ROOT/aws-bin" <<EOF2
#!/bin/sh
printf 'If the browser does not open, open the following URL:\n\nhttps://device.sso.us-east-1.amazonaws.com/\n\nThen enter the code:\n\n$CODE\n'
while [ ! -e "$FINISH" ]; do sleep 0.1; done
printf '{"accessToken":"SSOTOKENDONOTLOG","expiresAt":"%s","region":"us-east-1","startUrl":"https://example.awsapps.com/start","sessionName":"ops"}\n' \
  "\$(perl -MPOSIX -e 'print strftime(q(%Y-%m-%dT%H:%M:%SZ), gmtime(time + 28800))')" > "$TOKEN"
EOF2
chmod +x "$ROOT/aws-bin"
cat > "$ROOT/aws/config" <<'EOF2'
[sso-session ops]
sso_start_url = https://example.awsapps.com/start
sso_region = us-east-1
EOF2
printf 'default: ask\nrules: []\n' > "$ROOT/broker/policy.yaml"

BROKER_SOCKET="$SOCK" POLICY_PATH="$ROOT/broker/policy.yaml" GRANTS_PATH="$ROOT/broker/grants.json" AUDIT_PATH="$ROOT/run/audit.jsonl" \
  QUEUE_PATH="$ROOT/run/queue.jsonl" APPROVE_SOCKET="$APPROVE" BROKER_ENV_FILE="$ROOT/none.env" \
  AWS_HOME="$ROOT/aws" AWS_CONFIG_FILE="$ROOT/aws/config" AWS_SSO_CACHE_DIR="$ROOT/aws/sso/cache" AWS_BIN="$ROOT/aws-bin" \
  APPROVAL_TIMEOUT_MS=30000 \
  setsid "${BROKER_CMD[@]}" > "$ROOT/broker.log" 2>&1 &
BROKER_PID=$!
for _ in $(seq 1 80); do [ -S "$SOCK" ] && [ "$(file_mode "$APPROVE" 2>/dev/null)" = 600 ] && break; sleep 0.25; done
if [ ! -S "$SOCK" ]; then echo "FAIL: broker never opened its sockets"; cat "$ROOT/broker.log"; exit 2; fi

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }

SENT=$(curl -s --max-time 30 --unix-socket "$SOCK" http://localhost/notify -H 'content-type: application/json' -d "$(python3 -I -c 'import json,sys; print(json.dumps({"text": sys.argv[1]}))' "$TEXT")")
case "$SENT" in *'"stored":true'*) ok "W1: /notify answered stored with no chat bot configured" 1;; *) ok "W1: /notify answered stored with no chat bot configured" 0 "$SENT";; esac

OUT=$(cd web && REAL_BROKER_APPROVE_SOCK="$APPROVE" REAL_BROKER_EXEC_SOCK="$SOCK" REAL_BROKER_FINISH_FILE="$FINISH" \
  REAL_BROKER_ALERT_TEXT="$TEXT" REAL_BROKER_DEVICE_CODE="$CODE" go test -count=1 -v -run 'TestRealBrokerAlertsAndDeviceCodesReachBrokerWebWithNoChatBot$' . 2>&1)
RC=$?
echo "$OUT" | tail -12
[ "$RC" = 0 ] && ok "W2: the go test against the real broker exits 0" 1 || ok "W2: the go test against the real broker exits 0" 0 "rc=$RC"
if [ "$(echo "$OUT" | grep -c '^--- PASS: TestRealBrokerAlertsAndDeviceCodesReachBrokerWebWithNoChatBot')" = 1 ]; then ok "W3: the test ran and passed, it was not skipped" 1; else ok "W3: the test ran and passed, it was not skipped" 0 "$(echo "$OUT" | grep -E '^(---|ok|FAIL)')"; fi
if [ "$(grep -c "$CODE" "$ROOT/run/audit.jsonl" | head -1)" = 0 ] && [ ! -e "$ROOT/run/alerts.jsonl" -o "$(grep -c "$CODE" "$ROOT/run/alerts.jsonl" 2>/dev/null | head -1)" = 0 ]; then ok "W4: the device code is in neither the audit nor the alert store on disk" 1; else ok "W4: the device code is in neither the audit nor the alert store on disk" 0; fi

EXPECTED=4
echo
echo "$n assertions executed (expected $EXPECTED), $failed failed"
[ "$n" = "$EXPECTED" ] || { echo "HARNESS DEFECT: assertion count mismatch"; exit 2; }
[ "$failed" = "0" ] || exit 1
