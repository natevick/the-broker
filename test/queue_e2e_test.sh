#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
BASE=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
[ -w "$BASE" ] || BASE=$(cd "${TMPDIR:-/tmp}" && pwd -P)
ROOT=$(mktemp -d "$BASE/qe.XXXXXX")
. test/fixtures/host_isolation.sh
. test/fixtures/broker_impl.sh
. test/fixtures/sso_portal.sh
broker_cmd || exit 2
setup_host_isolation "$ROOT"
stop_broker() { killgrp "${BROKER_PID:-}"; BROKER_PID=""; }
trap 'stop_broker; killgrp "${PORTAL_PID:-}"; [ -n "${KEEP:-}" ] && echo "kept: $ROOT" || rm -rf "$ROOT"' EXIT

mkdir -p "$ROOT/bin" "$ROOT/broker" "$ROOT/run" "$ROOT/out" "$ROOT/aws/sso/cache"
SOCK="$ROOT/run/exec.sock"
APPROVE="$ROOT/run/approve.sock"
OUT="$ROOT/out"
AUDIT="$ROOT/run/audit.jsonl"

CALLS="$ROOT/calls.log"; : > "$CALLS"
start_sso_portal "$ROOT" aws-calls.log || exit 2
cat > "$ROOT/bin/sudo" <<EOF
#!/bin/sh
echo "SUDO \$*" >> "$CALLS"
[ "\$1" = "-n" ] && shift
case "\$1" in --preserve-env=*) shift;; esac
if [ "\$1" = "-u" ]; then shift 2; [ "\$1" = "--" ] && shift; exec "\$@"; fi
exit 1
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

[profile corp-rw]
sso_session = ops
sso_account_id = 111111111111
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

printf '%s' 'default: ask
rules:
  - match: "touch *"
    action: ask
  - match: "sleep *"
    action: ask
  - match: "echo *"
    action: ask
  - match: "uname -s"
    action: allow
aws_profiles:
  corp-rw: ask
' > "$ROOT/broker/policy.yaml"

cat > "$ROOT/pane.py" <<'EOF'
import json, os, socket, sys, time
mode, path = sys.argv[1], sys.argv[2]
arg = json.loads(sys.argv[3]) if len(sys.argv) > 3 else {}
s = socket.socket(socket.AF_UNIX)
s.settimeout(30)
s.connect(path)
f = s.makefile("r")
send = lambda o: s.sendall((json.dumps(o) + "\n").encode())
if mode == "rpc":
    send({**arg, "ref": 1})
    for line in f:
        m = json.loads(line)
        if m.get("ref") == 1:
            print(json.dumps(m))
            break
elif mode == "subscribe":
    ready, stop = arg.pop("ready"), arg.pop("stop")
    send({"type": "queue.subscribe", "ref": 1})
    s.settimeout(0.3)
    frames = []
    buf = ""
    while not os.path.exists(stop):
        try:
            chunk = s.recv(65536).decode()
        except socket.timeout:
            continue
        if not chunk:
            break
        buf += chunk
        while "\n" in buf:
            line, buf = buf.split("\n", 1)
            frames.append(json.loads(line))
        if frames and not os.path.exists(ready):
            open(ready, "w").close()
    print(json.dumps(frames))
EOF

start_broker() {
  rm -f "$SOCK" "$APPROVE"
  BROKER_SOCKET="$SOCK" POLICY_PATH="$ROOT/broker/policy.yaml" GRANTS_PATH="$ROOT/broker/grants.json" AUDIT_PATH="$AUDIT" \
    QUEUE_PATH="$ROOT/run/queue.jsonl" APPROVE_SOCKET="$APPROVE" BROKER_ENV_FILE="$ROOT/none.env" \
    PATH="$ROOT/bin:$PATH" BROKER_SUDO_WRAPPER="$PWD/host/broker-sudo-exec" WRITE_ALLOW_ROOTS="$OUT" APPROVAL_TIMEOUT_MS=8000 \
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
post_status() { curl -s -o "$ROOT/body.out" -w '%{http_code}' --max-time 30 --unix-socket "$SOCK" http://localhost/exec -H 'content-type: application/json' -d "$1"; }
post() { curl -s --max-time 30 --unix-socket "$SOCK" http://localhost/exec -H 'content-type: application/json' -d "$1"; }
rpc() { python3 "$ROOT/pane.py" rpc "$APPROVE" "$1"; }
jf() { python3 -c 'import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))' "$1"; }
exists() { [ -e "$1" ] && echo 1 || echo 0; }
allow_lines() { grep -c "\"decision\":\"allow\".*Queued #$1," "$AUDIT" 2>/dev/null | head -1; }
listed() { rpc '{"type":"queue.list"}' | jf "sorted(i['id'] for i in d['items'])"; }
item() { rpc '{"type":"queue.list"}' | python3 -c 'import json,sys; d=json.load(sys.stdin); i=next(x for x in d["items"] if x["id"] == int(sys.argv[1])); print(eval(sys.argv[2]))' "$1" "$2"; }
queue_exec() { post "{\"command\":\"$1\",\"args\":$2,\"autonomous\":true,\"reason\":\"e2e $1\"}" | jf "d['requestId']"; }
mode() { rpc "{\"type\":\"mode.set\",\"mode\":\"$1\"}" | jf "d['ok']"; }

t "E0: approve.sock is mode 0600" "$(file_mode "$APPROVE")" 600
t "E1: the queue starts empty" "$(listed)" "[]"

EX=$(queue_exec touch "[\"$OUT/ran1\"]")
WR=$(post "{\"writeFile\":{\"path\":\"$OUT/w1.txt\",\"content\":\"line1\\nline2\\n\"},\"autonomous\":true,\"reason\":\"e2e write\"}" | jf "d['requestId']")
t "Q1: control - an autonomous exec and write queued and nothing ran" "$(exists "$OUT/ran1")$(exists "$OUT/w1.txt")" 00
t "Q2 (a): both show up in queue.list" "$(listed)" "[$EX, $WR]"
t "Q3 (a): the exec item carries its command, args and reason" "$(item "$EX" "i['command']+' '+' '.join(i['args'])+' '+i['reason']")" "touch $OUT/ran1 e2e touch"
t "Q4 (a): the write item carries its path and full content" "$(item "$WR" "i['writeFile']['path']+'|'+repr(i['writeFile']['content'])")" "$OUT/w1.txt|'line1\\nline2\\n'"

AWSID=$(post '{"command":"echo","args":["aws"],"awsProfile":"corp-rw","autonomous":true}' | jf "d['requestId']")
t "Q6: a queued exec carries its AWS profile" "$(item "$AWSID" "i['awsProfile']")" corp-rw

rm -f "$ROOT/ready" "$ROOT/stop"
python3 "$ROOT/pane.py" subscribe "$APPROVE" "{\"ready\":\"$ROOT/ready\",\"stop\":\"$ROOT/stop\"}" > "$ROOT/sub.out" &
SUB=$!
for _ in $(seq 1 40); do [ -f "$ROOT/ready" ] && break; sleep 0.25; done
D1=$(queue_exec touch "[\"$OUT/denied1\"]")
D2=$(rpc "{\"type\":\"queue.deny\",\"id\":$D1}")
t "C1 (c): queue.deny succeeds" "$(echo "$D2" | jf "d['ok']")" True
t "C2 (c): the denied item is gone from the list" "$(listed | grep -c "$D1")" 0
sleep 1
t "C3 (c): and the denied command never ran" "$(exists "$OUT/denied1")" 0

R=$(rpc "{\"type\":\"queue.approve\",\"id\":$EX}")
t "B1 (b): queue.approve of the exec succeeds" "$(echo "$R" | jf "d['ok']")" True
t "B2 (b): the command ran" "$(exists "$OUT/ran1")" 1
t "B3 (b): and was audited as a queued approval" "$(allow_lines "$EX")" 1
R=$(rpc "{\"type\":\"queue.approve\",\"id\":$WR}")
t "B4 (b): queue.approve of the write succeeds" "$(echo "$R" | jf "d['ok']")" True
t "B5 (b): the file landed with the queued content" "$(cat "$OUT/w1.txt")" "line1
line2"
R=$(rpc "{\"type\":\"queue.approve\",\"id\":$AWSID}")
t "B6 (b): an AWS-profile item replays with its profile" "$(echo "$R" | jf "d['ok']")$(grep -c "\"decision\":\"allow\".*Queued #$AWSID,.*corp-rw\|\"awsProfile\":\"corp-rw\".*Queued #$AWSID," "$AUDIT")" "True1"
touch "$ROOT/stop"; wait "$SUB"
t "P1 (d): the subscriber got an initial snapshot, then a push on add" "$(jf "[f.get('type') for f in d][:3]" < "$ROOT/sub.out")" "['queue.result', 'queue', 'queue']"
t "P2 (d): the add push lists the new item" "$(jf "d[1]['items'][-1]['id'] == $D1" < "$ROOT/sub.out")" True
t "P3 (d): the deny pushed a list without it" "$(jf "all(i['id'] != $D1 for i in d[2]['items'])" < "$ROOT/sub.out")" True
t "P4 (d): exactly five pushes: one add, one deny, three approves" "$(jf "sum(1 for f in d if f.get('type') == 'queue')" < "$ROOT/sub.out")" 5

R=$(rpc "{\"type\":\"queue.approve\",\"id\":$EX}")
t "X1 (e): approving an id that was already approved errors" "$(echo "$R" | jf "d['ok']")$(echo "$R" | jf "d['error']")" "Falsequeued item not found"
t "X2 (e): and did not replay again" "$(allow_lines "$EX")" 1
R=$(rpc '{"type":"queue.approve","id":987654}')
t "X3 (e): an unknown id errors on approve" "$(echo "$R" | jf "d['ok']")" False
R=$(rpc '{"type":"queue.deny","id":987654}')
t "X4 (e): an unknown id errors on deny" "$(echo "$R" | jf "d['ok']")" False
R=$(rpc '{"type":"queue.approve","id":"1"}')
t "X5 (e): a non-numeric id errors" "$(echo "$R" | jf "d['ok']")" False

SL=$(queue_exec sleep '["1"]')
rpc "{\"type\":\"queue.approve\",\"id\":$SL}" > "$ROOT/race1.out" & R1=$!
rpc "{\"type\":\"queue.approve\",\"id\":$SL}" > "$ROOT/race2.out" & R2=$!
wait "$R1" "$R2"
t "X6 (e): two overlapping approves of one id: exactly one succeeds" "$(cat "$ROOT"/race1.out "$ROOT"/race2.out | grep -c '"ok": true')" 1
t "X7 (e): and the command was replayed exactly once" "$(allow_lines "$SL")" 1

RC=$(queue_exec sleep '["3"]')
rpc "{\"type\":\"queue.approve\",\"id\":$RC}" > "$ROOT/race3.out" & R3=$!
sleep 1
RD=$(rpc "{\"type\":\"queue.deny\",\"id\":$RC}")
wait "$R3"
t "R1: a deny while that id is being approved is refused as being approved" "$(echo "$RD" | jf "str(d['ok'])+d['error']")" "Falsequeued item is being approved"
t "R2: the approve still won, exactly once" "$(jf "d['ok']" < "$ROOT/race3.out")$(allow_lines "$RC")" True1
t "R3: and the item is gone afterwards" "$(listed | grep -c "$RC")" 0

LK=$(queue_exec touch "[\"$OUT/lockdown1\"]")
LD=$(queue_exec touch "[\"$OUT/lockdown2\"]")
t "L0 (f): control - lockdown engaged" "$(mode lockdown)" True
R=$(rpc "{\"type\":\"queue.approve\",\"id\":$LK}")
t "L1 (f): approve in lockdown is refused with 403" "$(echo "$R" | jf "str(d['ok'])+str(d['status'])")" "False403"
t "L2 (f): the item stays queued and the command did not run" "$(listed | grep -c "$LK")$(exists "$OUT/lockdown1")" 10
t "L3 (f): lockdown refusal was not audited as a run" "$(allow_lines "$LK")" 0
R=$(rpc "{\"type\":\"queue.deny\",\"id\":$LD}")
t "L4 (f): deny still works in lockdown" "$(echo "$R" | jf "d['ok']")" True
t "L5 (f): control - back to normal" "$(mode normal)" True
R=$(rpc "{\"type\":\"queue.approve\",\"id\":$LK}")
t "L6 (f): control - the same approve now runs" "$(echo "$R" | jf "d['ok']")$(exists "$OUT/lockdown1")" "True1"

G=$(queue_exec touch "[\"$OUT/agent1\"]")
C=$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 --unix-socket "$SOCK" -X POST http://localhost/exec -H 'content-type: application/json' -d "{\"type\":\"queue.approve\",\"id\":$G}")
t "S1: queue.approve sent to exec.sock replays nothing" "$([ "$C" != 200 ] && echo 1 || echo 0)$(exists "$OUT/agent1")$(listed | grep -c "$G")" 101
for path in "/queue" "/queue/$G/approve"; do
  curl -s -o /dev/null --max-time 10 --unix-socket "$SOCK" -X POST "http://localhost$path" -H 'content-type: application/json' -d "{\"id\":$G}"
done
t "S2: no exec.sock route approves a queued item" "$(exists "$OUT/agent1")$(listed | grep -c "$G")" 01
for shape in "/exec|{\"type\":\"queue.deny\",\"id\":$G}" "/exec|{\"type\":\"queue.deny-batch\",\"ids\":[$G]}" "/queue/deny-batch|{\"ids\":[$G]}" "/api/queue/deny-batch|{\"ids\":[$G]}" "/queue/deny|{\"id\":$G}" "/queue/$G/deny|{}"; do
  curl -s -o /dev/null --max-time 10 --unix-socket "$SOCK" -X POST "http://localhost${shape%%|*}" -H 'content-type: application/json' -d "${shape#*|}"
done
t "S3: no exec.sock route or message denies, or batch-denies, a queued item" "$(exists "$OUT/agent1")$(listed | grep -c "$G")" 01

CLIENT="$PWD/client/broker-run"
queue_cli() { BROKER_SOCKET="$SOCK" "$CLIENT" --queue "$@" 2>/dev/null; }
qcount() { rpc '{"type":"queue.list"}' | jf "len(d['items'])"; }

BEFORE=$(qcount)
KID=$(queue_cli --reason "e2e client" -- touch "$OUT/cli1"); KRC=$?
t "K1: broker-run --queue prints the queued id and exits 0" "$KRC$(echo "$KID" | grep -Ec '^[0-9]+$')" "01"
t "K2: that id is the one queue.list shows, with the reason, and nothing ran" "$(item "$KID" "i['reason']+' '+i['command']")$(exists "$OUT/cli1")" "e2e client touch0"
KID2=$(queue_cli --reason "second try" -- touch "$OUT/cli1")
t "K3: the same command again prints the same id" "$KID2" "$KID"
t "K4: and the queue holds it once" "$(qcount)" "$((BEFORE + 1))"
t "K5: the duplicate is audited against the first id" "$(grep -c "\"decision\":\"queue-duplicate\".*already queued as #$KID\"" "$AUDIT" | head -1)" 1
KID3=$(queue_cli -- touch "$OUT/cli2")
t "K6: a different argv is a new item" "$([ "$KID3" != "$KID" ] && echo new)$(qcount)" "new$((BEFORE + 2))"
UN=$(queue_cli -- uname -s); URC=$?
t "K7: a command policy allows runs outright under --queue and queues nothing" "$URC $UN $(qcount)" "0 $(uname -s) $((BEFORE + 2))"
rpc "{\"type\":\"queue.approve\",\"id\":$KID}" > /dev/null
t "K8: approving the client-queued item runs it" "$(exists "$OUT/cli1")$(allow_lines "$KID")" 11
rpc "{\"type\":\"queue.deny\",\"id\":$KID3}" > /dev/null
t "K9: denying the other drops it unrun" "$(exists "$OUT/cli2")$(listed | grep -c "$KID3")" 00
t "K10: --queue --sudo is refused client-side" "$(BROKER_SOCKET="$SOCK" "$CLIENT" --queue --sudo -- id >/dev/null 2>&1; echo $?)" 2

stop_broker
python3 - "$ROOT/run/queue.jsonl" <<'PY'
import json, sys
rows = [json.loads(l) for l in open(sys.argv[1]) if l.strip()]
for r in rows:
    r["queuedAt"] = "2026-01-01T00:00:00.000Z"
open(sys.argv[1], "w").write("".join(json.dumps(r) + "\n" for r in rows))
PY
STALE=$(grep -c . "$ROOT/run/queue.jsonl")
export QUEUE_TTL_MS=3000
start_broker
t "X0: control - items queued before the restart were left in the file" "$([ "$STALE" -gt 0 ] && echo 1 || echo 0)" 1
t "X1: they aged out while the broker was down: gone from the list and never run" "$(qcount)$(exists "$OUT/agent1")" 00
t "X2: the aged-out item was audited as expired" "$(grep -c "\"requestId\":$G,.*\"decision\":\"queue-expired\"" "$AUDIT" | head -1)" 1
rm -f "$ROOT/ready" "$ROOT/stop"
python3 "$ROOT/pane.py" subscribe "$APPROVE" "{\"ready\":\"$ROOT/ready\",\"stop\":\"$ROOT/stop\"}" > "$ROOT/sub2.out" &
SUB2=$!
for _ in $(seq 1 40); do [ -f "$ROOT/ready" ] && break; sleep 0.25; done
XID=$(queue_cli -- touch "$OUT/expiring1")
for _ in $(seq 1 80); do grep -q "\"requestId\":$XID,.*\"decision\":\"queue-expired\"" "$AUDIT" && break; sleep 0.25; done
touch "$ROOT/stop"; wait "$SUB2"
t "X3: the sweep audited it as expired with nobody asking for the list" "$(grep -c "\"requestId\":$XID,.*\"decision\":\"queue-expired\"" "$AUDIT" | head -1)" 1
t "X4: the subscriber was pushed the item and then a list without it" "$(jf "(lambda q: any(i['id'] == $XID for i in q[0]['items']) and all(i['id'] != $XID for i in q[-1]['items']))([f for f in d if f.get('type') == 'queue'])" < "$ROOT/sub2.out")" True
R=$(rpc "{\"type\":\"queue.approve\",\"id\":$XID}")
t "X5: approving the expired item is refused as not found" "$(echo "$R" | jf "d['ok']")$(echo "$R" | jf "d['error']")" "Falsequeued item not found"
t "X6: the expired command never ran and has no run audit line" "$(exists "$OUT/expiring1")$(allow_lines "$XID")" 00

stop_broker
unset QUEUE_TTL_MS
: > "$ROOT/run/queue.jsonl"
start_broker
FIRST=""
LAST=0
for i in $(seq 1 25); do
  LAST=$(post_status "{\"command\":\"touch\",\"args\":[\"$OUT/cap$i\"],\"autonomous\":true}")
  [ -n "$FIRST" ] || FIRST=$(jf "d['requestId']" < "$ROOT/body.out")
done
t "Y1: 25 distinct autonomous requests are all queued" "$LAST$(qcount)" "20225"
t "Y2: the 26th is refused with 429" "$(post_status "{\"command\":\"touch\",\"args\":[\"$OUT/cap26\"],\"autonomous\":true}")$(qcount)" "42925"
t "Y3: the refusal is audited" "$(grep -c '"decision":"deny".*approval queue full' "$AUDIT" | head -1)" 1
t "Y4: a duplicate of a pending item is still answered at the cap" "$(post_status "{\"command\":\"touch\",\"args\":[\"$OUT/cap1\"],\"autonomous\":true}")$(jf "d['requestId'] == $FIRST" < "$ROOT/body.out")" "202True"

stop_broker
sleep 0.5
LEFT=$(/bin/ps -eo pid,args | grep -F "$ROOT" | grep -vc grep)
t "O1: no broker process from this run is left behind" "$LEFT" 0

EXPECTED=62
echo
echo "$n assertions executed (expected $EXPECTED), $failed failed"
[ "$n" = "$EXPECTED" ] || { echo "HARNESS DEFECT: assertion count mismatch"; exit 2; }
[ "$failed" = "0" ] || exit 1
