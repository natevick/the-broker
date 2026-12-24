#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }
yes_if() { if "$@" >/dev/null 2>&1; then echo 1; else echo 0; fi; }
rules() { grep -vE '^[[:space:]]*(#|$)' "$1"; }
key() { grep -E "^$2=" "$1" | cut -d= -f2-; }
count_key() { grep -cE "^$2=" "$1"; }

PRE=deploy/sudoers.d/agent-preapproved
BS=deploy/sudoers.d/broker-sudo
ROOTINST=deploy/install-root-access.sh
TOOLINST=deploy/install-tool-updates.sh

ok "S1: agent-preapproved holds exactly one rule" "$([ "$(rules "$PRE" | wc -l | tr -d ' ')" = 1 ] && echo 1 || echo 0)" "$(rules "$PRE")"
ok "S1b: that rule is for the agent user, as root, with no password" "$(yes_if grep -qE '^agent ALL=\(root\) NOPASSWD: ' "$PRE")"
ok "S1c: the rule pins the whole argv, including the unit name and the restart target" "$([ "$(rules "$PRE")" = 'agent ALL=(root) NOPASSWD: /usr/bin/systemd-run --collect --unit\=ts-restart --no-block /usr/bin/systemctl restart tailscaled.service' ] && echo 1 || echo 0)" "$(rules "$PRE")"
ok "S1d: the rule has no wildcard, no ALL command, no second command after a comma" "$(rules "$PRE" | sed 's/^agent ALL=(root) NOPASSWD://' | grep -qE '[*,]|\bALL\b' && echo 0 || echo 1)"
ok "S1e: the installer's probe argv is the same command the fragment grants" "$(yes_if grep -qF 'preapproved_argv=(/usr/bin/systemd-run --collect --unit=ts-restart --no-block /usr/bin/systemctl restart tailscaled.service)' "$ROOTINST")"

ok "S2: broker-sudo holds exactly one rule" "$([ "$(rules "$BS" | wc -l | tr -d ' ')" = 1 ] && echo 1 || echo 0)" "$(rules "$BS")"
ok "S2b: it lets the broker user run only the installed wrapper, as root, with no password" "$([ "$(rules "$BS")" = 'operator ALL=(root) NOPASSWD: /usr/local/sbin/broker-sudo-exec' ] && echo 1 || echo 0)" "$(rules "$BS")"
ok "S2c: the installer copies the wrapper to the path the fragment names" "$(yes_if grep -qF 'wrapper_dest=/usr/local/sbin/broker-sudo-exec' "$ROOTINST")"
ok "S2d: neither fragment names the runner user or the agent as a grantee of the wrapper" "$(rules "$BS" | grep -qE '^(agent|agentrun) ' && echo 0 || echo 1)"

if command -v visudo >/dev/null 2>&1; then
  ok "S3: visudo accepts the agent-preapproved fragment" "$(yes_if visudo -cf "$PRE")"
  ok "S3b: visudo accepts the broker-sudo fragment" "$(yes_if visudo -cf "$BS")"
else
  ok "S3: visudo is not installed here, so the fragments are checked by shape only" 1
  ok "S3b: the broker-sudo fragment is checked by shape only" 1
fi

ok "I1: install-root-access refuses to run unless root, before touching anything" "$(sed -n '1,/^fi$/p' "$ROOTINST" | grep -qE 'EUID -ne 0' && echo 1 || echo 0)"
ok "I1b: it refuses to install from an agent-writable checkout" "$(yes_if grep -qE '^  /srv/agent \| /srv/agent/\* \| /home/agent \| /home/agent/\*\)' "$ROOTINST")"
ok "I1c: it validates each fragment with visudo before and after moving it into place, and rolls back" "$([ "$(grep -c 'visudo -c' "$ROOTINST")" = 2 ] && grep -q 'rolled back' "$ROOTINST" && echo 1 || echo 0)"
ok "I1d: it installs fragments mode 0440 and the wrapper root-owned 0755" "$(grep -q 'install -o root -g root -m 0440' "$ROOTINST" && grep -q 'install -o root -g root -m 0755 "$repo_root/host/broker-sudo-exec"' "$ROOTINST" && echo 1 || echo 0)"
ok "I1e: it probes that the agent and runner users cannot reach the wrapper and that the wrapper refuses a shell" "$(grep -q 'agentrun may not reach the wrapper' "$ROOTINST" && grep -q 'wrapper refuses a shell' "$ROOTINST" && grep -q 'agent may not run arbitrary commands' "$ROOTINST" && echo 1 || echo 0)"
LINUX_FRAGMENTS=$(sed -n 's/^fragments=(\(.*\))$/\1/p' "$ROOTINST")
ok "I1i: on Linux it installs the rule for brokered commands before broker-runner, which replaces a host's wider rule of that name" "$(case " $LINUX_FRAGMENTS " in *" broker-exec broker-runner "*) echo 1;; *) echo 0;; esac)" "$LINUX_FRAGMENTS"
SUDO_BIN=$(mktemp -d)
exec_rules_with() {
  printf '#!/bin/sh\necho "%s"\n' "$1" >"$SUDO_BIN/sudo"
  chmod +x "$SUDO_BIN/sudo"
  PATH="$SUDO_BIN:$PATH" bash "$ROOTINST" --print-exec-sudoers "$2"
}
EXEC_RULE='operator ALL=(agentrun) NOPASSWD:SETENV: /usr/local/bin/broker-umask-exec
Defaults>agentrun always_set_home'
NO_LOG='Defaults!/usr/local/bin/broker-umask-exec !log_allowed, !log_denied'
ok "I1j: classic sudo logs the values it is given, so the rule turns its log off for brokered commands" "$([ "$(exec_rules_with 'Sudo version 1.9.15p5' Linux)" = "$EXEC_RULE
$NO_LOG" ] && echo 1 || echo 0)"
ok "I1l: sudo-rs logs no values and refuses that setting, so the rule leaves it out" "$([ "$(exec_rules_with 'sudo-rs 0.2.13' Linux)" = "$EXEC_RULE" ] && echo 1 || echo 0)"
ok "I1m: on macOS the setting is always there" "$(exec_rules_with 'sudo-rs 0.2.13' Darwin | grep -qxF "$NO_LOG" && echo 1 || echo 0)"
rm -rf "$SUDO_BIN"
ok "I1k: it probes that rule on both systems" "$([ "$(grep -c 'may run brokered commands as' "$ROOTINST")" = 2 ] && echo 1 || echo 0)"
ok "I1f: it exits non-zero when any probe failed" "$(grep -qE 'failures -gt 0' "$ROOTINST" && echo 1 || echo 0)"
if [ "$(id -u)" != 0 ]; then
  OUT=$(bash "$ROOTINST" 2>&1); RC=$?
  ok "I1g: run as a non-root user it exits 1 saying it must run as root" "$([ "$RC" = 1 ] && [ "$OUT" = "install-root-access: must run as root" ] && echo 1 || echo 0)" "rc=$RC $OUT"
else
  ok "I1g: running as root here, so the non-root refusal is checked by its source only" "$(yes_if grep -qF 'must run as root' "$ROOTINST")"
fi
ok "I1h: every file the installer copies exists in the checkout" "$(for f in host/broker-sudo-exec deploy/sudoers.d/broker-sudo deploy/sudoers.d/agent-preapproved; do [ -f "$f" ] || { echo "missing $f" >&2; exit 1; }; done; echo 1)"

ok "I2: install-tool-updates stops on the first error" "$(yes_if grep -qE '^set -eu$' "$TOOLINST")"
ok "I2b: it installs the updater, service and timer root-owned from files that exist" "$(for f in host/agent-tool-update deploy/agent-tool-update.service deploy/agent-tool-update.timer; do [ -f "$f" ] && grep -q "$f" "$TOOLINST" || exit 1; done; grep -c 'install -o root -g root' "$TOOLINST" | grep -qx 3 && echo 1 || echo 0)"
ok "I2c: it backs the old binaries up into a 0700 directory before replacing them" "$(grep -q 'install -d -m 0700 "$backup"' "$TOOLINST" && grep -q 'cp -p "/usr/local/bin/$tool" "$backup/$tool"' "$TOOLINST" && echo 1 || echo 0)"
ok "I2d: it pins the first run to named versions of rwx, himalaya and gog under the same sandbox as the unit" "$(grep -q -- '--pin rwx=' "$TOOLINST" && grep -q -- '--pin himalaya=' "$TOOLINST" && grep -q -- '--pin gog=' "$TOOLINST" && grep -q 'ProtectSystem=strict' "$TOOLINST" && grep -q 'NoNewPrivileges=yes' "$TOOLINST" && echo 1 || echo 0)"
ok "I2e: it enables the timer last" "$([ "$(grep -n 'systemctl enable --now agent-tool-update.timer' "$TOOLINST" | cut -d: -f1)" -gt "$(grep -n 'systemd-run --wait' "$TOOLINST" | cut -d: -f1)" ] && echo 1 || echo 0)"

SVC=deploy/agent-tool-update.service
TMR=deploy/agent-tool-update.timer
ok "U1: the update unit is a oneshot that runs the installed updater" "$([ "$(key "$SVC" Type)" = oneshot ] && [ "$(key "$SVC" ExecStart)" = /usr/local/sbin/agent-tool-update ] && echo 1 || echo 0)"
for pair in NoNewPrivileges=yes PrivateTmp=yes ProtectSystem=strict ProtectHome=yes ProtectKernelTunables=yes ProtectKernelModules=yes ProtectControlGroups=yes RestrictSUIDSGID=yes PrivateDevices=yes RestrictNamespaces=yes LockPersonality=yes StateDirectoryMode=0700 UMask=0022; do
  ok "U1: the update unit sets $pair" "$([ "$(key "$SVC" "${pair%%=*}")" = "${pair#*=}" ] && echo 1 || echo 0)"
done
ok "U1b: the update unit can write only /usr/local/bin and its own state directory" "$([ "$(key "$SVC" ReadWritePaths)" = /usr/local/bin ] && [ "$(key "$SVC" StateDirectory)" = agent-tool-update ] && echo 1 || echo 0)"
ok "U1c: the update unit's capability bounding set has no CAP_SYS_ADMIN and no CAP_NET_ADMIN" "$(key "$SVC" CapabilityBoundingSet | grep -qE 'SYS_ADMIN|NET_ADMIN|SYS_PTRACE' && echo 0 || echo 1)"
ok "U1d: the update unit filters syscalls and limits address families to inet, inet6 and unix" "$([ "$(key "$SVC" SystemCallFilter)" = @system-service ] && [ "$(key "$SVC" RestrictAddressFamilies)" = 'AF_INET AF_INET6 AF_UNIX' ] && echo 1 || echo 0)"
ok "U2: the timer fires daily, with jitter, and catches up after downtime" "$([ "$(key "$TMR" OnCalendar)" = daily ] && [ "$(key "$TMR" RandomizedDelaySec)" = 1h ] && [ "$(key "$TMR" Persistent)" = true ] && echo 1 || echo 0)"
ok "U2b: the timer is wanted by timers.target" "$([ "$(key "$TMR" WantedBy)" = timers.target ] && echo 1 || echo 0)"

BROKER=deploy/the-broker.service
WEB=deploy/broker-web.service
ok "U3: the broker unit runs as the broker user, in the agent-share group, from its checkout" "$([ "$(key "$BROKER" User)" = operator ] && [ "$(key "$BROKER" Group)" = agentshare ] && [ "$(key "$BROKER" WorkingDirectory)" = /home/operator/the-broker ] && echo 1 || echo 0)"
ok "U3b: the broker unit puts the socket in a 0750 runtime directory and restarts on failure" "$([ "$(grep -c '^Environment=BROKER_SOCKET=/run/the-broker/exec.sock$' "$BROKER")" = 1 ] && [ "$(key "$BROKER" RuntimeDirectory)" = the-broker ] && [ "$(key "$BROKER" RuntimeDirectoryMode)" = 0750 ] && [ "$(key "$BROKER" Restart)" = on-failure ] && echo 1 || echo 0)"
ok "U3c: the broker unit runs the installed daemon" "$([ "$(key "$BROKER" ExecStart)" = /usr/local/lib/the-broker/the-broker ] && echo 1 || echo 0)"
ok "U4: the web unit runs as the broker user, reads its env file from the broker user's config, and serves" "$([ "$(key "$WEB" User)" = operator ] && [ "$(key "$WEB" EnvironmentFile)" = /home/operator/.config/broker-web/env ] && [ "$(key "$WEB" ExecStart)" = '/home/operator/the-broker/bin/broker-web serve' ] && echo 1 || echo 0)"
ok "U4b: the web unit is sandboxed and starts after the broker and tailscaled" "$([ "$(key "$WEB" NoNewPrivileges)" = yes ] && [ "$(key "$WEB" PrivateTmp)" = yes ] && [ "$(key "$WEB" ProtectSystem)" = full ] && grep -E '^After=' "$WEB" | grep -q 'the-broker.service' && grep -E '^After=' "$WEB" | grep -q 'tailscaled.service' && echo 1 || echo 0)"
ok "U4c: neither long-running unit grants itself capabilities or runs as root" "$(grep -hE '^(User=root|AmbientCapabilities=|CapabilityBoundingSet=)' "$BROKER" "$WEB" | grep -q . && echo 0 || echo 1)"

EXPECTED=54
echo
echo "$n assertions executed (expected $EXPECTED), $failed failed"
[ "$n" = "$EXPECTED" ] || { echo "HARNESS DEFECT: assertion count mismatch"; exit 2; }
[ "$failed" = "0" ] || exit 1
