#!/usr/bin/env bash

set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
. test/fixtures/host_isolation.sh
. test/fixtures/broker_impl.sh
broker_cmd || exit 2
ROOT=$(mktemp -d)
trap 'killgrp "${BROKER_PID:-}" "${PANE_PID:-}"; [ -n "${KEEP:-}" ] && echo "kept: $ROOT" || rm -rf "$ROOT"' EXIT

mkdir -p "$ROOT/broker" "$ROOT/run" "$ROOT/aws/sso/cache"
CALLS="$ROOT/aws-calls.log"
MODE="$ROOT/aws-mode"
DECISION="$ROOT/pane-decision"
TOKEN="$ROOT/aws/sso/cache/$(python3 -c 'import hashlib; print(hashlib.sha1(b"ops").hexdigest())').json"
URL="https://device.sso.us-east-1.amazonaws.com/"
CODE="WXYZ-ABCD"

cat > "$ROOT/aws-bin" <<EOF
#!/bin/sh
echo "\$@" >> "$CALLS"
if [ "\$(cat "$MODE")" = "hold" ]; then while [ ! -e "$ROOT/aws-go" ]; do sleep 0.1; done; fi
printf 'Attempting to automatically open the SSO authorization page in your default browser.\n'
printf 'If the browser does not open, open the following URL:\n\n$URL\n\nThen enter the code:\n\n$CODE\n'
sleep 0.3 >/dev/null 2>&1
if [ "\$(cat "$MODE")" = "fail" ]; then
  echo "An error occurred (InvalidGrantException) at $URL?user_code=$CODE" >&2
  exit 1
fi
printf '{"accessToken":"SSOTOKENDONOTLOG","expiresAt":"%s","region":"us-east-1","startUrl":"https://example.awsapps.com/start","sessionName":"ops"}\n' \
  "\$(perl -MPOSIX -e 'print strftime("%Y-%m-%dT%H:%M:%SZ", gmtime(time + \$ARGV[0]))' 28800)" > "$TOKEN"
exit 0
EOF
chmod +x "$ROOT/aws-bin"

cat > "$ROOT/aws/config" <<'EOF'
[sso-session ops]
sso_start_url = https://example.awsapps.com/start
sso_region = us-east-1

[profile corp-prd-ro]
sso_session = ops
sso_account_id = 111111111111
sso_role_name = CorpEngineeringReadOnly
region = us-east-1
EOF

cat > "$ROOT/broker/policy.yaml" <<'EOF'
default: ask
rules:
  - match: "aws sts get-caller-identity **"
    action: allow
aws_profiles:
  corp-prd-ro: allow
EOF

cat > "$ROOT/webpane.py" <<'PY'
import json, os, socket, sys

root = sys.argv[1]
s = socket.socket(socket.AF_UNIX)
s.connect(root + "/run/approve.sock")
send = lambda o: s.sendall((json.dumps(o) + "\n").encode())
send({"type": "alerts.subscribe", "ref": 1})
open(root + "/pane-ready", "w").close()
for line in s.makefile("r"):
    m = json.loads(line)
    if m.get("type") == "add":
        with open(root + "/asks.jsonl", "a") as o:
            o.write(line)
        send({"id": m["requestId"], "decision": open(root + "/pane-decision").read().strip()})
    elif m.get("type") in ("alerts", "alerts.result") and m.get("deviceCodes"):
        with open(root + "/devicecodes.jsonl", "a") as o:
            o.write(line)
PY

cat > "$ROOT/rpc.py" <<'PY'
import json, socket, sys
s = socket.socket(socket.AF_UNIX)
s.settimeout(15)
s.connect(sys.argv[1])
s.sendall((json.dumps({**json.loads(sys.argv[2]), "ref": 1}) + "\n").encode())
for line in s.makefile("r"):
    if json.loads(line).get("ref") == 1:
        print(line.strip())
        break
PY

SOCK="$ROOT/run/exec.sock"
APPROVE="$ROOT/run/approve.sock"
echo approve > "$DECISION"
echo ok > "$MODE"

BROKER_SOCKET="$SOCK" POLICY_PATH="$ROOT/broker/policy.yaml" AUDIT_PATH="$ROOT/run/audit.jsonl" \
  QUEUE_PATH="$ROOT/run/queue.jsonl" APPROVE_SOCKET="$APPROVE" \
  BROKER_ENV_FILE="$ROOT/none.env" AWS_HOME="$ROOT/aws" AWS_CONFIG_FILE="$ROOT/aws/config" \
  AWS_SSO_CACHE_DIR="$ROOT/aws/sso/cache" AWS_BIN="$ROOT/aws-bin" \
  APPROVAL_TIMEOUT_MS=20000 AWS_LOGIN_TIMEOUT_MS=20000 \
  setsid "${BROKER_CMD[@]}" > "$ROOT/broker.log" 2>&1 &
BROKER_PID=$!

for _ in $(seq 1 80); do [ -S "$SOCK" ] && [ -S "$APPROVE" ] && break; sleep 0.25; done
if [ ! -S "$SOCK" ]; then echo "FAIL: broker never opened its socket"; cat "$ROOT/broker.log"; exit 2; fi

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }
post_code() { curl -s -o /dev/null -w '%{http_code}' --max-time 60 --unix-socket "$SOCK" http://localhost/exec -H 'content-type: application/json' -d "$1"; }
post() { curl -s --max-time 60 --unix-socket "$SOCK" http://localhost/exec -H 'content-type: application/json' -d "$1"; }
calls() { if [ -f "$CALLS" ]; then wc -l < "$CALLS" | tr -d ' '; else echo 0; fi; }
audit_has() { local c; c=$(grep -c -- "$1" "$ROOT/run/audit.jsonl" 2>/dev/null | head -1); echo "${c:-0}"; }
has() { case "$1" in *"$2"*) echo 1;; *) echo 0;; esac; }
t() { if [ "$2" = "$3" ]; then ok "$1" 1; else ok "$1" 0 "got '$2' want '$3'"; fi; }
start_pane() {
  rm -f "$ROOT/pane-ready"
  setsid python3 "$ROOT/webpane.py" "$ROOT" &
  PANE_PID=$!
  for _ in $(seq 1 40); do [ -f "$ROOT/pane-ready" ] && return 0; sleep 0.25; done
  echo "FAIL: pane client never attached"; exit 2
}

BEFORE=$(calls)
t "T0c: that refusal is a 503" "$(post_code '{"awsLogin":"ops"}')" 503
R=$(post '{"awsLogin":"ops"}')
case "$R" in *"NOT started"*) ok "T0: with no broker-web connected, aws-login refuses with 503 and says NOT started" 1;; *) ok "T0: with no broker-web connected, aws-login refuses with 503 and says NOT started" 0 "$R";; esac
if [ "$(calls)" = "$BEFORE" ]; then ok "T0b: nothing was spawned" 1; else ok "T0b: nothing was spawned" 0 "calls $BEFORE->$(calls)"; fi

start_pane
R=$(post '{"awsLogin":"ops","reason":"e2e"}')

case "$R" in *"refreshed, expires"*) ok "T1: an approved login returns the refreshed line with an expiry, with no chat-bot setting at all" 1;; *) ok "T1: an approved login returns the refreshed line with an expiry, with no chat-bot setting" 0 "$R";; esac
case "$R" in *'"exitCode":0'*) ok "T1b: the client sees exit 0" 1;; *) ok "T1b: the client sees exit 0" 0 "$R";; esac
if [ "$(grep -c "Refresh AWS SSO session 'ops'?" "$ROOT/asks.jsonl" 2>/dev/null | head -1)" = 1 ]; then ok "T2: the pane was asked to approve the refresh" 1; else ok "T2: the pane was asked to approve the refresh" 0 "$(cat "$ROOT/asks.jsonl" 2>/dev/null)"; fi

CARD=$(python3 -I -c '
import json, sys
frames = [json.loads(l) for l in open(sys.argv[1])]
cards = [c for f in frames for c in f["deviceCodes"]]
c = cards[0]
print(c["session"], c["userCode"], c["verificationUrl"], c["expiresAt"] > c["at"])
' "$ROOT/devicecodes.jsonl" 2>&1)
if [ "$CARD" = "ops $CODE $URL True" ]; then ok "T3: the subscriber was pushed the session, user code, URL and an expiry" 1; else ok "T3: the subscriber was pushed the session, user code, URL and an expiry" 0 "$CARD"; fi
LISTED=$(python3 -I "$ROOT/rpc.py" "$APPROVE" '{"type":"alerts.list"}')
if [ "$(has "$LISTED" '"deviceCodes":[]')" = 1 ]; then ok "T4: alerts.list shows no device code once the login has ended" 1; else ok "T4: alerts.list shows no device code once the login has ended" 0 "$LISTED"; fi

if [ "$(audit_has '"decisionReason":"aws-login ops requested"')" -ge 1 ]; then ok "T5: the audit records the request" 1; else ok "T5: the audit records the request" 0 "$(tail -3 "$ROOT/run/audit.jsonl")"; fi
if [ "$(audit_has '"decisionReason":"aws-login ops approved"')" -ge 1 ]; then ok "T5b: the audit records the approval" 1; else ok "T5b: the audit records the approval" 0; fi
if [ "$(audit_has '"decisionReason":"aws-login ops refreshed"')" -ge 1 ]; then ok "T5c: the audit records the refresh" 1; else ok "T5c: the audit records the refresh" 0; fi
if [ "$(audit_has 'device.sso')" = "0" ]; then ok "T6: the audit never contains the verification URL" 1; else ok "T6: the audit never contains the verification URL" 0; fi
if [ "$(audit_has "$CODE")" = "0" ]; then ok "T6b: the audit never contains the user code" 1; else ok "T6b: the audit never contains the user code" 0; fi
if [ "$(audit_has 'SSOTOKENDONOTLOG')" = "0" ]; then ok "T6c: the audit never contains the access token" 1; else ok "T6c: the audit never contains the access token" 0; fi

echo deny > "$DECISION"
BEFORE=$(calls)
R=$(post '{"awsLogin":"ops"}')
case "$R" in *"Denied by the operator"*) ok "T7: a denied login is refused" 1;; *) ok "T7: a denied login is refused" 0 "$R";; esac
if [ "$(calls)" = "$BEFORE" ]; then ok "T7b: nothing was spawned for a denied login" 1; else ok "T7b: nothing was spawned for a denied login" 0 "calls $BEFORE->$(calls)"; fi
if [ "$(audit_has '"decisionReason":"aws-login ops failed: denied by the operator"')" -ge 1 ]; then ok "T7c: the denial is on the record" 1; else ok "T7c: the denial is on the record" 0; fi

echo approve > "$DECISION"
echo fail > "$MODE"
R=$(post '{"awsLogin":"ops"}')
case "$R" in *"not refreshed"*) ok "T8: a failing aws sso login is reported as not refreshed" 1;; *) ok "T8: a failing aws sso login is reported as not refreshed" 0 "$R";; esac
case "$R" in *InvalidGrantException*) ok "T8b: the failure carries the CLI's stderr tail" 1;; *) ok "T8b: the failure carries the CLI's stderr tail" 0 "$R";; esac
case "$R" in *"$CODE"*|*device.sso*) ok "T8c: the failure carries no URL or code" 0 "$R";; *) ok "T8c: the failure carries no URL or code" 1;; esac
case "$R" in *'"exitCode":1'*) ok "T8d: the client sees a non-zero exit" 1;; *) ok "T8d: the client sees a non-zero exit" 0 "$R";; esac
if [ "$(audit_has '"decisionReason":"aws-login ops failed"')" -ge 1 ]; then ok "T8e: the failure is on the record" 1; else ok "T8e: the failure is on the record" 0; fi
LISTED=$(python3 -I "$ROOT/rpc.py" "$APPROVE" '{"type":"alerts.list"}')
if [ "$(has "$LISTED" '"deviceCodes":[]')" = 1 ]; then ok "T8f: a failed login also leaves no device code behind" 1; else ok "T8f: a failed login also leaves no device code behind" 0 "$LISTED"; fi

R=$(post '{"awsLogin":"nope"}')
case "$R" in *"Unknown sso-session"*) ok "T9: an sso-session that is not in ~/.aws/config is refused" 1;; *) ok "T9: an sso-session that is not in ~/.aws/config is refused" 0 "$R";; esac

echo hold > "$MODE"
rm -f "$ROOT/aws-go"
ASKS=$(wc -l < "$ROOT/asks.jsonl")
( START=$(date +%s); post '{"awsLogin":"ops"}' > "$ROOT/m1.out"; echo $(( $(date +%s) - START )) > "$ROOT/m1.secs" ) &
M1_PID=$!
for _ in $(seq 1 60); do [ "$(wc -l < "$ROOT/asks.jsonl")" -gt "$ASKS" ] && break; sleep 0.25; done
sleep 0.5
killgrp "$PANE_PID"; PANE_PID=""
sleep 1
touch "$ROOT/aws-go"
wait "$M1_PID"
R=$(cat "$ROOT/m1.out")
case "$R" in *"could not be delivered: broker-web is not connected"*) ok "T11: the subscriber dropping after approval aborts the login with a clear error" 1;; *) ok "T11: the subscriber dropping after approval aborts the login with a clear error" 0 "$R";; esac
if [ "$(cat "$ROOT/m1.secs")" -lt 10 ]; then ok "T11b: it failed at once, not after the login timeout" 1; else ok "T11b: it failed at once, not after the login timeout" 0 "took $(cat "$ROOT/m1.secs")s"; fi
case "$R" in *'"exitCode":1'*) ok "T11c: the client sees a non-zero exit" 1;; *) ok "T11c: the client sees a non-zero exit" 0 "$R";; esac
LISTED=$(python3 -I "$ROOT/rpc.py" "$APPROVE" '{"type":"alerts.list"}')
if [ "$(has "$LISTED" '"deviceCodes":[]')" = 1 ]; then ok "T11d: no device code is left behind" 1; else ok "T11d: no device code is left behind" 0 "$LISTED"; fi

echo ok > "$MODE"
start_pane
CLIENT=$(BROKER_SOCKET="$SOCK" ./client/broker-run --aws-login ops 2>&1)
case "$CLIENT" in *"AWS SSO 'ops' refreshed"*) ok "T10: broker-run --aws-login ops prints the outcome" 1;; *) ok "T10: broker-run --aws-login ops prints the outcome" 0 "$CLIENT";; esac

EXPECTED=29
echo
echo "$n assertions executed (expected $EXPECTED), $failed failed"
[ "$n" = "$EXPECTED" ] || { echo "HARNESS DEFECT: assertion count mismatch"; exit 2; }
[ "$failed" = "0" ] || exit 1
