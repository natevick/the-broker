#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
BASE=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
[ -w "$BASE" ] || BASE=$(cd "${TMPDIR:-/tmp}" && pwd -P)
ROOT=$(mktemp -d "$BASE/gr.XXXXXX")
. test/fixtures/host_isolation.sh
. test/fixtures/broker_impl.sh
. test/fixtures/sso_portal.sh
broker_cmd || exit 2
setup_host_isolation "$ROOT"
stop_broker() { killgrp "${BROKER_PID:-}"; BROKER_PID=""; }
trap 'stop_broker; killgrp "${PORTAL_PID:-}"; [ -n "${KEEP:-}" ] && echo "kept: $ROOT" || rm -rf "$ROOT"' EXIT

mkdir -p "$ROOT/bin" "$ROOT/broker" "$ROOT/run" "$ROOT/aws/sso/cache"
CALLS="$ROOT/calls.log"; : > "$CALLS"
start_sso_portal "$ROOT" aws-calls.log || exit 2
GRANTS="$ROOT/broker/grants.json"
SOCK="$ROOT/run/exec.sock"
APPROVE="$ROOT/run/approve.sock"

cat > "$ROOT/bin/sudo" <<EOF
#!/bin/sh
echo "SUDO \$*" >> "$CALLS"
[ "\$1" = "-n" ] && shift
case "\$1" in --preserve-env=*) shift;; esac
if [ "\$1" = "-u" ]; then shift 2; [ "\$1" = "--" ] && shift; exec "\$@"; fi
[ "\$1" = "--" ] && shift
if [ "\$2" = "--check" ]; then exec /usr/bin/python3 -I "\$@"; fi
shift 2
echo "RAN-AS-ROOT \$*" >> "$CALLS"
EOF
chmod +x "$ROOT/bin/sudo"

cat > "$ROOT/aws-bin" <<EOF
#!/bin/sh
echo "\$@" >> "$ROOT/aws-calls.log"
exp=\$(( ( \$(date +%s) + 3600 ) * 1000 ))
printf '{"roleCredentials":{"accessKeyId":"AKIA-TESTKEY","secretAccessKey":"S","sessionToken":"T","expiration":%s}}\n' "\$exp"
EOF
chmod +x "$ROOT/aws-bin"
cat > "$ROOT/aws/config" <<'EOF'
[sso-session ops]
sso_start_url = https://example.awsapps.com/start
sso_region = us-east-1

[profile corp-ro]
sso_session = ops
sso_account_id = 111111111111
sso_role_name = ReadOnly
region = us-east-1

[profile corp-rw]
sso_session = ops
sso_account_id = 111111111111
sso_role_name = Access
region = us-east-1

[profile corp-unlisted]
sso_session = ops
sso_account_id = 222222222222
sso_role_name = Access
region = us-east-1
EOF
python3 - "$ROOT" <<'PY'
import hashlib, json, os, sys, time
root = sys.argv[1]
tok = {"accessToken": "t", "expiresAt": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() + 3600)),
       "region": "us-east-1", "startUrl": "https://example.awsapps.com/start", "sessionName": "ops"}
open(os.path.join(root, "aws", "sso", "cache", hashlib.sha1(b"ops").hexdigest() + ".json"), "w").write(json.dumps(tok))
PY

POLICY_WITH_RW='default: ask
rules:
  - match: "echo free *"
    action: allow
  - match: "echo denied *"
    action: deny
  - match: "id *"
    action: ask
aws_profiles:
  corp-ro: allow
  corp-rw: ask
'
printf '%s' "$POLICY_WITH_RW" > "$ROOT/broker/policy.yaml"

cat > "$ROOT/pane.py" <<'EOF'
import json, socket, sys, time
mode, path = sys.argv[1], sys.argv[2]
arg = json.loads(sys.argv[3]) if len(sys.argv) > 3 else {}
s = socket.socket(socket.AF_UNIX)
s.settimeout(20)
s.connect(path)
f = s.makefile("r")
send = lambda o: s.sendall((json.dumps(o) + "\n").encode())
def until(pred):
    for line in f:
        m = json.loads(line)
        if pred(m):
            return m
result = lambda: until(lambda m: m.get("type") == "grant.result")
if mode == "rpc":
    send({**arg, "ref": 1})
    print(json.dumps(result()))
elif mode == "from-request":
    open(arg.pop("ready"), "w").close()
    add = until(lambda m: m.get("type") == "add")
    send({**arg, "requestId": add["requestId"], "ref": 1})
    print(json.dumps(result()))
    if add.get("root"):
        send({"id": add["requestId"], "decision": "deny"})
        time.sleep(0.5)
EOF

start_broker() {
  rm -f "$SOCK" "$APPROVE"
  BROKER_SOCKET="$SOCK" POLICY_PATH="$ROOT/broker/policy.yaml" GRANTS_PATH="$GRANTS" AUDIT_PATH="$ROOT/run/audit.jsonl" \
    QUEUE_PATH="$ROOT/run/queue.jsonl" APPROVE_SOCKET="$APPROVE" BROKER_ENV_FILE="$ROOT/none.env" \
    PATH="$ROOT/bin:$PATH" BROKER_SUDO_WRAPPER="$PWD/host/broker-sudo-exec" APPROVAL_TIMEOUT_MS=8000 \
    AWS_HOME="$ROOT/aws" AWS_CONFIG_FILE="$ROOT/aws/config" AWS_SSO_CACHE_DIR="$ROOT/aws/sso/cache" AWS_BIN="$ROOT/aws-bin" AWS_SSO_PORTAL_URL="$PORTAL_URL" \
    setsid "${BROKER_CMD[@]}" >> "$ROOT/broker.log" 2>&1 &
  BROKER_PID=$!
  # shellcheck disable=SC2016
  setsid bash -c 'while kill -0 "$1" 2>/dev/null; do sleep 1; done; kill -KILL -- "-$2" 2>/dev/null' _ "$$" "$BROKER_PID" >/dev/null 2>&1 &
  for _ in $(seq 1 80); do [ -S "$SOCK" ] && [ "$(file_mode "$APPROVE" 2>/dev/null)" = 600 ] && return 0; sleep 0.25; done
  echo "FAIL: broker never opened its sockets"; cat "$ROOT/broker.log"; exit 2
}
start_broker

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }
t() { if [ "$2" = "$3" ]; then ok "$1" 1; else ok "$1" 0 "got '$2' want '$3'"; fi; }
has() { case "$1" in *"$2"*) echo 1;; *) echo 0;; esac; }
post() { curl -s --max-time 30 --unix-socket "$SOCK" http://localhost/exec -H 'content-type: application/json' -d "$1"; }
grant() { python3 "$ROOT/pane.py" rpc "$APPROVE" "$1"; }
jf() { python3 -c 'import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))' "$1"; }
sha() { sha256_of "$GRANTS"; }
audit_n() { grep -c -- "$1" "$ROOT/run/audit.jsonl" 2>/dev/null | head -1; }
ran() { case "$1" in *'"exitCode":0'*) has "$1" "$2";; *) echo 0;; esac; }

t "E0: approve.sock is mode 0600" "$(file_mode "$APPROVE")" 600

R=$(post '{"command":"echo","args":["free","hi"]}')
t "E1: control - an allow-tier command really runs through the fake sudo" "$(ran "$R" 'free hi')" 1
R=$(post '{"command":"echo","args":["granted","hi"]}')
t "E2: control - an ask-tier command with no grant and no approver is refused" "$(has "$R" 'requires approval')" 1

R=$(grant '{"type":"grant.create","match":"echo denied *"}')
t "E3: a grant over a deny-tier pattern is refused at create" "$(echo "$R" | jf "d['ok']")$(has "$R" 'cannot widen a file deny')" False1
R=$(post '{"command":"echo","args":["denied","x"]}')
t "T1: a deny can't be widened: the granted deny-tier command is still denied" "$(has "$R" 'denied by policy')" 1
t "T1b: nothing ran" "$(has "$R" 'stdout')" 0

R=$(grant '{"type":"grant.create","match":"echo granted *","note":"e2e"}')
GID=$(echo "$R" | jf "d['grant']['id']")
t "D1: a grant created without a duration lasts 15 minutes" "$(echo "$R" | jf "d['grant']['expiresAt'] - d['grant']['createdAt']")" 900000
R=$(post '{"command":"echo","args":["granted","hi"]}')
t "T1c: control - the same grant does turn an ask-tier command into a run" "$(ran "$R" 'granted hi')" 1
t "A1: the executed command's audit line carries the grant id" "$(grep '"action":"echo granted hi"' "$ROOT/run/audit.jsonl" | grep '"decision":"allow"' | grep -c "\"grantId\":\"$GID\"")" 1
t "A2: create and use were audited with the grant id" "$(grep -c "\"decision\":\"grant-\(create\|use\)\".*\"grantId\":\"$GID\"" "$ROOT/run/audit.jsonl")" 2
R=$(post '{"command":"echo","args":["granted","hi"],"awsProfile":"corp-ro"}')
t "T8: a grant doesn't match under a different AWS profile" "$(has "$R" 'requires approval')" 1

R=$(grant '{"type":"grant.create","match":"echo awsgrant *","awsProfile":"corp-rw"}')
t "T2c: control - a grant can cover an ask-tier AWS profile" "$(echo "$R" | jf "d['ok']")" True
R=$(post '{"command":"echo","args":["awsgrant","hi"],"awsProfile":"corp-rw"}')
t "T2d: control - it runs while the profile is listed" "$(ran "$R" 'awsgrant hi')" 1
printf '%s' "${POLICY_WITH_RW/  corp-rw: ask/}" > "$ROOT/broker/policy.yaml"
R=$(post '{"command":"echo","args":["awsgrant","there"],"awsProfile":"corp-rw"}')
t "T2: an AWS profile policy.yaml doesn't list stays denied despite a grant" "$(has "$R" 'denied by policy')$(has "$R" 'awsgrant there')" 10
R=$(grant '{"type":"grant.create","match":"echo awsgrant *","awsProfile":"corp-unlisted"}')
t "T2b: a grant for an unlisted AWS profile can't even be created" "$(echo "$R" | jf "d['ok']")" False

grant '{"type":"grant.create","match":"echo short *","duration":1500}' > /dev/null
R=$(post '{"command":"echo","args":["short","1"]}')
t "T5c: control - a short grant runs while live" "$(ran "$R" 'short 1')" 1
sleep 2
R=$(post '{"command":"echo","args":["short","2"]}')
t "T5: an expired grant stops matching" "$(has "$R" 'requires approval')" 1
t "T5b: the expiry was audited" "$(audit_n '"decision":"grant-expire"')" 1

REFUSED='{"error":"Grants can only be created, edited, extended or revoked by a human on the approval socket."}'
for body in '{"type":"grant.create","match":"echo evil *"}' '{"grant":{"create":{"match":"echo evil *"}}}' '{"grantCreate":"x","command":"echo","args":["evil","x"]}'; do
  B=$(sha); OUT=$(mktemp)
  C=$(curl -s -o "$OUT" -w '%{http_code}' --max-time 10 --unix-socket "$SOCK" -X POST "http://localhost/exec" -H 'content-type: application/json' -d "$body")
  t "T7: exec.sock /exec refuses grant body ${body:0:28}" "$([ "$C" = 403 ] && [ "$(cat "$OUT")" = "$REFUSED" ] && [ "$(sha)" = "$B" ] && echo 1 || echo 0)" 1
  rm -f "$OUT"
done
for spec in "POST /grants" "POST /grants/create" "POST /grants/edit" "POST /grants/extend" "POST /grants/revoke" "PUT /grants/$GID" "PATCH /grants/$GID" "DELETE /grants/$GID"; do
  B=$(sha); OUT=$(mktemp)
  C=$(curl -s -o "$OUT" -w '%{http_code}' --max-time 10 --unix-socket "$SOCK" -X "${spec% *}" "http://localhost${spec#* }" -H 'content-type: application/json' -d "{\"id\":\"$GID\",\"match\":\"echo evil *\",\"duration\":\"indefinite\"}")
  t "T7: exec.sock ${spec% *} ${spec#* } is rejected and grants.json is untouched" "$([ "$C" = 403 ] && [ "$(cat "$OUT")" = "$REFUSED" ] && [ "$(sha)" = "$B" ] && echo 1 || echo 0)" 1
  rm -f "$OUT"
done
G=$(curl -s --unix-socket "$SOCK" http://localhost/grants)
t "T7: GET /grants lists grants read-only" "$(echo "$G" | jf "any(g['id'] == '$GID' for g in d['grants'])")" True
P=$(curl -s --unix-socket "$SOCK" http://localhost/policy)
t "T7: GET /policy shows the same grants read-only" "$(echo "$P" | jf "any(g['id'] == '$GID' for g in d['grants'])")" True
t "T7: nothing but the legitimate grants ever reached the file" "$(grep -c 'echo evil' "$GRANTS")" 0
B=$(sha); grant '{"type":"grant.create","match":"echo viaapprove *"}' > /dev/null
t "T7: control - the same create over approve.sock succeeds" "$([ "$(sha)" != "$B" ] && echo 1 || echo 0)" 1
t "M1: grants.json is mode 0600" "$(file_mode "$GRANTS")" 600

B=$(sha)
R=$(post "{\"command\":\"cat\",\"args\":[\"$GRANTS\"]}")
t "W1: the agent can't read grants.json through a brokered command" "$(has "$R" 'boundary path')" 1
R=$(post "{\"writeFile\":{\"path\":\"$GRANTS\",\"content\":\"{}\"}}")
t "W2: the agent can't write grants.json through the write path" "$(has "$R" 'boundary')$([ "$(sha)" = "$B" ] && echo 1 || echo 0)" 11

R=$(grant '{"type":"grant.create","match":"bash *"}')
t "T4: a canary pattern is refused on create over the socket" "$(echo "$R" | jf "d['ok']")" False
R=$(grant "{\"type\":\"grant.edit\",\"id\":\"$GID\",\"match\":\"*\"}")
t "T4b: a canary pattern is refused on edit over the socket" "$(echo "$R" | jf "d['ok']")" False

grant '{"type":"grant.create","match":"id *"}' > /dev/null
python3 "$ROOT/pane.py" from-request "$APPROVE" "{\"type\":\"grant.create\",\"match\":\"ROOT *\",\"ready\":\"$ROOT/ready1\"}" > "$ROOT/root.out" &
HELPER=$!
for _ in $(seq 1 40); do [ -f "$ROOT/ready1" ] && break; sleep 0.25; done
R=$(post '{"sudo":true,"command":"id","args":["-u"],"reason":"e2e"}')
wait "$HELPER"
t "T3: root can't be granted: a create from the root request is refused" "$(jf "d['ok']" < "$ROOT/root.out")" False
t "T3b: despite a grant matching 'id *', the root request still went to a human" "$(has "$R" 'Denied by the operator')" 1
t "T3c: and root never ran" "$(grep -c RAN-AS-ROOT "$CALLS")" 0

python3 "$ROOT/pane.py" from-request "$APPROVE" "{\"type\":\"grant.create\",\"match\":\"echo pend *\",\"scope\":\"all\",\"ready\":\"$ROOT/ready2\"}" > "$ROOT/pend.out" &
HELPER=$!
for _ in $(seq 1 40); do [ -f "$ROOT/ready2" ] && break; sleep 0.25; done
R=$(post '{"command":"echo","args":["pend","x"]}')
wait "$HELPER"
PID=$(jf "d['grant']['id']" < "$ROOT/pend.out")
t "R1: creating a grant from a pending request approves and runs it" "$(ran "$R" 'pend x')" 1
t "R2: that execution is tagged with the new grant's id" "$(grep '"action":"echo pend x"' "$ROOT/run/audit.jsonl" | grep '"decision":"allow"' | grep -c "\"grantId\":\"$PID\"")" 1

grant '{"type":"grant.create","match":"echo persist *","duration":"indefinite"}' > /dev/null
stop_broker
start_broker
R=$(post '{"command":"echo","args":["persist","x"]}')
t "T6: grants survive a broker restart and still allow" "$(ran "$R" 'persist x')" 1

R=$(grant "{\"type\":\"grant.revoke\",\"id\":\"$GID\"}")
t "V1: revoke over approve.sock succeeds" "$(echo "$R" | jf "d['ok']")" True
R=$(post '{"command":"echo","args":["granted","hi"]}')
t "V2: a revoked grant stops matching" "$(has "$R" 'requires approval')" 1
t "V3: the revoke was audited" "$(audit_n '"decision":"grant-revoke"')" 1

stop_broker
sleep 0.5
LEFT=$(/bin/ps -eo pid,args | grep -F "$ROOT" | grep -vc grep)
t "O1: no broker process from this run is left behind" "$LEFT" 0

EXPECTED=48
echo
echo "$n assertions executed (expected $EXPECTED), $failed failed"
[ "$n" = "$EXPECTED" ] || { echo "HARNESS DEFECT: assertion count mismatch"; exit 2; }
[ "$failed" = "0" ] || exit 1
