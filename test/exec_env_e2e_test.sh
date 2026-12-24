#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
. test/fixtures/portable.sh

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
OS=$(uname -s)

ROOT=$(mktemp -d "$PWD/.exec-env-e2e.XXXXXX") || exit 2
ROOT=$(cd "$ROOT" && pwd -P)
BIN=$(mktemp -d /tmp/exec-env-bin.XXXXXX) || exit 2
chmod 755 "$BIN"
RELEASES=()
trap 'for r in "${RELEASES[@]:-}"; do [ -n "$r" ] && : > "$r"; done; wait 2>/dev/null; [ -n "${KEEP:-}" ] && echo "kept: $ROOT $BIN" || rm -rf "$ROOT" "$BIN"' EXIT

CGO_ENABLED=0 go build -o "$BIN/execprobe" ./test/execprobe || { echo "FAIL: cannot build the exec probe"; exit 2; }
CGO_ENABLED=0 go build -o "$BIN/execchild" ./test/execchild || { echo "FAIL: cannot build the exec child"; exit 2; }
chmod 755 "$BIN/execprobe" "$BIN/execchild"

mkdir -p "$BIN/sync" "$ROOT/bin" "$ROOT/run" "$ROOT/tmp" "$ROOT/fixture/vals" "$ROOT/etc/curlhome"
chmod 777 "$BIN/sync"
chmod 700 "$ROOT/tmp"
chmod 755 "$ROOT/etc" "$ROOT/etc/curlhome"
for f in "$ROOT/etc/curlhome/.curlrc" "$ROOT/etc/gitconfig" "$ROOT/runner.py"; do printf 'x\n' > "$f"; chmod 644 "$f"; done

cat > "$BIN/umask-exec" <<'SH'
#!/bin/sh
umask 0077
while [ $# -gt 0 ]; do
  case "$1" in
    --setenv) export "$2"; shift 2 ;;
    --fresh-dir) shift 2 ;;
    --) shift; break ;;
    *) break ;;
  esac
done
exec "$@"
SH
chmod 755 "$BIN/umask-exec"

rand() { od -An -N12 -tx1 /dev/urandom | tr -d ' \n'; }
CRED_A="cred-a-$(rand)"
CRED_B="cred-b-$(rand)"
TOKEN="fake-service-token-$(rand)"
printf '%s' "$CRED_A" > "$ROOT/fixture/vals/op___vault_item_key"
printf '%s' "$CRED_B" > "$ROOT/fixture/vals/op___vault_item_pass"

cat > "$ROOT/bin/op" <<SH
#!/bin/sh
echo "\$*" >> "$ROOT/fixture/op-calls.log"
[ "\${OP_SERVICE_ACCOUNT_TOKEN:-}" = "$TOKEN" ] || { echo "fake op: unexpected service account token" >&2; exit 9; }
case "\$1" in
  run)
    envfile="\${2#--env-file=}"; shift 2
    [ "\$1" = "--no-masking" ] && shift
    shift
    while IFS='=' read -r k v; do
      [ -n "\$k" ] || continue
      val=\$(cat "$ROOT/fixture/vals/\$(printf %s "\$v" | tr '/:?=' '____')") || exit 8
      export "\$k=\$val"
    done < "\$envfile"
    exec "\$@" ;;
  *) exit 9 ;;
esac
SH
chmod 755 "$ROOT/bin/op"

SAFE_PATH="$ROOT/bin:/usr/bin:/bin:/usr/sbin:/sbin"
RESOLVED_OP=$(PATH="$SAFE_PATH" command -v op)
PIN="$ROOT/run/empty-cwd"

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  - $3}"; fi; }
has() { case "$1" in *"$2"*) echo 1;; *) echo 0;; esac; }
jf() { python3 -I -c 'import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))' "$1"; }

ok "the op the broker will find on PATH is the fake one in the test dir" "$([ "$RESOLVED_OP" = "$ROOT/bin/op" ] && echo 1 || echo 0)" "$RESOLVED_OP"

scan_files() {
  grep -rIlF --exclude-dir=sync -e "$CRED_A" -e "$CRED_B" -e "$TOKEN" "$ROOT/run" "$ROOT/tmp" "$ROOT/etc" "$ROOT/runner.py" "$ROOT"/case-*/out "$ROOT"/case-*/err "$BIN" 2>/dev/null | tr '\n' ' '
}

child_environment() {
  if [ "$OS" = Linux ]; then
    sudo -n -u "$PEER" cat "/proc/$1/environ" 2>/dev/null | tr '\0' '\n'
  else
    sudo -n -u "$PEER" ps -ww -E -o command= -p "$1" 2>/dev/null | tr ' ' '\n'
  fi
}

run_case() {
  local name=$1 ttl=$2 dir="$ROOT/case-$1"
  mkdir -p "$dir"
  local sync="$BIN/sync/$name"
  mkdir -p "$sync"
  chmod 777 "$sync"
  : > "$ROOT/fixture/op-calls.log"
  RELEASES+=("$sync/release")
  env -i PATH="$SAFE_PATH" HOME="$ROOT" TMPDIR="$ROOT/tmp" \
    BROKER_SOCKET="$ROOT/run/exec.sock" BROKER_SITE_CONFIG=/nonexistent/site.json \
    BROKER_RUNNER_USER="$PEER" BROKER_RUNNER_HOME="/home/$PEER" BROKER_UMASK_WRAPPER="$BIN/umask-exec" \
    BROKER_RUNNER_PY="$ROOT/runner.py" BROKER_HOST_ETC="$ROOT/etc" BROKER_HOST_OWNER_UID="$(id -u)" \
    OP_READ_STATE_PATH="$ROOT/run/op-reads.json" OP_SECRET_HOLD_TTL_MS="$ttl" \
    EXECPROBE_TOKEN="$TOKEN" EXECPROBE_ACCOUNT=fake \
    "$BIN/execprobe" --ref API_KEY=op://vault/item/key --ref DB_PASS=op://vault/item/pass -- "$BIN/execchild" "$sync/ready" "$sync/release" \
    > "$dir/out" 2> "$dir/err" &
  local probe=$!
  for _ in $(seq 1 200); do
    [ -s "$sync/ready" ] && break
    kill -0 "$probe" 2>/dev/null || break
    sleep 0.1
  done
  if [ ! -s "$sync/ready" ]; then
    : > "$sync/release"
    wait "$probe"
    ok "$name: the child came up" 0 "$(cat "$dir/out" "$dir/err" 2>/dev/null | head -c 600)"
    return
  fi
  local pid
  pid=$(jf 'd["pid"]' < "$sync/ready")

  local envtext argvtext tabletext
  envtext=$(child_environment "$pid")
  argvtext=$(ps -ww -o args= -p "$pid" 2>/dev/null)
  tabletext=$(ps -axww -o args= 2>/dev/null)
  ok "$name: the process table was read and lists the child" "$([ "$(has "$tabletext" "$BIN/execchild")" = 1 ] && echo 1 || echo 0)" "$(printf '%s' "$tabletext" | wc -l) lines"
  ok "$name: the credential is in the child's own environment ($([ "$OS" = Linux ] && echo "/proc/$pid/environ" || echo "ps -E as the peer"))" \
    "$([ "$(printf '%s\n' "$envtext" | grep -Fxc -e "API_KEY=$CRED_A" -e "DB_PASS=$CRED_B")" = 2 ] && echo 1 || echo 0)" "$(printf '%s' "$envtext" | wc -c) bytes read"
  ok "$name: the child's argv is exactly the command that was asked for" \
    "$([ "$argvtext" = "$BIN/execchild $sync/ready $sync/release" ] && echo 1 || echo 0)" "$argvtext"
  ok "$name: no process on the machine has a credential or the service account token in its argv" \
    "$([ "$(printf '%s' "$tabletext" | grep -cF -e "$CRED_A" -e "$CRED_B" -e "$TOKEN")" = 0 ] && echo 1 || echo 0)"
  ok "$name: no file under the run, temp or broker directories holds a credential or the token while the child runs" \
    "$([ -z "$(scan_files)" ] && echo 1 || echo 0)" "$(scan_files)"
  ok "$name: the temp env-file for op exists only as references" \
    "$([ "$ttl" != 0 ] || [ "$(find "$ROOT/tmp" -name refs.env | wc -l | tr -d ' ')" = 1 ] && echo 1 || echo 0)"

  : > "$sync/release"
  wait "$probe"
  local rc=$?
  ok "$name: the probe exited cleanly" "$([ "$rc" = 0 ] && echo 1 || echo 0)" "rc=$rc $(head -c 400 "$dir/err")"

  local checks
  checks=$(python3 -I - "$sync/ready" "$dir/out" "$PEER_UID" "$PIN" "$TOKEN" "$CRED_A" "$CRED_B" "$ROOT/etc" <<'PY'
import json, os, sys

ready, out, peer_uid, pin, token, cred_a, cred_b, etc = sys.argv[1:9]
child = json.load(open(ready))
result = json.loads(open(out).read().strip().splitlines()[-1])
env = dict(e.split("=", 1) for e in child["env"])
checks = []

def check(name, cond, detail=""):
    checks.append((name, bool(cond), detail))

check("the child ran as the peer user", child["uid"] == int(peer_uid), child["uid"])
pinned = os.stat(pin)
check("the child's cwd is the pinned empty directory", (child["cwdDev"], child["cwdIno"]) == (pinned.st_dev, pinned.st_ino), child)
check("the umask wrapper's mask is applied", child["umask"] == "0077", child["umask"])
check("both credentials reached the child as environment variables", env.get("API_KEY") == cred_a and env.get("DB_PASS") == cred_b)
check("the credentials are not in the child's argv", not any(cred_a in a or cred_b in a for a in child["argv"]))
check("the service account token did not reach the child", token not in json.dumps(child["env"]))
check("the isolation flags reached the wrapper (HOME is the pinned directory)", env.get("HOME") == pin, env.get("HOME"))
check("the isolation flags carry the host's git config", env.get("GIT_CONFIG_GLOBAL") == etc + "/gitconfig", env.get("GIT_CONFIG_GLOBAL"))
check("the probe reports exit 0 and the child's own output", result["exitCode"] == 0 and result["stdout"].startswith("released pid "), result)
check("neither credential nor token appears in the result the broker would return", cred_a not in json.dumps(result) and cred_b not in json.dumps(result) and token not in json.dumps(result))

for name, passed, detail in checks:
    print(("PASS" if passed else "FAIL") + "  " + name + ("" if passed else "  - " + str(detail)))
print("SUMMARY %d %d" % (len(checks), sum(1 for c in checks if not c[1])))
PY
)
  printf '%s\n' "$checks" | grep -v '^SUMMARY' | sed -E "s/^(PASS|FAIL)  /\1  $name: /"
  local total bad
  total=$(printf '%s\n' "$checks" | awk '/^SUMMARY/ {print $2}')
  bad=$(printf '%s\n' "$checks" | awk '/^SUMMARY/ {print $3}')
  if [ -z "$total" ]; then ok "$name: the assertion script produced a summary" 0 "$checks"; return; fi
  n=$((n + total)); failed=$((failed + bad))

  ok "$name: no file under the run, temp or broker directories holds a credential or the token afterwards" "$([ -z "$(scan_files)" ] && echo 1 || echo 0)" "$(scan_files)"
  ok "$name: the temp env-file directory is gone" "$([ "$(find "$ROOT/tmp" -mindepth 1 | wc -l | tr -d ' ')" = 0 ] && echo 1 || echo 0)" "$(find "$ROOT/tmp" -mindepth 1 | head -3 | tr '\n' ' ')"
  local calls
  calls=$(cat "$ROOT/fixture/op-calls.log")
  ok "$name: op was called exactly once" "$([ "$(printf '%s\n' "$calls" | grep -c .)" = 1 ] && echo 1 || echo 0)" "$calls"
  if [ "$ttl" = 0 ]; then
    ok "$name: op was asked to run sudo -n -u $PEER with the credential names preserved" "$(has "$calls" "-- sudo -n --preserve-env=API_KEY,DB_PASS -u $PEER --")" "$calls"
  else
    ok "$name: op was only asked to run env -0 to resolve the references" "$(has "$calls" "--no-masking -- /usr/bin/env -0")" "$calls"
  fi
}

run_case held 600000
run_case under-op 0

echo "exec env e2e: $n checks, $failed failed (user $PEER, $OS)"
[ "$failed" = 0 ]
