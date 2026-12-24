#!/bin/sh
# Replace rwx, gog and himalaya with fresh root-owned copies of verified
# releases, and install the daily root updater.
# Run from the broker checkout: sudo sh deploy/install-tool-updates.sh
# Pins are today's verified versions (gog moves 0.11.0 -> 0.45.0). Fresh files
# are written and swapped in, so a write handle on the old file gains nothing.
set -eu
if [ "$(uname -s)" = Darwin ]; then
  echo "install-tool-updates: the daily updater is a systemd service and timer. macOS needs a launchd job instead, which is migration task T15. Nothing was changed." >&2
  exit 1
fi
repo_root=$(cd "$(dirname "$0")/.." && pwd)
backup=/var/backups/agent-tools-$(date +%Y%m%d%H%M%S)
install -d -m 0700 "$backup"
for tool in rwx gog himalaya; do
  [ -e "/usr/local/bin/$tool" ] && cp -p "/usr/local/bin/$tool" "$backup/$tool"
done
install -o root -g root -m 0755 "$repo_root/host/agent-tool-update" /usr/local/sbin/agent-tool-update
install -o root -g root -m 0644 "$repo_root/deploy/agent-tool-update.service" /etc/systemd/system/agent-tool-update.service
install -o root -g root -m 0644 "$repo_root/deploy/agent-tool-update.timer" /etc/systemd/system/agent-tool-update.timer
systemctl daemon-reload
systemd-run --wait --pipe --collect -p ProtectSystem=strict -p ReadWritePaths=/usr/local/bin -p StateDirectory=agent-tool-update -p PrivateTmp=yes -p NoNewPrivileges=yes \
  /usr/local/sbin/agent-tool-update --pin rwx=3.36.1 --pin himalaya=1.2.0 --pin gog=0.45.0
stat -c '%U:%G %a %n' /usr/local/bin/rwx /usr/local/bin/gog /usr/local/bin/himalaya
systemctl enable --now agent-tool-update.timer
systemctl list-timers agent-tool-update.timer --no-pager | head -3
echo "previous binaries backed up in $backup"
