#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
. test/fixtures/portable.sh
REPO=$PWD
CHECK=test/fixtures/e2e_process_groups/check.py
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }
verdict() { if python3 -I "$CHECK" "$@" > "$T/out" 2>&1 < /dev/null; then echo 0; else echo 1; fi; }
leaked_in() {
  local dir p
  dir=$(cd "$1" && pwd -P)
  if [ -d /proc/self ]; then
    for p in /proc/[0-9]*; do
      [ "$(readlink "$p/cwd" 2>/dev/null)" = "$dir" ] && echo "${p#/proc/}"
    done
  else
    lsof -a -d cwd -Fpn 2>/dev/null | awk -v dir="$dir" '/^p/ { pid = substr($0, 2) } /^n/ && substr($0, 2) == dir { print pid }'
  fi
}
abort_run() {
  local dir=$1 mode=$2 trapcmd=$3
  mkdir -p "$dir"
  cat > "$dir/script.sh" <<EOF
set -uo pipefail
cd "$REPO"
. test/fixtures/host_isolation.sh
trap '$trapcmd' EXIT
cd "$dir"
setsid bash -c 'sleep 600 & wait' > /dev/null 2>&1 &
BROKER_PID=\$!
sleep 0.3
case "$mode" in
  early) exit 3;;
  unset) echo "\$NEVER_DEFINED";;
esac
EOF
  setsid --wait bash "$dir/script.sh" > /dev/null 2>&1 < /dev/null
  sleep 0.3
  local leaks
  leaks=$(leaked_in "$dir")
  [ -z "$leaks" ] || echo "$leaks" | xargs kill -KILL 2>/dev/null
  echo "$leaks" | grep -c .
}

ok "ratchet: every e2e script starts brokers in their own group and stops them with killgrp" "$([ "$(verdict test/*_e2e_test.sh)" = 0 ] && echo 1 || echo 0)" "$(cat "$T/out")"
ok "ratchet fixture: good.sh passes" "$([ "$(verdict test/fixtures/e2e_process_groups/good.sh)" = 0 ] && echo 1 || echo 0)" "$(cat "$T/out")"
for f in test/fixtures/e2e_process_groups/bad_*.sh; do
  ok "ratchet fixture: $(basename "$f") is refused" "$([ "$(verdict "$f")" = 1 ] && echo 1 || echo 0)"
done

SAFE_TRAP='killgrp "${BROKER_PID:-}" "${PANE_PID:-}" "${TG_PID:-}"; wait 2>/dev/null'
LANDMINE_TRAP='kill "${PANE_PID:-0}" 2>/dev/null; killgrp "${BROKER_PID:-}"'
ok "early exit before PANE_PID is set leaves no broker behind" "$([ "$(abort_run "$T/early" early "$SAFE_TRAP")" = 0 ] && echo 1 || echo 0)"
ok "an unset variable under set -u leaves no broker behind" "$([ "$(abort_run "$T/unset" unset "$SAFE_TRAP")" = 0 ] && echo 1 || echo 0)"
ok "control: the old kill \${PANE_PID:-0} trap does leak on early exit" "$([ "$(abort_run "$T/control" early "$LANDMINE_TRAP")" -ge 1 ] && echo 1 || echo 0)"

expected=18
echo "$n assertions executed (expected $expected), $failed failed"
[ "$failed" = 0 ] && [ "$n" = "$expected" ]
