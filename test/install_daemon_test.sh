#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
src=$PWD
if [ "$(id -u)" = 0 ]; then echo "run this as an unprivileged user" >&2; exit 2; fi

T=$(mktemp -d)
T=$(cd "$T" && pwd -P)
daemon_pid_file=$T/daemon.pid
cleanup() {
  [ ! -f "$daemon_pid_file" ] || kill "$(cat "$daemon_pid_file")" 2>/dev/null
  rm -rf "$T"
}
trap cleanup EXIT
chmod 755 "$T"

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }
yes_if() { if "$@" >/dev/null 2>&1; then echo 1; else echo 0; fi; }
no_if() { if "$@" >/dev/null 2>&1; then echo 0; else echo 1; fi; }
has() { grep -qF -- "$2" <<<"$1"; }
finish() {
  echo
  echo "$n assertions executed (expected $1), $failed failed"
  [ "$failed" = 0 ] && [ "$n" = "$1" ]
}

mkdir -p "$T/repo" "$T/stub" "$T/fake"
cp -R "$src/deploy" "$src/host" "$T/repo/"
cp "$src/policy.example.yaml" "$T/repo/"
cat >"$T/fake/main.go" <<'EOF'
package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

var dir, marker, build string

func main() {
	cwd, _ := os.Getwd()
	log, err := os.OpenFile(dir+"/checks", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		os.Exit(9)
	}
	fmt.Fprintf(log, "uid=%d args=%s\n", os.Getuid(), strings.Join(os.Args[1:], " "))
	fmt.Fprintf(log, "binary=%s POLICY_PATH=%s BROKER_SITE_CONFIG=%s BROKER_ENV_FILE=%s cwd=%s\n",
		os.Args[0], os.Getenv("POLICY_PATH"), os.Getenv("BROKER_SITE_CONFIG"), os.Getenv("BROKER_ENV_FILE"), cwd)
	log.Close()
	status, _ := os.ReadFile(dir + "/check-status")
	code, _ := strconv.Atoi(strings.TrimSpace(string(status)))
	fmt.Println("policy-check: fake", marker, build)
	os.Exit(code)
}
EOF
marker=$(sed -n 's/^[[:space:]]*policyCheckMarker[[:space:]]*= "\(.*\)"$/\1/p' "$src/cmd/the-broker/policycheck.go")
fake_daemon() {
  CGO_ENABLED=0 go build -trimpath -ldflags "-X main.dir=$T -X main.marker=$2 -X main.build=$3" -o "$1" "$T/fake/main.go" || { echo "cannot build the fake daemon" >&2; exit 2; }
  chmod 755 "$1"
}
real_daemon() {
  CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$1" ./cmd/the-broker || { echo "cannot build the daemon" >&2; exit 2; }
  chmod 755 "$1"
}
sound_policy=$'default: ask\nrules:\n  - match: "ls"\n    action: ask'
find "$T/repo" -type d -exec chmod 755 {} +
chmod -R go-w "$T/repo"

check_status() { echo "$1" >"$T/check-status"; : >"$T/checks"; }

linux_tests() {
  local arch binary source_binary original changed_binary
  case $(uname -m) in
    x86_64) arch=amd64 ;;
    *) arch=arm64 ;;
  esac
  source_binary=$T/repo/dist/go/linux-$arch/the-broker
  mkdir -p "$(dirname "$source_binary")" "$T/units" "$T/work" "$T/run"
  fake_daemon "$source_binary" "$marker" one
  chmod -R go-w "$T/repo" "$T/work" "$T/units"
  binary=$T/lib/the-broker
  unit=$T/units/the-broker.service
  echo '{}' >"$T/work/package.json"
  echo 'default: ask' >"$T/work/policy.yaml"
  printf 'OP_ACCOUNT_X_TOKEN=not-a-real-token\n' >"$T/work/.env"

  cat >"$T/serve.py" <<'EOF'
import os, socket, sys
path = sys.argv[1]
if os.path.exists(path):
    os.unlink(path)
s = socket.socket(socket.AF_UNIX)
s.bind(path)
s.listen(8)
while True:
    c, _ = s.accept()
    c.recv(4096)
    c.sendall(b"HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{}")
    c.close()
EOF
  cat >"$T/stub/systemctl" <<EOF
#!/usr/bin/env bash
echo "\$*" >>"$T/systemctl"
stop() { [ ! -f "$daemon_pid_file" ] || kill "\$(cat "$daemon_pid_file")" 2>/dev/null; rm -f "$daemon_pid_file" "$T/run/exec.sock"; }
case \$1 in
  restart)
    stop
    exec_start=\$(sed -n 's/^ExecStart=//p' "$unit")
    if [ "\$exec_start" = "/usr/bin/npm start" ] || [ ! -e "$T/new-daemon-broken" ]; then
      python3 -I "$T/serve.py" "$T/run/exec.sock" >/dev/null 2>&1 &
      echo \$! >"$daemon_pid_file"
    fi
    ;;
  is-active) [ -f "$daemon_pid_file" ] && kill -0 "\$(cat "$daemon_pid_file")" 2>/dev/null ;;
  disable) stop ;;
esac
EOF
  chmod 755 "$T/stub/systemctl"

  npm_unit() {
    cat <<EOF
[Unit]
Description=test broker
[Service]
Type=simple
User=$(id -un)
Group=$(id -gn)
WorkingDirectory=$T/work
Environment=BROKER_SOCKET=$T/run/exec.sock
$1
ExecStart=/usr/bin/npm start
Restart=on-failure
RuntimeDirectory=the-broker
RuntimeDirectoryMode=0750
[Install]
WantedBy=multi-user.target
EOF
  }
  reset_unit() {
    "$T/stub/systemctl" disable
    rm -rf "${T:?}/lib" "${T:?}/units" "$T/new-daemon-broken"
    mkdir -p "$T/units"
    chmod 755 "$T/units"
    npm_unit "${1:-}" >"$unit"
    chmod 644 "$unit"
    original=$(cat "$unit")
    "$T/stub/systemctl" restart
    : >"$T/systemctl"
    check_status 0
  }
  installer() {
    PATH="$T/stub:$PATH" INSTALL_OWNER=$(id -un) INSTALL_GROUP=$(id -gn) UNIT_DIR="$T/units" LIB_DIR="$T/lib" START_TIMEOUT=3 \
      bash "$T/repo/deploy/install-daemon.sh" "$@" 2>&1
  }
  untouched() { [ "$(cat "$unit")" = "$original" ] && [ ! -e "$binary" ] && [ ! -e "$unit.previous" ] && [ ! -s "$T/systemctl" ]; }

  live_unit() {
    reset_unit
    sed -i "s|^ExecStart=.*|ExecStart=$binary|" "$unit"
    mkdir -p "$T/lib"
    cp "$source_binary" "$binary"
    original=$(cat "$unit")
    : >"$T/systemctl"
  }

  local OUT RC status
  for status in 4 5; do
    reset_unit
    check_status "$status"
    OUT=$(installer); RC=$?
    ok "L1 a policy check that exits $status leaves the unit untouched and never calls systemctl" "$([ $RC != 0 ] && untouched && has "$OUT" "policy check failed (exit $status)" && echo 1 || echo 0)" "rc=$RC $OUT"
  done

  reset_unit
  OUT=$(installer); RC=$?
  ok "L2 the unit now runs the installed binary and every other line is as it was" "$([ $RC = 0 ] && [ "$(cat "$unit")" = "${original/\/usr\/bin\/npm start/$binary}" ] && echo 1 || echo 0)" "rc=$RC $OUT"
  ok "L3 the binary is installed, the old unit is kept, and the new one was restarted" "$(cmp -s "$source_binary" "$binary" && [ "$(cat "$unit.previous")" = "$original" ] && [ "$(grep -c '^restart the-broker' "$T/systemctl")" = 1 ] && grep -qx daemon-reload "$T/systemctl" && echo 1 || echo 0)" "$(cat "$T/systemctl")"
  ok "L4 the check ran first, as the broker user, on the unit's policy and the binary being installed" "$(has "$(cat "$T/checks")" "uid=$(id -u) args=policy-check $T/work/policy.yaml $T/work/config/site.json" && has "$(cat "$T/checks")" "binary=$source_binary POLICY_PATH=$T/work/policy.yaml BROKER_SITE_CONFIG=$T/work/config/site.json BROKER_ENV_FILE=$T/work/.env cwd=$T/work" && echo 1 || echo 0)" "$(cat "$T/checks")"
  ok "L5 nothing from .env is printed" "$(no_if has "$OUT" not-a-real-token)" "$OUT"

  : >"$T/systemctl"
  OUT=$(installer); RC=$?
  ok "L6 a second run restarts nothing and keeps the npm unit as the previous one" "$([ $RC = 0 ] && ! grep -q '^restart' "$T/systemctl" && [ "$(cat "$unit.previous")" = "$original" ] && has "$OUT" unchanged && echo 1 || echo 0)" "rc=$RC $OUT"

  changed_binary=$T/changed
  fake_daemon "$changed_binary" "$marker" two
  OUT=$(installer --binary "$changed_binary"); RC=$?
  ok "L7 an upgrade keeps the old binary and the unit that ran it" "$([ $RC = 0 ] && cmp -s "$changed_binary" "$binary" && cmp -s "$source_binary" "$binary.previous" && grep -qx "ExecStart=$binary" "$unit.previous" && echo 1 || echo 0)" "rc=$RC $OUT"

  OUT=$(installer --rollback); RC=$?
  ok "L8 --rollback puts the previous binary back" "$([ $RC = 0 ] && cmp -s "$source_binary" "$binary" && echo 1 || echo 0)" "rc=$RC $OUT"

  reset_unit
  installer >/dev/null
  : >"$T/systemctl"
  OUT=$(installer --rollback); RC=$?
  ok "L9 --rollback after the first switch puts the npm unit back and restarts it" "$([ $RC = 0 ] && [ "$(cat "$unit")" = "$original" ] && grep -q '^restart the-broker' "$T/systemctl" && echo 1 || echo 0)" "rc=$RC $OUT"

  reset_unit
  : >"$T/new-daemon-broken"
  OUT=$(installer); RC=$?
  ok "L10 a new daemon that does not answer is rolled back to the old unit, which is restarted" "$([ $RC = 1 ] && [ "$(cat "$unit")" = "$original" ] && [ "$(grep -c '^restart' "$T/systemctl")" = 2 ] && has "$OUT" 'previous daemon is running again' && [ -S "$T/run/exec.sock" ] && echo 1 || echo 0)" "rc=$RC $OUT"

  reset_unit "Environment=POLICY_PATH=$T/work/other.yaml"
  echo 'default: ask' >"$T/work/other.yaml"
  printf 'POLICY_PATH=%s/work/ignored.yaml\n' "$T" >>"$T/work/.env"
  installer >/dev/null
  ok "L11 the unit's POLICY_PATH wins over .env" "$(has "$(cat "$T/checks")" "args=policy-check $T/work/other.yaml " && echo 1 || echo 0)" "$(cat "$T/checks")"

  reset_unit
  echo 'default: ask' >"$T/work/ignored.yaml"
  installer >/dev/null
  ok "L12 a POLICY_PATH that only .env sets is the one checked" "$(has "$(cat "$T/checks")" "args=policy-check $T/work/ignored.yaml " && echo 1 || echo 0)" "$(cat "$T/checks")"
  printf 'OP_ACCOUNT_X_TOKEN=not-a-real-token\n' >"$T/work/.env"

  refusal() {
    local label=$1 text=$2
    shift 2
    OUT=$(installer "$@"); RC=$?
    ok "$label" "$([ $RC != 0 ] && untouched && has "$OUT" "$text" && echo 1 || echo 0)" "rc=$RC $OUT"
  }

  reset_unit
  sed -i 's|^ExecStart=.*|ExecStart=/usr/bin/npm run other|' "$unit"
  original=$(cat "$unit")
  refusal "L13 an ExecStart this installer does not know is refused" "this installer only replaces $binary"

  reset_unit
  mkdir "$T/units/the-broker.service.d"
  printf '[Service]\nExecStart=\nExecStart=/bin/true\n' >"$T/units/the-broker.service.d/x.conf"
  refusal "L14 a drop-in that sets ExecStart is refused" "sets ExecStart"

  reset_unit "Environment=NODE_OPTIONS=--max-old-space-size=64"
  refusal "L15 a NODE_ setting the binary would ignore is refused" "would ignore"

  reset_unit
  chmod o+w "$source_binary"
  refusal "L16 a binary that others may write is refused" "world-writable"
  chmod o-w "$source_binary"

  reset_unit
  printf '#!/bin/sh\n' >"$T/script"
  chmod 755 "$T/script"
  refusal "L17 something that is not a Linux binary is refused" "not a Linux binary" --binary "$T/script"

  reset_unit
  mv "$T/work/policy.yaml" "$T/policy.aside"
  refusal "L18 a unit whose policy does not exist is refused" "there is no policy"
  mv "$T/policy.aside" "$T/work/policy.yaml"

  reset_unit
  fake_daemon "$T/older" none three
  refusal "L19 a binary without the policy check is refused" "has no policy-check command" --binary "$T/older"
  ok "L19b and it was never run" "$([ ! -s "$T/checks" ] && echo 1 || echo 0)" "$(cat "$T/checks")"

  cp "$T/repo/deploy/the-broker.service" "$T/template.aside"
  npm_unit "" | sed 's|^ExecStart=.*|ExecStart=/usr/local/lib/the-broker/the-broker|' >"$T/repo/deploy/the-broker.service"
  reset_unit
  rm "$unit"
  OUT=$(installer); RC=$?
  ok "L20 with no unit installed, the repo's unit is installed with the binary and enabled" "$([ $RC = 0 ] && grep -qx "ExecStart=$binary" "$unit" && grep -qx 'enable the-broker' "$T/systemctl" && echo 1 || echo 0)" "rc=$RC $OUT"
  reset_unit
  rm "$unit"
  : >"$T/new-daemon-broken"
  OUT=$(installer); RC=$?
  ok "L21 a first install whose daemon does not answer leaves no unit and no binary" "$([ $RC = 1 ] && [ ! -e "$unit" ] && [ ! -e "$binary" ] && grep -q '^disable' "$T/systemctl" && echo 1 || echo 0)" "rc=$RC $OUT"
  cp "$T/template.aside" "$T/repo/deploy/the-broker.service"

  live_unit
  OUT=$(installer); RC=$?
  ok "L22 a unit that already runs the binary is left as it is when nothing changed" "$([ $RC = 0 ] && [ "$(cat "$unit")" = "$original" ] && ! grep -q '^restart' "$T/systemctl" && has "$OUT" unchanged && [ ! -e "$unit.previous" ] && echo 1 || echo 0)" "rc=$RC $OUT"
  OUT=$(installer --binary "$changed_binary"); RC=$?
  ok "L23 a new build on such a unit changes the binary only" "$([ $RC = 0 ] && cmp -s "$changed_binary" "$binary" && [ "$(cat "$unit")" = "$original" ] && [ "$(cat "$unit.previous")" = "$original" ] && [ "$(grep -c '^restart the-broker' "$T/systemctl")" = 1 ] && echo 1 || echo 0)" "rc=$RC $OUT"
  OUT=$(installer --rollback); RC=$?
  ok "L24 and --rollback returns to the binary it replaced, with no npm unit in sight" "$([ $RC = 0 ] && cmp -s "$source_binary" "$binary" && [ "$(cat "$unit")" = "$original" ] && echo 1 || echo 0)" "rc=$RC $OUT"

  live_unit
  npm_unit "" >"$unit.previous"
  chmod 644 "$unit.previous"
  rm "$T/work/package.json"
  OUT=$(installer --rollback); RC=$?
  ok "L25 --rollback to npm start is refused once the checkout has no package.json" "$([ $RC = 1 ] && has "$OUT" 'has no package.json any more' && has "$OUT" 'Nothing was changed' && [ "$(cat "$unit")" = "$original" ] && cmp -s "$source_binary" "$binary" && [ ! -s "$T/systemctl" ] && echo 1 || echo 0)" "rc=$RC $OUT"
  reset_unit
  OUT=$(installer); RC=$?
  ok "L26 an npm unit can still be replaced from such a checkout" "$([ $RC = 0 ] && grep -qx "ExecStart=$binary" "$unit" && echo 1 || echo 0)" "rc=$RC $OUT"
  echo '{}' >"$T/work/package.json"

  reset_unit
  refusal "L27 the removed --accept-gcp-profiles is named and changes nothing" "run the same command without it" --accept-gcp-profiles
  reset_unit
  OUT=$(installer --rollback); RC=$?
  ok "L28 --rollback with nothing to go back to is refused" "$([ $RC = 1 ] && untouched && has "$OUT" 'to go back to' && echo 1 || echo 0)" "rc=$RC $OUT"

  real_daemon "$T/real"
  reset_unit
  echo "$sound_policy" >"$T/work/policy.yaml"
  OUT=$(installer --binary "$T/real"); RC=$?
  ok "L29 the daemon itself passes a sound policy on the way in" "$([ $RC = 0 ] && cmp -s "$T/real" "$binary" && has "$OUT" "policy-check: ok: $T/work/policy.yaml loads and passes lint; site: no $T/work/config/site.json" && echo 1 || echo 0)" "rc=$RC $OUT"
  reset_unit
  echo 'default: allow' >"$T/work/policy.yaml"
  OUT=$(installer --binary "$T/real"); RC=$?
  ok "L30 and stops the install for one that fails lint" "$([ $RC = 1 ] && untouched && has "$OUT" "lint fails for $T/work/policy.yaml" && has "$OUT" 'policy check failed (exit 4)' && echo 1 || echo 0)" "rc=$RC $OUT"

  finish 32
}

darwin_tests() {
  local repo=$T/repo prefix=$T/root ds=$T/ds install_sh=$T/repo/deploy/macos/install.sh
  local OUT RC first name uid gid fake_binary=$T/repo/dist/go/darwin-arm64/the-broker
  local plist=/Library/LaunchDaemons/dev.the-broker.daemon.plist home=/var/db/the-broker lib=/usr/local/lib/the-broker
  mkdir -p "$(dirname "$fake_binary")" "$prefix" "$T/tmp"
  fake_daemon "$fake_binary" "$marker" one
  find "$repo" -type d -exec chmod 755 {} +

  cat >"$T/stub/dscl" <<EOF
#!/bin/sh
case "\$2" in
  -list)
    case "\$3 \$4" in
      "/Users UniqueID") cat "$ds/users" ;;
      "/Users PrimaryGroupID") cat "$ds/primaries" ;;
      "/Groups PrimaryGroupID") cat "$ds/groups" ;;
    esac ;;
  -read)
    record="$ds/attr\$3"
    if [ -f "\$record/\$4" ]; then
      prefix=""; [ "\$4" != IsHidden ] || prefix="dsAttrTypeNative:"
      printf '%s%s: %s\n' "\$prefix" "\$4" "\$(cat "\$record/\$4")"
    elif [ -d "\$record" ]; then echo "No such key: \$4" >&2
    else exit 56; fi ;;
  *) echo "dscl \$*" >>"$T/writes" ;;
esac
EOF
  cat >"$T/stub/dseditgroup" <<EOF
#!/bin/sh
if [ "\$2" = checkmember ]; then
  if grep -qx "\$4" "$ds/admins"; then echo "yes \$4 is a member of admin"; exit 0; fi
  echo "no \$4 is NOT a member of admin"; exit 67
fi
echo "dseditgroup \$*" >>"$T/writes"
EOF
  cat >"$T/stub/launchctl" <<EOF
#!/bin/sh
if [ "\$1" = print ]; then [ -e "$T/loaded" ]; exit; fi
echo "launchctl \$*" >>"$T/writes"
EOF
  cat >"$T/stub/visudo" <<EOF
#!/bin/sh
[ ! -e "$T/visudo-fails" ] || exit 1
exec /usr/sbin/visudo "\$@"
EOF
  for name in sudo sysadminctl install cp mv rm rmdir chmod chown mkdir ln mktemp tee touch curl; do
    printf '#!/bin/sh\necho "%s $*" >>"%s"\n' "$name" "$T/writes" >"$T/stub/$name"
  done
  chmod 755 "$T/stub"/*

  new_directory() {
    rm -rf "$ds" "$T/loaded" "$T/visudo-fails"
    mkdir -p "$ds/attr/Users" "$ds/attr/Groups"
    printf 'root 0\ndaemon 1\nhuman 501\nagent 502\n' >"$ds/users"
    printf 'root 0\ndaemon 1\nhuman 20\nagent 20\n' >"$ds/primaries"
    printf 'wheel 0\ndaemon 1\noperator 5\nstaff 20\nadmin 80\ntaken 420\n' >"$ds/groups"
    printf 'human\n' >"$ds/admins"
    : >"$T/writes"
    check_status 0
  }
  attr() { mkdir -p "$ds/attr/$1"; [ -z "${2:-}" ] || printf '%s' "$3" >"$ds/attr/$1/$2"; }
  add_group() {
    echo "$1 $2" >>"$ds/groups"
    attr "Groups/$1" PrimaryGroupID "$2"
    [ -z "${3:-}" ] || attr "Groups/$1" GroupMembership "$3"
  }
  add_user() {
    local name=$1 uid=$2 gid=$3 user_home=$4
    echo "$name $uid" >>"$ds/users"
    echo "$name $gid" >>"$ds/primaries"
    attr "Users/$name" UniqueID "$uid"
    attr "Users/$name" IsHidden 1
    attr "Users/$name" NFSHomeDirectory "$user_home"
    attr "Users/$name" UserShell /usr/bin/false
    attr "Users/$name" Password '*'
  }
  installer() {
    PATH="$T/stub:/usr/bin:/bin:/usr/sbin:/sbin" TMPDIR="$T/tmp" DRY_RUN_PREFIX="$prefix" bash "$install_sh" "$@" 2>&1
  }
  fresh() { installer --agent agent --op /bin/cat --gh /bin/cat --aws /bin/cat --gcloud /bin/cat --dry-run "$@"; }
  tree() { find "$prefix" "$T/tmp" -exec /usr/bin/stat -f '%N %p %z %m' {} + 2>/dev/null | sort; }
  line_of() { grep -nF -- "$2" <<<"$1" | head -1 | cut -d: -f1; }
  in_order() {
    local text=$1 last=0 at
    shift
    for at in "$@"; do
      at=$(line_of "$text" "$at")
      [ -n "$at" ] && [ "$at" -gt "$last" ] || return 1
      last=$at
    done
  }
  block() { awk -v dest="$2" 'index($0, "===== end " dest " =====") == 1 { inside = 0 } inside { print } index($0, "===== write " dest " (") == 1 { inside = 1 }' <<<"$1"; }
  changes() { awk '/^verification$/ { exit } /^\+ / { print }' <<<"$1"; }

  new_directory
  local before
  before=$(tree)
  OUT=$(installer --agent agent); RC=$?
  ok "M1 without root and without --dry-run it refuses" "$([ $RC = 1 ] && has "$OUT" 'must run as root' && [ ! -s "$T/writes" ] && echo 1 || echo 0)" "rc=$RC $OUT"

  OUT=$(fresh --example-policy); RC=$?
  first=$OUT
  ok "M2 a first install dry run succeeds" "$([ $RC = 0 ] && echo 1 || echo 0)" "rc=$RC $OUT"
  ok "M3 it creates the groups and users, then the homes and run directory, the host files, the daemon, and only then loads it" \
    "$(yes_if in_order "$OUT" '+ dscl . -create /Groups/broker ' '+ dscl . -create /Users/operator' '+ install -d -o operator -g broker-operator -m 0700 /var/db/the-broker/operator' \
      '+ install -d -o operator -g broker -m 0750 /var/db/the-broker/run' '+ chmod +a user:agentrun\ allow\ search /var/db/the-broker/run' \
      '===== write /etc/the-broker/gitconfig' '===== write /etc/sudoers.d/broker-exec' "+ install -o root -g wheel -m 0755 $fake_binary $lib/the-broker.new" \
      "===== write $plist" "===== write $home/operator/policy.yaml" "+ launchctl bootstrap system $plist" verification)" "$OUT"
  local ids
  ids=$(sed -nE 's|^\+ dscl \. -create /(Users\|Groups)/([a-z-]+) (UniqueID\|PrimaryGroupID) ([0-9]+)$|\1 \2 \3 \4|p' <<<"$OUT")
  ok "M4 each new user has its own group, a free uid below 500, and is hidden with no shell and no password" \
    "$(awk '
      $1 == "Groups" { group[$2] = $4; if ($4 >= 500 || $4 == 420 || seen[$4]++) bad = 1 }
      $1 == "Users" && $3 == "UniqueID" { uid[$2] = $4; if ($4 >= 500 || $4 == 420 || used[$4]++) bad = 1 }
      $1 == "Users" && $3 == "PrimaryGroupID" { primary[$2] = $4 }
      END { for (u in uid) { count++; if (primary[u] != group["broker-" u]) bad = 1 } print (bad || count != 3) ? 0 : 1 }
    ' <<<"$ids")" "$ids"
  for name in operator agentrun brokerhook; do
    ok "M5 $name is hidden, cannot log in and has /usr/bin/false" "$(has "$OUT" "+ dscl . -create /Users/$name IsHidden 1" && has "$OUT" "+ dscl . -create /Users/$name Password \\*" && has "$OUT" "+ dscl . -create /Users/$name UserShell /usr/bin/false" && echo 1 || echo 0)"
  done
  ok "M6 the shared group gets the agent, the operator and the webhook user, not the runner" \
    "$([ "$(sed -nE 's/^\+ dseditgroup -o edit -a ([a-z]+) -t user broker$/\1/p' <<<"$OUT" | tr '\n' ' ')" = 'agent operator brokerhook ' ] && echo 1 || echo 0)"
  local text webhook_uid
  text=$(block "$OUT" "$plist")
  printf '%s\n' "$text" >"$T/rendered.plist"
  ok "M7 the plist it would write passes plutil" "$(yes_if plutil -lint "$T/rendered.plist")" "$text"
  webhook_uid=$(sed -nE 's|^\+ dscl \. -create /Users/brokerhook UniqueID ([0-9]+)$|\1|p' <<<"$OUT")
  ok "M8 asks may be filed by the webhook user only, and the agent is the expected caller" \
    "$([ "$(plutil -extract EnvironmentVariables.ASK_FILER_UNITS raw "$T/rendered.plist")" = "/uid/$webhook_uid" ] && [ "$(plutil -extract EnvironmentVariables.BROKER_CALLER_UIDS raw "$T/rendered.plist")" = 502 ] && [ "$(plutil -extract UserName raw "$T/rendered.plist")" = operator ] && echo 1 || echo 0)"
  ok "M9 the gitconfig names the given gh, never /usr/bin/gh" "$(text=$(block "$first" /etc/the-broker/gitconfig); has "$text" '!/bin/cat auth git-credential' && ! has "$text" /usr/bin/gh && echo 1 || echo 0)"
  ok "M10 the operator may run the wrapper as the runner with SETENV, and the runner's HOME is set" \
    "$([ "$(block "$OUT" /etc/sudoers.d/broker-exec)" = 'operator ALL=(agentrun) NOPASSWD:SETENV: /usr/local/bin/broker-umask-exec
Defaults>agentrun always_set_home
Defaults!/usr/local/bin/broker-umask-exec !log_allowed, !log_denied' ] && [ "$(block "$OUT" /etc/sudoers.d/broker-sudo | grep -v '^#')" = 'operator ALL=(root) NOPASSWD: /usr/local/sbin/broker-sudo-exec' ] && echo 1 || echo 0)"
  local ignoring
  ignoring=$(trap '' PIPE; fresh)
  ok "M37 a caller that ignores SIGPIPE gets no write errors in the dry run" "$(has "$ignoring" '===== write /etc/sudoers.d/broker-sudo' && ! has "$ignoring" 'Broken pipe' && ! has "$ignoring" 'write error' && echo 1 || echo 0)" "$(grep -i -B2 -A2 'broken pipe\|write error' <<<"$ignoring")"
  local unrecorded
  unrecorded=$(sed -nE 's/^===== write (.*) \([a-z_-]+:[a-z_-]+ [0-9]+\) =====$/\1/p' <<<"$OUT" | grep -v "^$home/" | while read -r name; do
    grep -qF -- "+ record 'file $name' in $home/installed" <<<"$OUT" || echo "$name"
  done)
  ok "M11 every file it would write is recorded for uninstall" "$([ -z "$unrecorded" ] && echo 1 || echo 0)" "$unrecorded"
  ok "M12 it says what is left out, and prints the five checks" "$(has "$OUT" 'left out on macOS: agent-tool-update' && has "$OUT" 'agent cannot read the operator' && has "$OUT" 'agent cannot use sudo' && has "$OUT" 'agent cannot open approve.sock' && has "$OUT" 'agentrun cannot read the operator' && has "$OUT" 'run the wrapper as agentrun' && echo 1 || echo 0)"
  ok "M13 the dry run ran no command that writes, and changed no file" "$([ ! -s "$T/writes" ] && [ "$(tree)" = "$before" ] && echo 1 || echo 0)" "$(cat "$T/writes")"

  new_directory
  OUT=$(fresh); RC=$?
  ok "M14 with no policy it writes none, does not start the daemon, and names the file to create" \
    "$([ $RC = 3 ] && has "$OUT" "Create $home/operator/policy.yaml" && ! has "$OUT" '+ launchctl' && ! has "$OUT" "===== write $home/operator/policy.yaml" && echo 1 || echo 0)" "rc=$RC $OUT"

  installed_state() {
    rm -rf "$prefix"
    mkdir -p "$prefix$home/run" "$prefix$home/operator/run" "$prefix$home/operator/config" "$prefix$home/agentrun" "$prefix$home/brokerhook" \
      "$prefix/etc/the-broker/curlhome" "$prefix/etc/sudoers.d" "$prefix$lib" "$prefix/usr/local/bin" "$prefix/usr/local/sbin" "$prefix/Library/LaunchDaemons"
    local gid_of kind
    add_group broker 424 'agent operator brokerhook'
    gid_of=421
    for name in operator agentrun brokerhook; do
      add_group "broker-$name" "$gid_of"
      add_user "$name" "$gid_of" "$gid_of" "$home/$name"
      gid_of=$((gid_of + 1))
    done
    put() { cp "$1" "$prefix$2"; chmod "$3" "$prefix$2"; }
    : >"$prefix/etc/the-broker/curlhome/.curlrc"
    chmod 644 "$prefix/etc/the-broker/curlhome/.curlrc"
    block "$first" /etc/the-broker/gitconfig >"$prefix/etc/the-broker/gitconfig"
    chmod 644 "$prefix/etc/the-broker/gitconfig"
    put "$repo/host/runner.py" "$lib/runner.py" 755
    for name in broker-umask-exec perplexity-api tailscale-api gemini-image; do put "$repo/host/$name" "/usr/local/bin/$name" 755; done
    put "$repo/host/broker-sudo-exec" /usr/local/sbin/broker-sudo-exec 755
    [ ! -e "$repo/host/nr-api" ] || put "$repo/host/nr-api" /usr/local/bin/nr-api 755
    for kind in broker runner exec; do
      name=broker-$kind
      [ "$kind" != broker ] || name=broker-sudo
      BROKER_USER=operator BROKER_RUNNER_USER=agentrun /bin/bash "$repo/deploy/install-root-access.sh" "--print-$kind-sudoers" Darwin >"$prefix/etc/sudoers.d/$name"
      chmod 440 "$prefix/etc/sudoers.d/$name"
    done
    put "$fake_binary" "$lib/the-broker" 755
    block "$first" "$plist" >"$prefix$plist"
    chmod 644 "$prefix$plist"
    : >"$prefix$home/operator/run/daemon.log"
    echo 'default: ask' >"$prefix$home/operator/policy.yaml"
    sed -nE "s/^\+ record '(.*)' in .*/\1/p" <<<"$first" >"$prefix$home/installed"
    : >"$T/loaded"
    : >"$T/writes"
    check_status 0
  }

  new_directory
  installed_state
  before=$(tree)
  OUT=$(fresh); RC=$?
  ok "M15 a second run changes nothing" "$([ $RC = 0 ] && [ -z "$(changes "$OUT")" ] && [ ! -s "$T/writes" ] && [ "$(tree)" = "$before" ] && echo 1 || echo 0)" "rc=$RC $(changes "$OUT") $OUT"
  ok "M16 it checks the installed policy against the binary it would install" \
    "$(has "$(cat "$T/checks")" "uid=$(id -u) args=policy-check $prefix$home/operator/policy.yaml $prefix$home/operator/config/site.json" && has "$(cat "$T/checks")" "binary=$fake_binary POLICY_PATH=$prefix$home/operator/policy.yaml" && echo 1 || echo 0)" "$(cat "$T/checks")"

  printf '\317\372\355\376older\0' >"$prefix$lib/the-broker"
  OUT=$(fresh); RC=$?
  ok "M17 an upgrade keeps the old binary, replaces only the daemon, and restarts it" \
    "$([ $RC = 0 ] && in_order "$OUT" 'checking the installed policy' "+ cp -p $lib/the-broker $lib/the-broker.previous" "+ install -o root -g wheel -m 0755 $fake_binary $lib/the-broker.new" '+ launchctl bootout system/dev.the-broker.daemon' "+ launchctl bootstrap system $plist" && ! has "$(changes "$OUT")" dscl && ! has "$OUT" '===== write /etc/' && echo 1 || echo 0)" "rc=$RC $(changes "$OUT")"

  OUT=$(trap '' PIPE; fresh); RC=$?
  ok "M38 an upgrade run by a caller that ignores SIGPIPE prints no write errors" "$([ $RC = 0 ] && has "$OUT" "+ cp -p $lib/the-broker $lib/the-broker.previous" && ! has "$OUT" 'Broken pipe' && ! has "$OUT" 'write error' && echo 1 || echo 0)" "rc=$RC $(grep -i -B2 -A2 'broken pipe\|write error' <<<"$OUT")"

  refused() {
    local label=$1 message=$2
    shift 2
    : >"$T/writes"
    OUT=$(fresh "$@"); RC=$?
    ok "$label" "$([ $RC = 1 ] && has "$OUT" "$message" && [ -z "$(changes "$OUT")" ] && [ ! -s "$T/writes" ] && echo 1 || echo 0)" "rc=$RC $OUT"
  }

  for name in 4 5; do
    check_status "$name"
    refused "M18 a policy check that exits $name aborts the dry run before anything" "policy check failed (exit $name)"
  done
  check_status 0

  fake_daemon "$T/older" none two
  refused "M50 a binary without the policy check is refused" "has no policy-check command" --binary "$T/older"
  ok "M51 and it was never run" "$([ ! -s "$T/checks" ] && echo 1 || echo 0)" "$(cat "$T/checks")"
  refused "M52 the removed --accept-gcp-profiles is named and changes nothing" "run the same command without it" --accept-gcp-profiles

  real_daemon "$T/real"
  echo "$sound_policy" >"$prefix$home/operator/policy.yaml"
  OUT=$(fresh --binary "$T/real"); RC=$?
  ok "M53 the daemon itself passes a sound policy on the way in" "$([ $RC = 0 ] && has "$OUT" "policy-check: ok: $prefix$home/operator/policy.yaml loads and passes lint; site: no $prefix$home/operator/config/site.json" && echo 1 || echo 0)" "rc=$RC $OUT"
  echo 'default: allow' >"$prefix$home/operator/policy.yaml"
  refused "M54 and stops the install for one that fails lint" 'policy check failed (exit 4)' --binary "$T/real"
  echo 'default: ask' >"$prefix$home/operator/policy.yaml"

  new_directory
  : >"$T/visudo-fails"
  refused "M19 a fragment visudo refuses stops it before anything changes" "visudo refuses"
  rm "$T/visudo-fails"

  new_directory
  rm -rf "$prefix"; mkdir "$prefix"
  add_user brokerhook 502 423 "$home/brokerhook"
  refused "M20 a webhook user with the agent's uid is refused" "which is also agent's"

  new_directory
  add_group broker-operator 422
  add_user operator 422 422 "$home/operator"
  attr Users/operator UserShell /bin/zsh
  refused "M21 an existing user that differs is refused and left alone" "its shell is not /usr/bin/false"

  new_directory
  add_group broker-agentrun 423
  add_user agentrun 423 20 "$home/agentrun"
  refused "M22 an existing runner in staff is refused" "its primary group is not broker-agentrun"

  new_directory
  add_group broker 421 'agent human'
  refused "M23 an existing shared group with another member is refused" "did not expect: human"

  new_directory
  echo agent >>"$ds/admins"
  refused "M24 an agent that is an administrator is refused" "is an administrator"

  new_directory
  chmod g+w "$fake_binary"
  refused "M25 a daemon binary that others may write is refused" "world-writable"
  chmod g-w "$fake_binary"

  new_directory
  chmod g+w "$repo/host/runner.py"
  refused "M39 a host file that others may write is refused before any user is made" "world-writable"
  chmod g-w "$repo/host/runner.py"

  new_directory
  refused "M26 a gh that is not root-owned is refused" "is owned by uid" --gh "$fake_binary"

  new_directory
  refused "M27 a missing op is refused, with the way to install it" "Install a root-owned copy" --op /nonexistent/op

  OUT=$(PATH="$T/stub:/usr/bin:/bin" DRY_RUN=1 GH_PATH=/nonexistent/gh BIN_DIR="$T/none" /bin/bash "$repo/deploy/install-isolation.sh" 2>&1); RC=$?
  ok "M28 install-isolation alone refuses a gh that is not there" "$([ $RC = 1 ] && has "$OUT" "there is no gh at '/nonexistent/gh'" && echo 1 || echo 0)" "rc=$RC $OUT"

  new_directory
  installed_state
  before=$(tree)
  OUT=$(installer --uninstall --dry-run); RC=$?
  ok "M29 uninstall unloads the daemon, removes the sudo rules before the files, then the users and groups" \
    "$([ $RC = 0 ] && in_order "$OUT" '+ launchctl bootout system/dev.the-broker.daemon' '+ rm -f /etc/sudoers.d/broker-sudo' "+ rm -f $lib/the-broker" '+ chown root:wheel /var/db/the-broker/operator' '+ dscl . -delete /Users/operator' '+ dscl . -delete /Groups/broker-operator' "+ rm -f $home/installed" && echo 1 || echo 0)" "rc=$RC $OUT"
  local removals
  removals=$(grep -E '^\+ (rm|rmdir|mv)' <<<"$OUT")
  ok "M30 it never deletes a home, the policy, the audit or the grants, and says where they are" \
    "$(! grep -qE "$home/(operator|agentrun|brokerhook)|policy|audit|grants|\.env" <<<"$removals" && has "$OUT" "  $home/operator" && ! grep -qE '^\+ (rm -rf|rm -r )' <<<"$OUT" && echo 1 || echo 0)" "$OUT"
  ok "M31 it leaves alone the users it did not make" "$(! grep -qE -- '-delete /Users/(agent|human)$' <<<"$OUT" && [ ! -s "$T/writes" ] && [ "$(tree)" = "$before" ] && echo 1 || echo 0)" "$(cat "$T/writes")"
  chmod o+w "$prefix$home/installed"
  OUT=$(installer --uninstall --dry-run); RC=$?
  ok "M36 an install record someone else may write is not acted on" "$([ $RC = 1 ] && has "$OUT" "group- or world-writable" && [ -z "$(changes "$OUT")" ] && echo 1 || echo 0)" "rc=$RC $OUT"

  rm "$prefix$home/installed"
  OUT=$(installer --uninstall --dry-run); RC=$?
  ok "M32 with no record of an install, uninstall removes nothing" "$([ $RC = 0 ] && [ -z "$(changes "$OUT")" ] && echo 1 || echo 0)" "rc=$RC $OUT"

  local label=dev.the-broker.gcloud-update trees=$lib/gcloud launcher=/usr/local/bin/gcloud managed
  with_gcloud() { installer --agent agent --op /bin/cat --gh /bin/cat --aws /bin/cat --with-gcloud --dry-run "$@"; }
  gcloud_refused() {
    OUT=$(with_gcloud ${3:+"$3" "$4"}); RC=$?
    ok "$1" "$([ $RC = 1 ] && has "$OUT" "$2" && [ -z "$(changes "$OUT")" ] && echo 1 || echo 0)" "rc=$RC $OUT"
  }
  ok "M40 without --with-gcloud nothing about the gcloud update is installed" "$(! has "$first" gcloud-update && echo 1 || echo 0)"
  new_directory
  rm -rf "$prefix"; mkdir "$prefix"
  OUT=$(with_gcloud --example-policy); RC=$?
  managed=$OUT
  ok "M41 with it, the updater and its job are written, it fetches after the daemon answers, and only then loads the job" \
    "$([ $RC = 0 ] && in_order "$OUT" "+ record 'tree $trees' in $home/installed" "+ launchctl bootstrap system $plist" 'agentrun cannot read the operator' '===== write /usr/local/sbin/broker-gcloud-update (root:wheel 0755)' \
      "===== write /Library/LaunchDaemons/$label.plist (root:wheel 0644)" '+ /usr/local/sbin/broker-gcloud-update' 'agentrun can run gcloud' "+ launchctl bootstrap system /Library/LaunchDaemons/$label.plist" 'install: done.' && ! has "$OUT" 'gcloud is not installed' && echo 1 || echo 0)" "rc=$RC $OUT"
  unrecorded=$(sed -nE 's/^===== write (.*) \([a-z_-]+:[a-z_-]+ [0-9]+\) =====$/\1/p' <<<"$OUT" | grep gcloud | while read -r name; do
    grep -qF -- "+ record 'file $name' in $home/installed" <<<"$OUT" || echo "$name"
  done)
  ok "M42 its files are recorded for uninstall" "$([ -z "$unrecorded" ] && echo 1 || echo 0)" "$unrecorded"
  installed_gcloud() {
    installed_state
    block "$managed" "$plist" >"$prefix$plist"
    mkdir -p "$prefix$trees/1.2.3/sdk"
    printf '#!/bin/sh\nexec %s/1.2.3/sdk/bin/gcloud "$@"\n' "$trees" >"$prefix$launcher"
    put "$repo/host/broker-gcloud-update" /usr/local/sbin/broker-gcloud-update 755
    put "$repo/deploy/macos/$label.plist" "/Library/LaunchDaemons/$label.plist" 644
    printf '%s\n' "tree $trees" "file /usr/local/sbin/broker-gcloud-update" "file /Library/LaunchDaemons/$label.plist" "file /var/log/broker-gcloud-update.log" >>"$prefix$home/installed"
  }
  new_directory
  installed_gcloud
  OUT=$(with_gcloud); RC=$?
  ok "M43 a second run with it accepts its own gcloud and only fetches and reloads" \
    "$([ $RC = 0 ] && [ "$(changes "$OUT")" = '' ] && ! has "$OUT" '===== write' && ! has "$OUT" "rm -" && has "$OUT" '+ /usr/local/sbin/broker-gcloud-update' && echo 1 || echo 0)" "rc=$RC $OUT"
  OUT=$(fresh); RC=$?
  ok "M44 a later run without it unloads the job and takes the updater, the launcher and the copies away" \
    "$([ $RC = 0 ] && in_order "$OUT" "+ launchctl bootout system/$label" "+ rm -f /Library/LaunchDaemons/$label.plist" '+ rm -f /usr/local/sbin/broker-gcloud-update' "+ rm -f $launcher" "+ rm -rf $trees" && echo 1 || echo 0)" "rc=$RC $OUT"
  OUT=$(installer --uninstall --dry-run); RC=$?
  ok "M45 so does an uninstall, before it removes the folder they are in" "$([ $RC = 0 ] && in_order "$OUT" "+ launchctl bootout system/$label" "+ rm -f $launcher" "+ rm -rf $trees" "+ rmdir $lib" && echo 1 || echo 0)" "rc=$RC $OUT"
  printf '#!/bin/sh\nexec /opt/mine/gcloud "$@"\n' >"$prefix$launcher"
  OUT=$(fresh)$(installer --uninstall --dry-run)
  ok "M46 a gcloud that this installer did not make is never removed" "$(has "$OUT" "+ rm -rf $trees" && ! has "$OUT" "rm -f $launcher" && echo 1 || echo 0)" "$(grep 'rm -' <<<"$OUT")"
  gcloud_refused "M47 and --with-gcloud refuses to replace it" 'did not make'
  rm "$prefix$launcher"; ln -s /opt/mine/gcloud "$prefix$launcher"
  gcloud_refused "M48 nor will it replace a link" 'did not make'
  rm "$prefix$launcher"
  gcloud_refused "M49 it cannot be combined with --gcloud" 'cannot be used with --gcloud' --gcloud /bin/cat

  local unread="" key reader
  reader=$(find "$src/internal/config" -name '*.go' ! -name '*_test.go' -exec cat {} +)
  for key in $(plutil -extract EnvironmentVariables xml1 -o - "$repo/deploy/macos/dev.the-broker.daemon.plist" | sed -n 's|.*<key>\(.*\)</key>.*|\1|p'); do
    has "$reader" "\"$key\"" || unread+=" $key"
  done
  ok "M33 the plist sets only variables the daemon's config reads" "$([ -z "$unread" ] && echo 1 || echo 0)" "$unread"
  ok "M34 the plist template passes plutil" "$(yes_if plutil -lint "$repo/deploy/macos/dev.the-broker.daemon.plist")"

  OUT=$(PATH="$T/stub:/usr/bin:/bin" /bin/bash "$repo/deploy/install-daemon.sh" 2>&1); RC=$?
  ok "M35 the systemd installer refuses to run on macOS" "$([ $RC = 1 ] && has "$OUT" 'deploy/macos/install.sh' && echo 1 || echo 0)" "rc=$RC $OUT"

  finish 57
}

case $(uname -s) in
  Darwin) darwin_tests ;;
  Linux) linux_tests ;;
  *) echo "no tests for $(uname -s)" >&2; exit 2 ;;
esac
