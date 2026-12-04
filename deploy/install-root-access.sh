#!/usr/bin/env bash
set -euo pipefail

if [[ $EUID -ne 0 ]]; then
  echo "install-root-access: must run as root" >&2
  exit 1
fi

repo_root=$(realpath "$(dirname "$(realpath "$0")")/..")
case "$repo_root" in
  /srv/agent | /srv/agent/* | /home/agent | /home/agent/*)
    echo "install-root-access: refusing to install from agent-writable $repo_root; run from your own checkout" >&2
    exit 1
    ;;
esac

wrapper_dest=/usr/local/sbin/broker-sudo-exec
nr_api_dest=/usr/local/bin/nr-api
fragments=(broker-sudo agent-preapproved)
preapproved_argv=(/usr/bin/systemd-run --collect --unit=ts-restart --no-block /usr/bin/systemctl restart tailscaled.service)

install -o root -g root -m 0755 "$repo_root/host/broker-sudo-exec" "$wrapper_dest"
echo "installed $wrapper_dest"

# host/nr-api is site-specific and left out of the public copy.
if [[ -e "$repo_root/host/nr-api" ]]; then
  install -o root -g root -m 0755 "$repo_root/host/nr-api" "$nr_api_dest"
  echo "installed $nr_api_dest"
fi

for name in "${fragments[@]}"; do
  src="$repo_root/deploy/sudoers.d/$name"
  dest="/etc/sudoers.d/$name"
  staged=$(mktemp "/etc/sudoers.d/.$name.XXXXXX")
  install -o root -g root -m 0440 "$src" "$staged"
  if ! visudo -c -f "$staged"; then
    rm -f "$staged"
    echo "install-root-access: $src failed visudo; nothing installed for $name" >&2
    exit 1
  fi
  backup=""
  if [[ -e $dest ]]; then
    backup=$(mktemp "/etc/sudoers.d/.$name.prev.XXXXXX")
    cp -p "$dest" "$backup"
  fi
  mv -f "$staged" "$dest"
  if ! visudo -c; then
    if [[ -n $backup ]]; then mv -f "$backup" "$dest"; else rm -f "$dest"; fi
    echo "install-root-access: full sudoers check failed after adding $name; rolled back" >&2
    exit 1
  fi
  if [[ -n $backup ]]; then rm -f "$backup"; fi
  echo "installed $dest"
done

cd /
failures=0
probe() {
  local label=$1 want=$2 rc=0
  shift 2
  "$@" >/dev/null 2>&1 || rc=$?
  if [[ $want == ok && $rc -eq 0 ]] || [[ $want == fail && $rc -ne 0 ]] || [[ $want == "$rc" ]]; then
    echo "PASS $label (rc=$rc)"
  else
    echo "FAIL $label (rc=$rc, wanted $want)"
    failures=$((failures + 1))
  fi
}

probe "agent may run the preapproved tailscaled restart" ok runuser -u agent -- sudo -n -l "${preapproved_argv[@]}"
probe "agent may not run a near-miss unit name" fail runuser -u agent -- sudo -n -l /usr/bin/systemd-run --collect --unit=x --no-block /usr/bin/systemctl restart tailscaled.service
probe "agent may not run arbitrary commands" fail runuser -u agent -- sudo -n -l /usr/bin/id
probe "agentrun may not reach the wrapper" fail runuser -u agentrun -- sudo -n -l "$wrapper_dest"
probe "operator may run the wrapper" ok runuser -u operator -- sudo -n -l "$wrapper_dest"
probe "wrapper allows id -u" 0 "$wrapper_dest" --check -- id -u
probe "wrapper refuses a shell" 3 "$wrapper_dest" --check -- bash -c id
probe "wrapper refuses /etc/sudoers" 3 "$wrapper_dest" --check -- cat /etc/sudoers
[[ ! -e "$repo_root/host/nr-api" ]] || probe "nr-api rejects a bare invocation" 2 "$nr_api_dest"

installed=("$wrapper_dest")
[[ ! -e "$repo_root/host/nr-api" ]] || installed+=("$nr_api_dest")
sha256sum "${installed[@]}" "${fragments[@]/#//etc/sudoers.d/}"

if [[ $failures -gt 0 ]]; then
  echo "install-root-access: $failures probe(s) FAILED" >&2
  exit 1
fi
echo "install-root-access: all probes passed"
