#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2

PEER=${BROKER_TEST_PEER_USER:-}
if [ -z "$PEER" ]; then
  echo "SETUP: set BROKER_TEST_PEER_USER to a second local user reachable by sudo -n -u" >&2
  exit 2
fi
if ! sudo -n -u "$PEER" true 2>/dev/null; then
  echo "SETUP: sudo -n -u $PEER failed; BROKER_TEST_PEER_USER must be a second local user reachable without a password" >&2
  exit 2
fi
if [ "$(id -u "$PEER")" = "$(id -u)" ]; then
  echo "SETUP: BROKER_TEST_PEER_USER must be a different real user than $(id -un)" >&2
  exit 2
fi

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }

OUT=$(cd web && CGO_ENABLED=0 go test -count=1 -v -run 'TestPeerCheckReportsASecondLocalUsersUID$' . 2>&1)
RC=$?
echo "$OUT" | tail -8
[ "$RC" = 0 ] && ok "P1: the go test with the second local user exits 0" 1 || ok "P1: the go test with the second local user exits 0" 0 "rc=$RC"
if [ "$(echo "$OUT" | grep -c '^--- PASS: TestPeerCheckReportsASecondLocalUsersUID')" = 1 ]; then ok "P2: the test ran and passed, it was not skipped" 1; else ok "P2: the test ran and passed, it was not skipped" 0 "$(echo "$OUT" | grep -E '^(---|ok|FAIL)')"; fi

EXPECTED=2
echo
echo "$n assertions executed (expected $EXPECTED), $failed failed"
[ "$n" = "$EXPECTED" ] || { echo "HARNESS DEFECT: assertion count mismatch"; exit 2; }
[ "$failed" = "0" ] || exit 1
