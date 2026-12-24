#!/usr/bin/env bash
set -euo pipefail

dry_run=""
[[ ${DRY_RUN:-} != 1 ]] || dry_run=1

if [[ $EUID -ne 0 && ${1:-} != --print-*-sudoers && -z $dry_run ]]; then
  echo "install-root-access: must run as root" >&2
  exit 1
fi

os=$(/usr/bin/uname -s)
prefix=""
[[ -z $dry_run || $EUID -eq 0 ]] || prefix=${DRY_RUN_PREFIX:-}
if [[ ${1:-} == --print-*-sudoers ]]; then
  os=${2:-$os}
elif [[ $os == Darwin && $EUID -eq 0 ]]; then
  PATH=/usr/bin:/bin:/usr/sbin:/sbin
fi

if [[ $os == Darwin ]]; then
  broker_user=${BROKER_USER:-operator}
  runner_user=${BROKER_RUNNER_USER:-agentrun}
  agent_user=${BROKER_AGENT_USER:-agent}
  rex_user=${BROKER_REX_USER:-}
  for user in "$broker_user" "$runner_user" "$agent_user" ${rex_user:+"$rex_user"}; do
    if [[ ! $user =~ ^[a-z_][a-zA-Z0-9._-]*$ || $user == root ]]; then
      echo "install-root-access: '$user' is not a usable user name" >&2
      exit 1
    fi
  done
else
  broker_user=$(awk '!/^[[:space:]]*(#|$)/ { print $1; exit }' "$(dirname "$0")/sudoers.d/broker-sudo")
  runner_user=agentrun
fi

runner_rule() {
  local commands="/bin/sh, /bin/rm"
  [[ $os != Darwin ]] || commands="$commands, /usr/bin/getconf DARWIN_USER_TEMP_DIR"
  printf '%s ALL=(%s) NOPASSWD:SETENV: %s\n' "$broker_user" "$runner_user" "$commands"
}

sudo_logs_values() {
  [[ $os == Darwin || $(sudo -V 2>/dev/null) != sudo-rs* ]]
}

exec_rule() {
  local wrapper=/usr/local/bin/broker-umask-exec
  printf '%s ALL=(%s) NOPASSWD:SETENV: %s\n' "$broker_user" "$runner_user" "$wrapper"
  printf 'Defaults>%s always_set_home\n' "$runner_user"
  if sudo_logs_values; then
    printf 'Defaults!%s !log_allowed, !log_denied\n' "$wrapper"
  fi
}

rex_rule() {
  printf '%s ALL=(%s) NOPASSWD: %s\n' "$broker_user" "${rex_user:?BROKER_REX_USER is not set}" /usr/local/lib/the-broker/broker-rex-bridge
}

render() {
  case $1 in
    broker-sudo) sed "s/^[^#[:space:]]* ALL=/$broker_user ALL=/" "$repo_root/deploy/sudoers.d/broker-sudo" ;;
    agent-preapproved) cat "$repo_root/deploy/sudoers.d/agent-preapproved" ;;
    broker-runner) runner_rule ;;
    broker-exec) exec_rule ;;
    broker-rex) rex_rule ;;
  esac
}

repo_root=$(realpath "$(dirname "$(realpath "$0")")/..")

case ${1:-} in
  --print-runner-sudoers)
    render broker-runner
    exit 0
    ;;
  --print-exec-sudoers)
    render broker-exec
    exit 0
    ;;
  --print-rex-sudoers)
    render broker-rex
    exit 0
    ;;
  --print-broker-sudoers)
    render broker-sudo
    exit 0
    ;;
esac

if [[ -n $dry_run && $os != Darwin ]]; then
  echo "install-root-access: DRY_RUN is for macOS only. Nothing was changed." >&2
  exit 1
fi

case "$repo_root" in
  /srv/agent | /srv/agent/* | /home/agent | /home/agent/*)
    echo "install-root-access: refusing to install from agent-writable $repo_root; run from your own checkout" >&2
    exit 1
    ;;
esac

wrapper_dest=/usr/local/sbin/broker-sudo-exec
nr_api_dest=/usr/local/bin/nr-api
fragments=(broker-sudo agent-preapproved broker-exec broker-runner)
preapproved_argv=(/usr/bin/systemd-run --collect --unit=ts-restart --no-block /usr/bin/systemctl restart tailscaled.service)

run() {
  if [[ -n $dry_run ]]; then
    printf '+'
    printf ' %q' "$@"
    printf '\n'
  else
    "$@"
  fi
}

show() {
  echo "===== write $1 ($2) ====="
  cat "$3"
  echo "===== end $1 ====="
}

unchanged() {
  local facts
  [[ $os == Darwin && -f $prefix$2 ]] && cmp -s "$1" "$prefix$2" || return 1
  if [[ -n $prefix ]]; then
    facts=$(uid_mode "$prefix$2")
    [[ ${facts#* } == "$3" || ${facts#* } == "0$3" ]]
  else
    facts=$(uid_mode "$2")
    [[ $facts == "0 $3" || $facts == "0 0$3" ]]
  fi
}

uid_mode() {
  if [[ $os == Darwin ]]; then
    /usr/bin/stat -f '%u %Mp%Lp' "$1"
  else
    stat -c '%u %a' "$1"
  fi
}

acl_grants_write() {
  local listing
  [[ $os == Darwin ]] || return 1
  listing=$(/bin/ls -lde "$1") || return 0
  grep -Eq '^ *[0-9]+: .* allow .*(write|append|add_file|add_subdirectory|delete|chown)' <<<"$listing"
}

untrusted() {
  local path=$1 uid perm
  read -r uid perm <<<"$(uid_mode "$path")"
  [[ -n $uid && -n $perm ]] || { echo "the owner and mode of $path cannot be read"; return 0; }
  perm=$((8#$perm))
  [[ $trusted_uids != *" $uid "* ]] && { echo "$path is owned by uid $uid"; return 0; }
  acl_grants_write "$path" && { echo "$path has an access control list that grants write access"; return 0; }
  if (( perm & 022 )); then
    [[ -d $path && $uid -eq 0 ]] && (( perm & 01000 )) && return 1
    echo "$path is group- or world-writable"
    return 0
  fi
  return 1
}

require_trusted() {
  local path problem
  path=$(realpath "$1")
  while :; do
    if problem=$(untrusted "$path"); then
      echo "install-root-access: refusing to install: $problem. Nothing was changed." >&2
      exit 1
    fi
    [[ $path == / ]] && break
    path=$(dirname "$path")
  done
}

nearest_existing() {
  local path=$1
  while [[ ! -e $path ]]; do path=$(dirname "$path"); done
  echo "$path"
}

if [[ $os == Darwin ]]; then
  for user in "$broker_user" "$runner_user" "$agent_user"; do
    if [[ -z $dry_run ]] && ! id -u "$user" >/dev/null 2>&1; then
      echo "install-root-access: there is no user '$user'. Create it first (migration task T15), or name it with BROKER_USER, BROKER_RUNNER_USER or BROKER_AGENT_USER. Nothing was changed." >&2
      exit 1
    fi
  done
  trusted_uids=" 0 ${SUDO_UID:-} "
  [[ -z $dry_run ]] || trusted_uids+="$EUID "
  for source in "$repo_root/host/broker-sudo-exec" "$repo_root/deploy/sudoers.d/broker-sudo" "$repo_root/host/nr-api"; do
    [[ ! -e $source ]] || require_trusted "$source"
  done
  trusted_uids=" 0 "
  for directory in /usr/local/sbin /usr/local/bin /etc/sudoers.d; do
    require_trusted "$(nearest_existing "$directory")"
  done
  fragments=(broker-sudo broker-exec broker-runner ${rex_user:+broker-rex})

  install() {
    local args=() previous="" arg
    for arg in "$@"; do
      [[ $previous != -g || $arg != root ]] || arg=wheel
      args+=("$arg")
      previous=$arg
    done
    run /usr/bin/install "${args[@]}"
  }

  for directory in /usr/local/sbin /usr/local/bin; do
    [[ -d $prefix$directory ]] || install -d -o root -g root -m 0755 "$directory"
  done
fi

if [[ -n $dry_run ]]; then
  built="<built>"
else
  built=$(mktemp -d /etc/sudoers.d/.built.XXXXXX)
  trap 'rm -rf "$built"' EXIT
  for name in broker-sudo agent-preapproved broker-runner broker-exec ${rex_user:+broker-rex}; do
    render "$name" > "$built/$name"
  done
fi

put_program() {
  if unchanged "$1" "$2" 755; then
    echo "unchanged $2"
    return
  fi
  install -o root -g root -m 0755 "$1" "$2"
  if [[ -n $dry_run ]]; then
    show "$2" "root:wheel 0755" "$1"
  else
    echo "installed $2"
  fi
}

if [[ $os == Darwin ]]; then
  put_program "$repo_root/host/broker-sudo-exec" "$wrapper_dest"
else
  install -o root -g root -m 0755 "$repo_root/host/broker-sudo-exec" "$wrapper_dest"
  echo "installed $wrapper_dest"
fi

# host/nr-api is site-specific and left out of the public copy.
if [[ -e "$repo_root/host/nr-api" && $os == Darwin ]]; then
  put_program "$repo_root/host/nr-api" "$nr_api_dest"
elif [[ -e "$repo_root/host/nr-api" ]]; then
  install -o root -g root -m 0755 "$repo_root/host/nr-api" "$nr_api_dest"
  echo "installed $nr_api_dest"
fi

for name in "${fragments[@]}"; do
  src="$built/$name"
  dest="/etc/sudoers.d/$name"
  if [[ -n $dry_run ]]; then
    if [[ -f $prefix$dest ]] && unchanged <(render "$name") "$dest" 440; then
      echo "unchanged $dest"
      continue
    fi
    staged="/etc/sudoers.d/.$name.staged"
  else
    if unchanged "$src" "$dest" 440; then
      echo "unchanged $dest"
      continue
    fi
    staged=$(mktemp "/etc/sudoers.d/.$name.XXXXXX")
  fi
  install -o root -g root -m 0440 "$src" "$staged"
  [[ -z $dry_run ]] || show "$dest" "root:wheel 0440" <(render "$name")
  if ! run visudo -c -f "$staged"; then
    rm -f "$staged"
    echo "install-root-access: the $name fragment failed visudo; nothing installed for it" >&2
    exit 1
  fi
  backup=""
  if [[ -e $prefix$dest ]]; then
    if [[ -n $dry_run ]]; then
      backup="/etc/sudoers.d/.$name.prev"
    else
      backup=$(mktemp "/etc/sudoers.d/.$name.prev.XXXXXX")
    fi
    run cp -p "$dest" "$backup"
  fi
  run mv -f "$staged" "$dest"
  if ! run visudo -c; then
    if [[ -n $backup ]]; then mv -f "$backup" "$dest"; else rm -f "$dest"; fi
    echo "install-root-access: full sudoers check failed after adding $name; rolled back" >&2
    exit 1
  fi
  if [[ -n $backup ]]; then run rm -f "$backup"; fi
  [[ -n $dry_run ]] || echo "installed $dest"
done

if [[ -n $dry_run ]]; then
  echo "install-root-access: dry run; after a real install it probes what $agent_user, $runner_user and $broker_user may run"
  exit 0
fi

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

if [[ $os == Darwin ]]; then
  echo "skipped agent-preapproved: it restarts a systemd unit; the launchd equivalent is migration task T15"
  as_user() {
    local user=$1
    shift
    sudo -n -u "$user" -- "$@"
  }
  probe "$agent_user may not run arbitrary commands" fail as_user "$agent_user" sudo -n -l /usr/bin/id
  probe "$runner_user may not reach the wrapper" fail as_user "$runner_user" sudo -n -l "$wrapper_dest"
  probe "$broker_user may run the wrapper" ok as_user "$broker_user" sudo -n -l "$wrapper_dest"
  probe "$broker_user may run the token handoff shell as $runner_user" ok as_user "$broker_user" sudo -n -l -u "$runner_user" /bin/sh
  probe "$broker_user may run brokered commands as $runner_user" ok as_user "$broker_user" sudo -n -l -u "$runner_user" /usr/local/bin/broker-umask-exec
else
  probe "agent may run the preapproved tailscaled restart" ok runuser -u agent -- sudo -n -l "${preapproved_argv[@]}"
  probe "agent may not run a near-miss unit name" fail runuser -u agent -- sudo -n -l /usr/bin/systemd-run --collect --unit=x --no-block /usr/bin/systemctl restart tailscaled.service
  probe "agent may not run arbitrary commands" fail runuser -u agent -- sudo -n -l /usr/bin/id
  probe "agentrun may not reach the wrapper" fail runuser -u agentrun -- sudo -n -l "$wrapper_dest"
  probe "operator may run the wrapper" ok runuser -u operator -- sudo -n -l "$wrapper_dest"
  probe "$broker_user may run the token handoff shell as $runner_user" ok runuser -u "$broker_user" -- sudo -n -l -u "$runner_user" /bin/sh
  probe "$broker_user may run brokered commands as $runner_user" ok runuser -u "$broker_user" -- sudo -n -l -u "$runner_user" /usr/local/bin/broker-umask-exec
fi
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
