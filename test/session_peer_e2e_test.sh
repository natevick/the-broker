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
PEER_UID=$(id -u "$PEER") || exit 2
if [ "$PEER_UID" = "$(id -u)" ]; then
  echo "SETUP: BROKER_TEST_PEER_USER must be a different real user than $(id -un)" >&2
  exit 2
fi

WORK=$(mktemp -d /tmp/sessionprobe.XXXXXX) || exit 2
chmod 755 "$WORK"
SERVER_PID=""
trap '[ -n "$SERVER_PID" ] && kill "$SERVER_PID" 2>/dev/null; [ -n "${KEEP:-}" ] && echo "kept: $WORK" || rm -rf "$WORK"' EXIT

CGO_ENABLED=0 go build -o "$WORK/sessionprobe" ./test/sessionprobe || { echo "FAIL: cannot build the session probe"; exit 2; }
cp "$WORK/sessionprobe" "$WORK/claude"
chmod 755 "$WORK/sessionprobe" "$WORK/claude"

OS=$(uname -s)
uuid() { python3 -I -c 'import uuid; print(uuid.uuid4())'; }
UA=$(uuid); UB=$(uuid); UC=$(uuid)
short() { printf '%s' "${1:0:8}"; }
mac() { [ "$OS" = Darwin ]; }

NAMES=(); ARGS=(); CLAIMS=(); WANT=()
scenario() {
  NAMES+=("$1"); CLAIMS+=("$2"); WANT+=("$3")
  shift 3
  ARGS+=("$(printf '%s\x1f' "$@")")
}
UNVERIFIED="unverified||"

scenario "one --session-id verifies with that id" '{}' "verified|$(short "$UA")|" --session-id "$UA"
scenario "the same id claimed is not a claim" "{\"session\":\"$UA\"}" "verified|$(short "$UA")|" --session-id "$UA"
scenario "a claim that differs from a real uuid is a mismatch" "{\"session\":\"$UB\"}" "mismatch|$(short "$UA")|$(short "$UB")" --session-id "$UA"
scenario "a flag hidden in a quoted argument before the real one" '{}' "$(mac && echo "$UNVERIFIED" || echo "verified|$(short "$UB")|")" "note --session-id $UA" --session-id "$UB"
scenario "two --session-id" '{}' "$(mac && echo "$UNVERIFIED" || echo "verified|$(short "$UA")|")" --session-id "$UA" --session-id "$UB"
scenario "two --resume" '{}' "$(mac && echo "$UNVERIFIED" || echo "verified|$(short "$UA")|")" --resume "$UA" --resume "$UB"
scenario "one --resume and one --session-id: --session-id wins" '{}' "verified|$(short "$UB")|" --resume "$UA" --fork-session --session-id "$UB"
scenario "one --resume alone is the id" '{}' "verified|$(short "$UA")|" --resume "$UA"
scenario "no session flag is labeled by pid" "{\"session\":\"$UC\"}" "verified|@PID|$(short "$UC")" --print

COUNT=${#NAMES[@]}
"$WORK/sessionprobe" serve "$WORK/s.sock" "$PEER_UID" "$COUNT" > "$WORK/server.out" 2> "$WORK/server.err" &
SERVER_PID=$!
for _ in $(seq 1 100); do
  grep -q '"event":"ready"' "$WORK/server.out" 2>/dev/null && break
  sleep 0.1
done
grep -q '"event":"ready"' "$WORK/server.out" || { echo "FAIL: the server never listened"; cat "$WORK/server.err"; exit 1; }

for i in $(seq 0 $((COUNT - 1))); do
  printf '%s' "${CLAIMS[$i]}" > "$WORK/claim.json"
  chmod 644 "$WORK/claim.json"
  args=()
  while IFS= read -r -d $'\x1f' arg; do args+=("$arg"); done < <(printf '%s' "${ARGS[$i]}")
  (cd / && exec sudo -n -u "$PEER" "$WORK/claude" "${args[@]}") > "$WORK/client-$i.out" 2> "$WORK/client-$i.err"
  echo $? > "$WORK/client-$i.rc"
done
for _ in $(seq 1 100); do
  grep -q '"event":"done"' "$WORK/server.out" 2>/dev/null && break
  sleep 0.1
done
wait "$SERVER_PID"
SERVER_RC=$?
SERVER_PID=""

{
  for i in $(seq 0 $((COUNT - 1))); do
    printf '%s\t%s\n' "${NAMES[$i]}" "${WANT[$i]}"
  done
} > "$WORK/expect.tsv"

RESULT=$(python3 -I - "$WORK" "$PEER_UID" "$COUNT" "$SERVER_RC" "$OS" <<'PY'
import json, sys

work, peer_uid, count, server_rc, os_name = sys.argv[1], int(sys.argv[2]), int(sys.argv[3]), int(sys.argv[4]), sys.argv[5]
checks = []

def check(name, cond, detail=""):
    checks.append((name, bool(cond), detail))

check("the server finished cleanly", server_rc == 0, f"rc={server_rc}")
events = [json.loads(l) for l in open(f"{work}/server.out") if l.strip()]
resolved = [e for e in events if e["event"] == "resolved"]
check("the server resolved every connection", len(resolved) == count, f"{len(resolved)} of {count}")
expect = [line.rstrip("\n").split("\t") for line in open(f"{work}/expect.tsv")]

for i, (name, want) in enumerate(expect):
    rc = open(f"{work}/client-{i}.rc").read().strip()
    out = open(f"{work}/client-{i}.out").read().strip().splitlines()
    err = open(f"{work}/client-{i}.err").read().strip()
    check(f"[{name}] the tree ran as the peer user and exited cleanly", rc == "0" and len(out) == 1, f"rc={rc} out={out} err={err}")
    if rc != "0" or len(out) != 1 or i >= len(resolved):
        continue
    leaf, got = json.loads(out[0]), resolved[i]
    status, ident, claims = want.split("|")
    ident = f"pid {leaf['ppid']}" if ident == "@PID" else ident
    check(f"[{name}] peer uid is the peer user's", got["peerUid"] == peer_uid and leaf["uid"] == peer_uid, f"{got['peerUid']} vs {peer_uid}")
    check(f"[{name}] the connecting pid is the leaf", got["peerPid"] == leaf["pid"], f"{got['peerPid']} vs {leaf['pid']}")
    check(f"[{name}] status is {status} on {os_name}", got["status"] == status, f"got {got['status']}")
    check(f"[{name}] label id is '{ident}'", got["id"] == ident, f"got {got['id']!r}")
    check(f"[{name}] claim label is '{claims}'", got["claims"] == claims, f"got {got['claims']!r}")
    if status == "unverified":
        check(f"[{name}] an unverified caller has no identity", "identityPid" not in got)
    else:
        check(f"[{name}] the identity is the fake claude, the leaf's parent", got.get("identityPid") == leaf["ppid"], f"{got.get('identityPid')} vs {leaf['ppid']}")
        check(f"[{name}] the identity carries this boot's id", got.get("bootMatches") is True)

for name, passed, detail in checks:
    print(("PASS" if passed else "FAIL") + "  " + name + ("" if passed else "  - " + str(detail)))
print("SUMMARY %d %d" % (len(checks), sum(1 for c in checks if not c[1])))
PY
)
printf '%s\n' "$RESULT" | grep -v '^SUMMARY'
SUMMARY=$(printf '%s\n' "$RESULT" | grep '^SUMMARY')
if [ -z "$SUMMARY" ]; then echo "FAIL: the assertion script produced no summary"; printf '%s\n' "$RESULT"; exit 1; fi
total=$(printf '%s' "$SUMMARY" | awk '{print $2}')
bad=$(printf '%s' "$SUMMARY" | awk '{print $3}')
echo "session peer e2e: $((total - bad)) passed, $bad failed (user $PEER, $OS)"
[ "$bad" = 0 ]
