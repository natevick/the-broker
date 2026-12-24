#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
. test/fixtures/host_isolation.sh
. test/fixtures/broker_impl.sh
broker_cmd || exit 2
ROOT=$(mktemp -d)
trap 'killgrp "${BROKER_PID:-}" "${PANE_PID:-}"; [ -n "${KEEP:-}" ] && echo "kept: $ROOT" || rm -rf "$ROOT"' EXIT

WRAPPER="$PWD/host/broker-sudo-exec"
CALLS="$ROOT/calls.log"
mkdir -p "$ROOT/bin" "$ROOT/broker" "$ROOT/run"
: > "$CALLS"

cat > "$ROOT/bin/sudo" <<EOF
#!/bin/sh
echo "SUDO \$*" >> "$CALLS"
[ "\$1" = "-n" ] && shift
[ "\$1" = "--" ] && shift
if [ "\$2" = "--check" ]; then exec /usr/bin/python3 -I "\$@"; fi
shift 2
echo "RAN-AS-ROOT \$*"
EOF
chmod +x "$ROOT/bin/sudo"

cat > "$ROOT/broker/policy.yaml" <<'EOF'
default: ask
rules:
  - match: "rm -rf *"
    action: deny
  - match: "id *"
    action: allow
EOF

cat > "$ROOT/pane.py" <<'EOF'
import json, socket, sys
root, calls = sys.argv[1], sys.argv[2]
s = socket.socket(socket.AF_UNIX)
s.connect(root + "/run/approve.sock")
open(root + "/pane-ready", "w").close()
for line in s.makefile("r"):
    m = json.loads(line)
    if m.get("type") != "add":
        continue
    with open(calls, "a") as o:
        o.write("PANE-ADD root=%s %s\n" % (m.get("root"), m["action"]))
    d = open(root + "/pane-decision").read().strip()
    s.sendall((json.dumps({"id": m["requestId"], "decision": d}) + "\n").encode())
EOF

SOCK="$ROOT/run/exec.sock"
PATH="$ROOT/bin:$PATH" BROKER_SOCKET="$SOCK" POLICY_PATH="$ROOT/broker/policy.yaml" AUDIT_PATH="$ROOT/run/audit.jsonl" \
  QUEUE_PATH="$ROOT/run/queue.jsonl" APPROVE_SOCKET="$ROOT/run/approve.sock" BROKER_ENV_FILE="$ROOT/none.env" \
  BROKER_SUDO_WRAPPER="$WRAPPER" APPROVAL_TIMEOUT_MS=8000 \
  setsid "${BROKER_CMD[@]}" > "$ROOT/broker.log" 2>&1 &
BROKER_PID=$!
for _ in $(seq 1 60); do [ -S "$SOCK" ] && [ -S "$ROOT/run/approve.sock" ] && break; sleep 0.25; done
if [ ! -S "$SOCK" ]; then echo "FAIL: broker never opened its socket"; cat "$ROOT/broker.log"; exit 2; fi

echo approve > "$ROOT/pane-decision"
python3 "$ROOT/pane.py" "$ROOT" "$CALLS" &
PANE_PID=$!
for _ in $(seq 1 40); do [ -f "$ROOT/pane-ready" ] && break; sleep 0.25; done

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }
post() { curl -s --max-time 30 --unix-socket "$SOCK" http://localhost/exec -H 'content-type: application/json' -d "$1"; }
count() { grep -c -- "$1" "$CALLS"; }
mark() { BEFORE_SUDO=$(count '^SUDO'); BEFORE_ADD=$(count '^PANE-ADD'); BEFORE_RUN=$(grep -c -- "broker-sudo-exec -- " "$CALLS"); }
sudo_calls() { echo $(( $(count '^SUDO') - BEFORE_SUDO )); }
adds() { echo $(( $(count '^PANE-ADD') - BEFORE_ADD )); }
runs() { echo $(( $(grep -c -- "broker-sudo-exec -- " "$CALLS") - BEFORE_RUN )); }
has() { case "$1" in *"$2"*) echo 1;; *) echo 0;; esac; }

mark
R=$(post '{"sudo":true,"command":"id","args":["-u"],"reason":"e2e"}')
ok "S1: approved root command runs" "$(has "$R" 'RAN-AS-ROOT /usr/bin/id -u')" "$R"
ok "S1b: a policy-allowed command still waited for a human" "$([ "$(adds)" = 1 ] && echo 1 || echo 0)" "adds=$(adds)"
ORDER=$(grep -E '^(SUDO|PANE-ADD)' "$CALLS" | tail -3 | cut -d' ' -f1 | tr '\n' ' ')
ok "S1c: order was check, approval, exec" "$([ "$ORDER" = "SUDO PANE-ADD SUDO " ] && echo 1 || echo 0)" "$ORDER"
ok "S1d: the approval showed ROOT and the resolved argv" "$(has "$(grep '^PANE-ADD' "$CALLS" | tail -1)" 'root=True ROOT ["/usr/bin/id","-u"]')" "$(tail -3 "$CALLS")"

echo deny > "$ROOT/pane-decision"; mark
R=$(post '{"sudo":true,"command":"id","args":["-u"]}')
ok "S2: denied root command does not run" "$([ "$(has "$R" 'Denied by the operator')" = 1 ] && [ "$(runs)" = 0 ] && echo 1 || echo 0)" "$R runs=$(runs)"

echo always > "$ROOT/pane-decision"; mark
R=$(post '{"sudo":true,"command":"id","args":["-u"]}')
ok "S3: Allow Always on a root request is a denial" "$([ "$(has "$R" 'Denied by the operator')" = 1 ] && [ "$(runs)" = 0 ] && echo 1 || echo 0)" "$R runs=$(runs)"
P=$(curl -s --max-time 10 --unix-socket "$SOCK" http://localhost/policy)
ok "S3b: no allow rule was planted" "$(has "$P" '"runtimeRules":[]')" "$P"

echo approve > "$ROOT/pane-decision"
for spec in 'bash|["-c","id"]' 'cat|["/etc/sudoers"]'; do
  mark
  R=$(post "{\"sudo\":true,\"command\":\"${spec%%|*}\",\"args\":${spec#*|}}")
  ok "S4: wrapper refuses ${spec%%|*} before anyone is asked" "$([ "$(has "$R" 'refused')" = 1 ] && [ "$(adds)" = 0 ] && [ "$(runs)" = 0 ] && echo 1 || echo 0)" "$R adds=$(adds)"
done

mark
R=$(post '{"sudo":true,"command":"id","credentials":["K"],"profile":"p"}')
ok "S5: sudo with credentials is refused" "$([ "$(has "$R" 'cannot be combined')" = 1 ] && [ "$(sudo_calls)" = 0 ] && echo 1 || echo 0)" "$R"

mark
R=$(post '{"sudo":true,"command":"id","args":["-u\nReason: routine"]}')
ok "S6: a control character in an arg is refused unseen" "$([ "$(has "$R" 'control characters are not allowed')" = 1 ] && [ "$(sudo_calls)" = 0 ] && echo 1 || echo 0)" "$R"

mark
R=$(post '{"sudo":true,"command":"id","args":["-u"],"autonomous":true}')
ok "S7: autonomous root requests are refused, not queued" "$([ "$(has "$R" 'never queued')" = 1 ] && [ ! -s "$ROOT/run/queue.jsonl" ] && [ "$(sudo_calls)" = 0 ] && echo 1 || echo 0)" "$R"

mark
R=$(post '{"sudo":true,"command":"rm","args":["-rf","/tmp/x"]}')
ok "S8: the policy deny tier wins" "$([ "$(has "$R" 'denied by policy')" = 1 ] && [ "$(sudo_calls)" = 0 ] && echo 1 || echo 0)" "$R"

mark
RM_PATH=/usr/bin/rm; [ -x "$RM_PATH" ] || RM_PATH=/bin/rm
R=$(post '{"sudo":true,"command":"'"$RM_PATH"'","args":["-rf","/tmp/x"]}')
ok "S8b: the deny tier also catches the resolved path, before anyone is asked" "$([ "$(has "$R" 'denied by policy')" = 1 ] && [ "$(adds)" = 0 ] && [ "$(runs)" = 0 ] && echo 1 || echo 0)" "$R adds=$(adds)"

mark
R=$(post '{"sudo":true,"command":"cp","args":["/srv/agent/x","systemd/system/evil.service"],"cwd":"/etc"}')
ok "S8c: a root request cannot choose its cwd" "$([ "$(has "$R" 'cannot be combined with cwd')" = 1 ] && [ "$(sudo_calls)" = 0 ] && echo 1 || echo 0)" "$R"

killgrp "$PANE_PID"; wait "$PANE_PID" 2>/dev/null; PANE_PID=; sleep 0.5; mark
R=$(post '{"sudo":true,"command":"id","args":["-u"]}')
ok "S9: with no approval channel, nothing runs" "$([ "$(has "$R" 'no approval channel')" = 1 ] && [ "$(sudo_calls)" = 0 ] && echo 1 || echo 0)" "$R"

# S6 is refused at intake (execIntakeError), before the sudo gate, and intake
# refusals are deliberately not audited so raw control bytes never reach the log.
SUDO_LINES=$(grep -c '"sudo":true' "$ROOT/run/audit.jsonl")
ok "S10: every root decision is audited as sudo" "$([ "$SUDO_LINES" = 11 ] && echo 1 || echo 0)" "lines=$SUDO_LINES"
ok "S10b: the approved run is audited with its resolved argv" "$(grep -c 'ROOT \[\\"/usr/bin/id.*"decision":"allow"' "$ROOT/run/audit.jsonl" | grep -qx 1 && echo 1 || echo 0)" "$(grep '"allow"' "$ROOT/run/audit.jsonl")"

EXPECTED=18
echo
echo "$n assertions executed (expected $EXPECTED), $failed failed"
[ "$n" = "$EXPECTED" ] || { echo "HARNESS DEFECT: assertion count mismatch"; exit 2; }
[ "$failed" = "0" ] || exit 1
