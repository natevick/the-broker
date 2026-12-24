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
PEER_GID=$(id -g "$PEER") || exit 2
if [ "$PEER_UID" = "$(id -u)" ]; then
  echo "SETUP: BROKER_TEST_PEER_USER must be a different real user than $(id -un)" >&2
  exit 2
fi

WORK=$(mktemp -d /tmp/peerprobe.XXXXXX) || exit 2
chmod 755 "$WORK"
SERVER_PID=""
trap '[ -n "$SERVER_PID" ] && kill "$SERVER_PID" 2>/dev/null; [ -n "${KEEP:-}" ] && echo "kept: $WORK" || rm -rf "$WORK"' EXIT

CGO_ENABLED=0 go build -o "$WORK/peerprobe" ./test/peerprobe || { echo "FAIL: cannot build the peer probe"; exit 2; }
chmod 755 "$WORK/peerprobe"
SOCK="$WORK/s.sock"

"$WORK/peerprobe" serve "$SOCK" > "$WORK/server.out" 2> "$WORK/server.err" &
SERVER_PID=$!
for _ in $(seq 1 100); do
  grep -q '"event":"ready"' "$WORK/server.out" 2>/dev/null && break
  sleep 0.1
done
grep -q '"event":"ready"' "$WORK/server.out" || { echo "FAIL: the server never listened"; cat "$WORK/server.err"; exit 1; }
sleep 0.2

(cd / && exec sudo -n -u "$PEER" "$WORK/peerprobe" connect "$SOCK" "note --session-id VICTIM" "hello world" --session-id x "") > "$WORK/client.out" 2> "$WORK/client.err" &
CLIENT_PID=$!
wait "$CLIENT_PID"
CLIENT_RC=$?
for _ in $(seq 1 100); do
  grep -q '"event":"done"' "$WORK/server.out" 2>/dev/null && break
  sleep 0.1
done
wait "$SERVER_PID"
SERVER_RC=$?
SERVER_PID=""

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }

ok "the client ran as $PEER and exited cleanly" "$([ "$CLIENT_RC" = 0 ] && echo 1 || echo 0)" "rc=$CLIENT_RC $(cat "$WORK/client.err")"
ok "the server finished cleanly" "$([ "$SERVER_RC" = 0 ] && echo 1 || echo 0)" "rc=$SERVER_RC $(cat "$WORK/server.err")"
if [ "$CLIENT_RC" != 0 ] || [ "$SERVER_RC" != 0 ]; then
  echo "FAILED: $failed of $n"
  exit 1
fi

OS=$(uname -s)
RESULT=$(python3 -I - "$WORK/server.out" "$WORK/client.out" "$PEER_UID" "$PEER_GID" "$(id -u)" "$OS" <<'PY'
import json, sys

server_file, client_file, peer_uid, peer_gid, my_uid, os_name = sys.argv[1:7]
peer_uid, peer_gid, my_uid = int(peer_uid), int(peer_gid), int(my_uid)
done = [json.loads(l) for l in open(server_file) if '"event":"done"' in l][0]
client = json.loads(open(client_file).read().strip().splitlines()[0])
acc = done["accepted"]
peer, snap, boot, late = acc["peer"], acc["snapshot"], acc["boot"], done["late"]
mac = os_name == "Darwin"
checks = []

def check(name, cond, detail=""):
    checks.append((name, bool(cond), detail))

def split_like_ps(argv):
    return [t for t in " ".join(argv).split(" ") if t]

def first_after(argv, flag):
    for i, a in enumerate(argv):
        if a == flag and i + 1 < len(argv):
            return argv[i + 1]
    return None

check("the peer credentials were read at accept without error", peer["err"] == "", peer["err"])
check("the server runs as a different user than the client", my_uid != peer_uid, f"{my_uid} vs {peer_uid}")
check("peer uid is the client's user (id -u)", peer["uid"] == peer_uid, f"{peer['uid']} vs {peer_uid}")
check("peer uid matches what the client reports", peer["uid"] == client["uid"], f"{peer['uid']} vs {client['uid']}")
check("peer gid is the client's primary group (id -g)", peer["gid"] == peer_gid, f"{peer['gid']} vs {peer_gid}")
check("peer pid is the pid the client printed", peer["pid"] == client["pid"], f"{peer['pid']} vs {client['pid']}")
if mac:
    check("macOS reports the client's groups, first one its gid", peer["groups"][:1] == [peer["gid"]] and sorted(peer["groups"]) == sorted(set(client["groups"])), f"{peer['groups']} vs {client['groups']}")
else:
    check("Linux SO_PEERCRED carries no supplementary groups", peer["groups"] == [], f"{peer['groups']}")

check("the process snapshot of the other user's pid works", snap["err"] == "", snap["err"])
check("snapshot pid is the client's pid", snap.get("pid") == client["pid"], f"{snap.get('pid')} vs {client['pid']}")
check("snapshot ppid is the client's own getppid", snap.get("ppid") == client["ppid"], f"{snap.get('ppid')} vs {client['ppid']}")
check("snapshot comm is the program name", snap.get("comm") == "peerprobe", snap.get("comm"))
check("start time is after the moment before the client was launched", snap.get("coversBefore") is False)
check("start time is not after the moment the client connected", snap.get("coversAfter") is True)
if mac:
    check("macOS exe path (proc_info) is the client's executable across uids", snap.get("exe") == client["exe"], f"{snap.get('exe')} vs {client['exe']}")
else:
    check("Linux hides /proc/<pid>/exe across uids, so exe is empty", snap.get("exe") == "", snap.get("exe"))

if mac:
    check("macOS argv is reported as inexact", snap.get("argvExact") is False)
    check("macOS argv is the ps line split on spaces, empty arguments dropped", snap.get("argv") == split_like_ps(client["argv"]), f"{snap.get('argv')}")
    check("macOS argv splits an argument with spaces (ps cannot keep it whole)", "hello world" not in snap.get("argv", []))
else:
    check("Linux argv is exact", snap.get("argvExact") is True)
    check("Linux argv is the real argv with empty arguments dropped", snap.get("argv") == [a for a in client["argv"] if a != ""], f"{snap.get('argv')}")
    check("Linux argv keeps an argument with spaces whole", "hello world" in snap.get("argv", []))
check("the --session-id x pair is adjacent in the snapshot argv", ["--session-id", "x"] in [snap.get("argv", [])[i:i+2] for i in range(max(len(snap.get("argv", [])) - 1, 0))])
true_first = first_after(client["argv"], "--session-id")
snap_first = first_after(snap.get("argv", []), "--session-id")
if mac:
    check("macOS first --session-id differs from the true argv's, as the ps limitation predicts", true_first == "x" and snap_first == "VICTIM", f"true {true_first}, ps {snap_first}")
else:
    check("Linux first --session-id is the true argv's", true_first == "x" and snap_first == "x", f"true {true_first}, snapshot {snap_first}")

check("the boot id is readable by both users", boot["err"] == "" and client["bootErr"] == "", f"{boot['err']} {client['bootErr']}")
check("the boot id matches between the two users", boot["id"] == client["boot"] and len(boot["id"]) == 36, f"{boot['id']} vs {client['boot']}")
check("the boot id is a lowercase uuid", boot["id"] == boot["id"].lower() and boot["id"].count("-") == 4)

if mac:
    check("after the client closed, macOS cannot read the peer any more (ENOTCONN), so the read has to happen at accept", late["err"] != "" and late["pid"] == 0, f"{late}")
else:
    check("after the client closed, Linux still reports the connect-time credentials", late["err"] == "" and late["pid"] == client["pid"] and late["uid"] == peer_uid, f"{late}")

for name, passed, detail in checks:
    print(("PASS" if passed else "FAIL") + "  " + name + ("" if passed else "  - " + str(detail)))
print("SUMMARY %d %d" % (len(checks), sum(1 for c in checks if not c[1])))
PY
)
printf '%s\n' "$RESULT" | grep -v '^SUMMARY'
SUMMARY=$(printf '%s\n' "$RESULT" | grep '^SUMMARY')
total=$(printf '%s' "$SUMMARY" | awk '{print $2}')
bad=$(printf '%s' "$SUMMARY" | awk '{print $3}')
if [ -z "$SUMMARY" ]; then echo "FAIL: the assertion script produced no summary"; printf '%s\n' "$RESULT"; exit 1; fi
echo "peer e2e: $((total + n - failed)) passed, $((bad + failed)) failed (user $PEER, $OS)"
[ "$bad" = 0 ] && [ "$failed" = 0 ]
