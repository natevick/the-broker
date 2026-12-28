#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
T=$(cd "$(mktemp -d)" && pwd -P)
trap 'rm -rf "$T"' EXIT
LIB=/usr/local/lib/the-broker

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }
is() { ok "$1" "$([ "$2" = "$3" ] && echo 1 || echo 0)" "got: $2"; }

mkdir "$T/lib"
printf '#!/bin/sh\nprintf "adapter"; printf " [%%s]" "$@"; echo\necho "home=$HOME socket=${BROKER_REX_SOCKET:-} path=$PATH"\n' > "$T/lib/broker-rex-adapter"
printf '#!/bin/sh\nprintf "sudo"; printf " [%%s]" "$@"; echo\n' > "$T/sudo"
sed "s#$LIB#$T/lib#; s#/usr/bin/sudo#$T/sudo#" host/broker-rex-panel > "$T/lib/broker-rex"
sed "s#$LIB#$T/lib#" host/broker-rex-bridge > "$T/lib/broker-rex-bridge"
chmod 755 "$T/sudo" "$T/lib"/*
panel() { SUDO_USER=person "$T/lib/broker-rex" "$@" 2>&1 | head -1; }
bridge() { HOME=/nonexistent BROKER_REX_SOCKET=/elsewhere PATH="$T/evil:$PATH" "$T/lib/broker-rex-bridge" "$@" 2>&1; }
refused() { local out rc; out=$(bridge "$@"); rc=$?; [ $rc = 2 ] && ! grep -q adapter <<<"$out"; }
mkdir "$T/evil"

BLOCK=block:00000000-0000-7000-8000-000000000001
via="sudo [-n] [-u] [person] [--] [$T/lib/broker-rex-bridge]"
is "the panel lists sessions through the bridge" "$(panel agent list)" "$via [agent] [list]"
is "it lists workspaces through the bridge" "$(panel workspace list)" "$via [workspace] [list]"
is "it switches to a session through the bridge" "$(panel agent focus "$BLOCK" --platform macos)" "$via [agent] [focus] [$BLOCK] [--platform] [macos]"
is "it goes back through the bridge" "$(panel agent back --client client:1)" "$via [agent] [back] [--client] [client:1]"
is "it reports its status itself, since that only writes to its own terminal" "$(panel pane report-agent "$BLOCK" --state idle)" "adapter [pane] [report-agent] [$BLOCK] [--state] [idle]"
is "a command the bridge does not know stays with the panel's own user" "$(panel agent start x)" "adapter [agent] [start] [x]"
OUT=$(env -u SUDO_USER "$T/lib/broker-rex" agent list 2>&1); RC=$?
ok "started without sudo it says what to do" "$([ $RC != 0 ] && grep -q 'start the panel with sudo from your own account' <<<"$OUT" && echo 1 || echo 0)" "$OUT"

home=$(eval "echo ~$(id -un)")
is "the bridge runs the adapter on the account's own rex, whatever the caller's environment says" \
  "$(bridge agent list)" "$(printf 'adapter [agent] [list]\nhome=%s socket=%s/Library/Application Support/rex/server.sock path=/usr/bin:/bin' "$home" "$home")"
is "arguments reach the adapter unchanged" "$(bridge agent focus 'a b' '$(id)' '*' | head -1)" 'adapter [agent] [focus] [a b] [$(id)] [*]'

let_through=""
while IFS= read -r line; do
  IFS='|' read -r -a args <<<"$line"
  refused ${args[@]+"${args[@]}"} || let_through+=" ($line)"
done <<'LIST'

agent
agent|start|x
agent|prompt|x|text
agent|attach|x
agent|list-all
agent list
agent list|x
agent|list |x
pane|read|x
pane|process-info|x
pane|report-agent|x
workspace|create
ios|select|x
machine|list|--json
rpc-stdin
--version
--machine|agent|agent|list
--machine=agent|agent|list
|agent|list
LIST
ok "the bridge refuses every other command, and every other machine" "$([ -z "$let_through" ] && echo 1 || echo 0)" "$let_through"

known=$(sed -n 's/^\tregister("\([^"]*\)".*/\1/p' rex/*.go | sort)
ok "every adapter command is either one of the four or refused above" \
  "$([ "$known" = "$(printf '%s\n' 'agent attach' 'agent back' 'agent focus' 'agent list' 'agent prompt' 'agent start' 'ios select' 'machine list' 'pane process-info' 'pane read' 'pane release-agent' 'pane report-agent' 'workspace create' 'workspace list')" ] && echo 1 || echo 0)" "$known"

rule() { BROKER_USER=operator BROKER_REX_USER=$1 bash deploy/install-root-access.sh --print-rex-sudoers Darwin 2>&1; }
is "the sudo rule names one user and one program, and lets no variable through" "$(rule jo.Doe)" "operator ALL=(jo.Doe) NOPASSWD: $LIB/broker-rex-bridge"
loose=""
for name in ALL root ADMINS '#0' '%admin' 'a b' 'a,root' '-x' '!x' ''; do
  OUT=$(rule "$name") && loose+=" '$name'"
done
ok "a name that sudo would read as anything but one ordinary user is refused" "$([ -z "$loose" ] && echo 1 || echo 0)" "$loose"
if command -v visudo >/dev/null 2>&1; then
  ok "visudo accepts the rule" "$(rule jo.Doe | visudo -c -f - >/dev/null 2>&1 && echo 1 || echo 0)"
else
  ok "visudo is not installed here, so the rule is checked by shape only" 1
fi

EXPECTED=14
PEER=${BROKER_TEST_PEER_USER:-}
if [ "$(uname -s)" = Darwin ] && [ -n "$PEER" ]; then
  EXPECTED=20
  mkdir -p "$T/repo/bin" "$T/root/var/db/the-broker" "$T/root$LIB" "$T/root/etc/sudoers.d"
  cp -R deploy host tools "$T/repo/"
  cp policy.example.yaml "$T/repo/"
  cat /usr/bin/true > "$T/repo/bin/broker-rex"
  installed="$T/root/var/db/the-broker/installed"
  dry() { DRY_RUN_PREFIX=$T/root /bin/bash "$T/repo/deploy/macos/install.sh" --dry-run --example-policy --agent "$PEER" --binary /usr/bin/true --tui /usr/bin/true --op /usr/bin/true --gh /usr/bin/true "$@" 2>&1; }
  : > "$installed"
  OUT=$(dry); RC=$?
  ok "without --rex-user the installer adds no rule and no adapter" "$([ $RC = 0 ] && ! grep -q 'broker-rex\|REX_BLOCK' <<<"$OUT" && echo 1 || echo 0)" "rc=$RC $(grep 'broker-rex\|refus\|REX_BLOCK' <<<"$OUT" | head -3)"
  OUT=$(dry --rex-user "$(id -un)"); RC=$?
  missing=""
  for line in "===== write $LIB/broker-rex (root:wheel 0755) =====" "===== write $LIB/broker-rex-bridge (root:wheel 0755) =====" \
    "===== write $LIB/broker-rex-adapter (root:wheel 0755) =====" "===== write /etc/sudoers.d/broker-rex (root:wheel 0440) =====" \
    "operator ALL=($(id -un)) NOPASSWD: $LIB/broker-rex-bridge" "+ record 'file /etc/sudoers.d/broker-rex' in /var/db/the-broker/installed" \
    "+ record 'file $LIB/broker-rex-adapter' in /var/db/the-broker/installed" \
    "  approve     sudo -H -u operator env BROKER_APPROVE_SOCKET=/var/db/the-broker/run/approve.sock REX_BLOCK=\"\$REX_BLOCK\" $LIB/broker-approve"; do
    grep -qxF -- "$line" <<<"$OUT" || missing+=" [$line]"
  done
  ok "with it the installer writes the rule and the three files, records them, and prints the command that passes the pane" "$([ $RC = 0 ] && [ -z "$missing" ] && echo 1 || echo 0)" "rc=$RC$missing"
  OUT=$(dry --rex-user "$PEER"); RC=$?
  ok "the agent cannot be the rex user" "$([ $RC != 0 ] && grep -q 'cannot be the agent. Nothing was changed' <<<"$OUT" && echo 1 || echo 0)" "$OUT"
  OUT=$(dry --rex-user daemon); RC=$?
  ok "nor can a system user" "$([ $RC != 0 ] && grep -q "'daemon' is not a login user. Nothing was changed" <<<"$OUT" && echo 1 || echo 0)" "$OUT"
  echo "file /etc/sudoers.d/broker-rex" > "$installed"
  touch "$T/root/etc/sudoers.d/broker-rex" "$T/root$LIB/broker-rex"
  OUT=$(dry)
  ok "a later run without it takes the rule away, and leaves a file it did not install" "$(grep -qxF '+ rm -f /etc/sudoers.d/broker-rex' <<<"$OUT" && ! grep -q "rm -f $LIB/broker-rex" <<<"$OUT" && echo 1 || echo 0)" "$(grep 'rm -f' <<<"$OUT")"
  rm "$T/repo/bin/broker-rex"
  OUT=$(dry --rex-user "$(id -un)"); RC=$?
  ok "an adapter that is not built is refused before anything changes" "$([ $RC != 0 ] && grep -q 'bin/broker-rex; build it with .* Nothing was changed' <<<"$OUT" && echo 1 || echo 0)" "$OUT"
else
  echo "SKIP: the installer's dry run needs macOS and BROKER_TEST_PEER_USER"
fi

echo "$n assertions executed (expected $EXPECTED), $failed failed"
[ "$failed" = 0 ] && [ "$n" = "$EXPECTED" ]
