#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
BASE=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
[ -w "$BASE" ] || BASE=$(cd "${TMPDIR:-/tmp}" && pwd -P)
ROOT=$(mktemp -d "$BASE/ae.XXXXXX")
. test/fixtures/host_isolation.sh
. test/fixtures/broker_impl.sh
broker_cmd || exit 2
setup_host_isolation "$ROOT"
stop_broker() { killgrp "${BROKER_PID:-}"; BROKER_PID=""; }
trap 'stop_broker; killgrp "${SUB_PID:-}"; [ -n "${KEEP:-}" ] && echo "kept: $ROOT" || rm -rf "$ROOT"' EXIT

mkdir -p "$ROOT/broker" "$ROOT/run"
SOCK="$ROOT/run/exec.sock"
APPROVE="$ROOT/run/approve.sock"
AUDIT="$ROOT/run/audit.jsonl"
printf 'default: ask\nrules: []\n' > "$ROOT/broker/policy.yaml"

cat > "$ROOT/pane.py" <<'PY'
import json, os, socket, sys

mode, path = sys.argv[1], sys.argv[2]
arg = json.loads(sys.argv[3]) if len(sys.argv) > 3 else {}
s = socket.socket(socket.AF_UNIX)
s.settimeout(30)
s.connect(path)
send = lambda o: s.sendall((json.dumps(o) + "\n").encode())
if mode == "rpc":
    send({**arg, "ref": 1})
    for line in s.makefile("r"):
        m = json.loads(line)
        if m.get("ref") == 1:
            print(json.dumps(m))
            break
elif mode == "subscribe":
    ready, stop = arg["ready"], arg["stop"]
    send({"type": "alerts.subscribe", "ref": 1})
    s.settimeout(0.3)
    frames, buf = [], ""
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
PY

start_broker() {
  rm -f "$SOCK" "$APPROVE"
  BROKER_SOCKET="$SOCK" POLICY_PATH="$ROOT/broker/policy.yaml" GRANTS_PATH="$ROOT/broker/grants.json" AUDIT_PATH="$AUDIT" \
    QUEUE_PATH="$ROOT/run/queue.jsonl" APPROVE_SOCKET="$APPROVE" BROKER_ENV_FILE="$ROOT/none.env" \
    setsid "${BROKER_CMD[@]}" >> "$ROOT/broker.log" 2>&1 &
  BROKER_PID=$!
  for _ in $(seq 1 80); do [ -S "$SOCK" ] && [ "$(file_mode "$APPROVE" 2>/dev/null)" = 600 ] && return 0; sleep 0.25; done
  echo "FAIL: broker never opened its sockets"; cat "$ROOT/broker.log"; exit 2
}
start_broker

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }
t() { if [ "$2" = "$3" ]; then ok "$1" 1; else ok "$1" 0 "got '$2' want '$3'"; fi; }
notify() { curl -s --max-time 30 -w '\n%{http_code}' --unix-socket "$SOCK" http://localhost/notify -H 'content-type: application/json' -d "$1"; }
body_of() { printf '%s' "$1" | sed '$d'; }
code_of() { printf '%s' "$1" | tail -1; }
rpc() { python3 "$ROOT/pane.py" rpc "$APPROVE" "$1"; }
jf() { python3 -c 'import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))' "$1"; }
listed() { rpc '{"type":"alerts.list"}' | jf "$1"; }

t "A0: the broker started clean: no error or FATAL line in its log" "$(grep -ci 'error\|fatal' "$ROOT/broker.log" | head -1)" 0

BRIEF='**Briefing** from the agent: 3 PRs open'
R=$(notify "{\"text\":\"$BRIEF\"}")
t "A1: /notify answers 200 with no chat bot configured" "$(code_of "$R")" 200
ID1=$(body_of "$R" | jf "d['id']")
t "A1b: with nobody subscribed the answer says stored, not delivered, and echoes the text length" "$(body_of "$R" | jf "(d['stored'], d['delivered'], d['chars'])")" "(True, False, ${#BRIEF})"
t "A2: alerts.list returns the entry with its exact text, unread" "$(listed "[(i['text'], i['read']) for i in d['items'] if i['id'] == '$ID1']")" "[('**Briefing** from the agent: 3 PRs open', False)]"
t "A2b: and carries a timestamp and a caller label with a status but no pid" "$(listed "[(bool(i['at']), sorted(i['peer'])) for i in d['items'] if i['id'] == '$ID1'][0][0]")" True
t "A2c: the caller label has no pid, starttime or boot id" "$(listed "any(k in i['peer'] for i in d['items'] for k in ('pid','starttime','bootId','claims'))")" False
t "A2d: the list reply says ok and has an empty device code list" "$(rpc '{"type":"alerts.list"}' | jf "(d['ok'], d['deviceCodes'])")" "(True, [])"

ID2=$(body_of "$(notify '{"text":"second"}')" | jf "d['id']")
t "A3: a generated id is ten hex characters" "$(echo "$ID2" | grep -cE '^[0-9a-f]{10}$')" 1
ID4=$(body_of "$(notify '{"text":"third","id":"mine"}')" | jf "d['id']")
t "A3b: a caller-supplied id is not used" "$([ "$ID4" != mine ] && echo 1 || echo 0)" 1
R=$(notify '{"nothing":1}')
t "A4b: a missing text is a 400" "$(code_of "$R")" 400
t "A4c: it was not stored" "$(listed "len(d['items'])")" 3

rm -f "$ROOT/ready" "$ROOT/stop"
python3 "$ROOT/pane.py" subscribe "$APPROVE" "{\"ready\":\"$ROOT/ready\",\"stop\":\"$ROOT/stop\"}" > "$ROOT/sub.out" &
SUB_PID=$!
for _ in $(seq 1 40); do [ -f "$ROOT/ready" ] && break; sleep 0.25; done
R3=$(notify '{"text":"pushed while subscribed"}')
ID3=$(body_of "$R3" | jf "d['id']")
t "C0: with a subscriber attached the answer says delivered" "$(body_of "$R3" | jf "d['delivered']")" True
D=$(rpc "{\"type\":\"alerts.dismiss\",\"id\":\"$ID1\"}")
t "C1: alerts.dismiss on a listed id succeeds" "$(echo "$D" | jf "(d['ok'], d['id'])")" "(True, '$ID1')"
t "C1b: the entry stays listed and reads as read" "$(listed "[i['read'] for i in d['items'] if i['id'] == '$ID1']")" "[True]"
t "C1c: dismissing an unknown id fails with a reason" "$(rpc '{"type":"alerts.dismiss","id":"nope"}' | jf "(d['ok'], d['error'])")" "(False, 'alert not found')"
t "C1d: a non-string id is refused" "$(rpc '{"type":"alerts.dismiss","id":5}' | jf "d['ok']")" False
t "C1e: an unknown alerts op is refused" "$(rpc '{"type":"alerts.delete","id":"x"}' | jf "d['ok']")" False
sleep 0.5
touch "$ROOT/stop"
wait "$SUB_PID" 2>/dev/null; SUB_PID=""
FRAMES=$(cat "$ROOT/sub.out")
t "C2: the subscriber got the full list first" "$(echo "$FRAMES" | jf "(d[0]['type'], d[0]['op'], len(d[0]['items']))")" "('alerts.result', 'subscribe', 3)"
t "C3: it was pushed the whole list when an alert arrived" "$(echo "$FRAMES" | jf "[len(f['items']) for f in d if f['type'] == 'alerts']")" "[4, 4]"
t "C3b: the second push is the dismiss, with the entry read" "$(echo "$FRAMES" | jf "[i['read'] for i in [f for f in d if f['type'] == 'alerts'][-1]['items'] if i['id'] == '$ID1']")" "[True]"
t "C3c: the pushed alert is the new one" "$(echo "$FRAMES" | jf "[f for f in d if f['type'] == 'alerts'][0]['items'][-1]['id'] == '$ID3'")" True

t "X1: exec.sock has no route that lists alerts" "$(curl -s -o /dev/null -w '%{http_code}' --unix-socket "$SOCK" http://localhost/alerts)" 404
t "X2: exec.sock has no route that dismisses alerts" "$(curl -s -o /dev/null -w '%{http_code}' --unix-socket "$SOCK" -X POST http://localhost/alerts/dismiss -d '{}')" 404
t "X3: the audit records stores but never the alert text" "$(grep -c 'alert .* stored' "$AUDIT" | head -1)$(grep -c 'pushed while subscribed' "$AUDIT" | head -1)" 40

stop_broker
sleep 0.5
start_broker
t "P1: after a broker restart the alerts are all still there" "$(listed "sorted(i['id'] for i in d['items']) == sorted(['$ID1', '$ID2', '$ID3', '$ID4'])")" True
t "P2: and the read mark survived" "$(listed "[i['read'] for i in d['items'] if i['id'] == '$ID1']")" "[True]"
t "P3: the store file is 0600" "$(file_mode "$ROOT/run/alerts.jsonl")" 600

OUT=$(BROKER_SOCKET="$SOCK" ./client/broker-run --notify "via broker-run, nobody watching" 2>&1)
t "B1: broker-run says stored, not that the operator was notified, when broker-web is not connected" "$([ "$(echo "$OUT" | grep -c 'notified the operator')" = 0 ] && [ "$(echo "$OUT" | grep -c 'stored.*broker-web is not connected')" = 1 ] && echo 1 || echo 0)" 1
rm -f "$ROOT/ready" "$ROOT/stop"
python3 "$ROOT/pane.py" subscribe "$APPROVE" "{\"ready\":\"$ROOT/ready\",\"stop\":\"$ROOT/stop\"}" > "$ROOT/sub2.out" &
SUB_PID=$!
for _ in $(seq 1 40); do [ -f "$ROOT/ready" ] && break; sleep 0.25; done
OUT=$(BROKER_SOCKET="$SOCK" ./client/broker-run --notify "via broker-run, watched" 2>&1)
t "B2: broker-run says the operator was notified when broker-web is subscribed" "$(echo "$OUT" | grep -c 'notified the operator')" 1
touch "$ROOT/stop"
wait "$SUB_PID" 2>/dev/null; SUB_PID=""

PRE=$(listed "len(d['items'])")
SEEN429=0; OK200=0
for i in $(seq 1 30); do
  CODE=$(code_of "$(notify "{\"text\":\"flood $i\"}")")
  [ "$CODE" = 200 ] && OK200=$((OK200+1))
  [ "$CODE" = 429 ] && SEEN429=$((SEEN429+1))
done
t "R1: one caller is cut off with 429 after its allowance" "$([ "$SEEN429" -gt 0 ] && [ "$OK200" -gt 0 ] && echo 1 || echo 0)" 1
t "R1b: the cut-off is audited as a denial" "$(grep -c '"decision":"deny".*notify rate limit' "$AUDIT" | head -1 | awk '{print ($1 > 0)}')" 1
t "R1c: the flood did not push the store past what was accepted" "$(listed "len(d['items'])")" "$((PRE + OK200))"

stop_broker
sleep 0.5
LEFT=$(/bin/ps -eo pid,args | grep -F "$ROOT" | grep -vc grep)
t "O1: no broker process from this run is left behind" "$LEFT" 0

EXPECTED=33
echo
echo "$n assertions executed (expected $EXPECTED), $failed failed"
[ "$n" = "$EXPECTED" ] || { echo "HARNESS DEFECT: assertion count mismatch"; exit 2; }
[ "$failed" = "0" ] || exit 1
