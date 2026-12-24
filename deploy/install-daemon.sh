#!/usr/bin/env bash
set -euo pipefail

if [[ $EUID -eq 0 ]]; then
  PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
fi

os=$(/usr/bin/uname -s)
owner=${INSTALL_OWNER:-root}
group=${INSTALL_GROUP:-root}
unit_dir=${UNIT_DIR:-/etc/systemd/system}
lib_dir=${LIB_DIR:-/usr/local/lib/the-broker}
start_timeout=${START_TIMEOUT:-30}
default_path=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
check_marker=broker-policy-check-v1
service=the-broker
unit=$unit_dir/$service.service
previous_unit=$unit.previous
binary=$lib_dir/the-broker
template_binary=/usr/local/lib/the-broker/the-broker
previous_binary=$binary.previous

die() {
  echo "install-daemon: $*" >&2
  exit 1
}

refuse() {
  die "$* Nothing was changed."
}

usage="usage: install-daemon.sh [--binary PATH] | --rollback"
source_binary="" rollback=""
while (($#)); do
  case $1 in
    --binary) (($# > 1)) || die "$usage"; source_binary=$2; shift 2 ;;
    --rollback) rollback=1; shift ;;
    --accept-gcp-profiles) refuse "--accept-gcp-profiles is gone, because this daemon always uses the policy's gcp_profiles; run the same command without it." ;;
    *) die "$usage" ;;
  esac
done

[[ $os == Linux ]] || refuse "this installs the systemd unit; on macOS run deploy/macos/install.sh."
[[ $owner != root || $EUID -eq 0 ]] || refuse "must run as root (sudo bash deploy/install-daemon.sh)."
[[ $lib_dir =~ ^/[A-Za-z0-9._/+-]+$ ]] || refuse "LIB_DIR must be a plain absolute path."
command -v curl >/dev/null || refuse "curl is needed to check that the daemon answers."

repo_root=$(realpath "$(dirname "$(realpath "$0")")/..")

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
      refuse "refusing to use $1: $problem."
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

owner_uid=$(id -u "$owner")
installed_trust=" 0 $owner_uid "

service_lines() {
  awk '
    /\\$/ { print "!continuation" }
    /^[[:space:]]*[#;]/ { next }
    /^[[:space:]]*\[/ { section = $0; gsub(/[[:space:]]/, "", section); next }
    section == "[Service]" && index($0, "=") {
      key = substr($0, 1, index($0, "=") - 1)
      value = substr($0, index($0, "=") + 1)
      gsub(/^[[:space:]]+|[[:space:]]+$/, "", key)
      gsub(/^[[:space:]]+|[[:space:]]+$/, "", value)
      print key "=" value
    }
  ' "$1"
}

runs_npm() {
  [[ $1 == "/usr/bin/npm start" || $1 == "/usr/local/bin/npm start" ]]
}

setting() {
  awk -v key="$1" 'index($0, key "=") == 1 { value = substr($0, length(key) + 2) } END { print value }' <<<"$merged"
}

listed() {
  awk -v key="$1" '
    index($0, key "=") == 1 {
      value = substr($0, length(key) + 2)
      if (value == "") { count = 0 } else { items[++count] = value }
    }
    END { for (i = 1; i <= count; i++) print items[i] }
  ' <<<"$merged"
}

wait_for_daemon() {
  local deadline=$((SECONDS + start_timeout))
  while ((SECONDS <= deadline)); do
    if [[ -S $socket ]] && curl -fsS --max-time 2 --unix-socket "$socket" -o /dev/null http://localhost/status 2>/dev/null \
      && systemctl is-active --quiet "$service"; then
      return 0
    fi
    sleep 0.25
  done
  return 1
}

restart_daemon() {
  systemctl daemon-reload && systemctl restart "$service" && wait_for_daemon
}

place() {
  local src=$1 dest=$2 mode=$3
  install -o "$owner" -g "$group" -m "$mode" "$src" "$dest.new"
  mv -f "$dest.new" "$dest"
}

restore_previous() {
  if [[ -f $previous_unit ]]; then
    place "$previous_unit" "$unit" 0644
  else
    rm -f "$unit"
  fi
  if [[ -f $previous_binary ]]; then
    place "$previous_binary" "$binary" 0755
  fi
}

as_broker() {
  if [[ $(id -un) == "$user" ]]; then
    "$@"
  else
    runuser -u "$user" -- "$@"
  fi
}

existing="" main_unit=$unit
if [[ -e $unit || -L $unit ]]; then
  existing=1
  [[ -f $unit && ! -L $unit ]] || refuse "$unit is not a regular file."
else
  main_unit=$repo_root/deploy/$service.service
  [[ -f $main_unit ]] || refuse "there is no $unit and no $main_unit."
fi

merged=$(service_lines "$main_unit")
main_exec=$(awk 'index($0, "ExecStart=") == 1' <<<"$merged")
for dropin in "$unit_dir/$service.service.d"/*.conf "/run/systemd/system/$service.service.d"/*.conf "/usr/lib/systemd/system/$service.service.d"/*.conf; do
  [[ -f $dropin ]] || continue
  lines=$(service_lines "$dropin")
  [[ $lines != *ExecStart=* ]] || refuse "$dropin sets ExecStart; remove it first."
  merged+=$'\n'$lines
done
[[ $merged != *'!continuation'* ]] || refuse "a unit file continues a line with a backslash, which this installer does not read."

[[ $(grep -c . <<<"$main_exec") == 1 ]] || refuse "$main_unit does not have exactly one ExecStart."
exec_start=${main_exec#ExecStart=}
[[ $exec_start == "$binary" || $exec_start == "$template_binary" ]] || runs_npm "$exec_start" \
  || refuse "ExecStart in $main_unit is '$exec_start'; this installer only replaces $binary or the 'npm start' of older versions."

user=$(setting User)
[[ $user =~ ^[a-z_][a-z0-9_-]*$ && $user != root ]] || refuse "the unit's User= ('$user') is not a usable non-root user."
user_uid=$(id -u "$user" 2>/dev/null) || refuse "there is no user '$user'."
home=$(getent passwd "$user" | cut -d: -f6)
workdir=$(setting WorkingDirectory)
[[ $workdir == /* && -d $workdir ]] || refuse "the unit needs an absolute, existing WorkingDirectory ('$workdir'); the daemon reads its policy and settings from it."

environment=$(listed Environment)
[[ $environment != *[\"\'\\%\$]* ]] || refuse "an Environment= line has quotes, a backslash or a specifier, which this installer does not read."
environment=$(awk '{ for (i = 1; i <= NF; i++) print $i }' <<<"$environment")
! grep -qE '^(NODE_|npm_)' <<<"$environment" || refuse "the unit sets NODE_ or npm_ variables, which the daemon would ignore."

environment_files=$(listed EnvironmentFile)
from_environment_files=""
while IFS= read -r file; do
  [[ -n $file ]] || continue
  optional=""
  if [[ $file == -* ]]; then optional=1 file=${file#-}; fi
  if [[ ! -f $file ]]; then
    [[ -n $optional ]] || refuse "EnvironmentFile $file does not exist."
    continue
  fi
  from_environment_files+=$(awk '/^[[:space:]]*[#;]/ { next } index($0, "=") { sub(/^[[:space:]]+/, ""); print }' "$file")$'\n'
done <<<"$environment_files"

lookup() {
  local key=$1 found
  found=$(awk -v key="$key" '
    index($0, key "=") == 1 {
      value = substr($0, length(key) + 2)
      gsub(/^[[:space:]]+|[[:space:]]+$/, "", value)
      first = substr(value, 1, 1)
      if (length(value) > 1 && (first == "\"" || first == "\047") && substr(value, length(value)) == first)
        value = substr(value, 2, length(value) - 2)
      seen = "=" value
    }
    END { print seen }
  ' <<<"$environment"$'\n'"$from_environment_files")
  if [[ -z $found && -n ${dotenv:-} ]]; then
    found=$(as_broker cat "$dotenv" | awk -v want="$key" '
      {
        sub(/\r$/, ""); sub(/^[ \t]+/, "")
        if ($0 == "" || substr($0, 1, 1) == "#") next
        at = index($0, "=")
        if (at <= 1) next
        name = substr($0, 1, at - 1); gsub(/^[ \t]+|[ \t]+$/, "", name)
        if (name != want) next
        value = substr($0, at + 1); gsub(/^[ \t]+|[ \t]+$/, "", value)
        first = substr(value, 1, 1); size = length(value)
        if (size > 0 && (first == "\"" || first == "\047") && substr(value, size) == first) value = size == 1 ? "" : substr(value, 2, size - 2)
        print "=" value
        exit
      }
    ')
  fi
  echo "${found#=}"
}

in_workdir() {
  if [[ $1 == /* ]]; then echo "$1"; else echo "$workdir/$1"; fi
}

dotenv=""
env_file=$(lookup BROKER_ENV_FILE)
env_file=$(in_workdir "${env_file:-.env}")
if [[ -e $env_file ]]; then
  as_broker test -r "$env_file" || refuse "$user cannot read $env_file."
  dotenv=$env_file
fi
policy=$(lookup POLICY_PATH)
policy=$(in_workdir "${policy:-policy.yaml}")
socket=$(lookup BROKER_SOCKET)
socket=${socket:-/run/$service/exec.sock}
site=$(lookup BROKER_SITE_CONFIG)
site=$(in_workdir "${site:-config/site.json}")
unit_path=$(lookup PATH)
unit_path=${unit_path:-$default_path}
[[ $socket == /* ]] || refuse "BROKER_SOCKET ('$socket') is not an absolute path."

if [[ -n $rollback ]]; then
  [[ -f $previous_unit ]] || refuse "there is no $previous_unit to go back to."
  trusted_uids=$installed_trust
  require_trusted "$previous_unit"
  [[ ! -f $previous_binary ]] || require_trusted "$previous_binary"
  merged=$(service_lines "$previous_unit")
  previous_workdir=$(setting WorkingDirectory)
  previous_workdir=${previous_workdir:-$workdir}
  if runs_npm "$(setting ExecStart)" && [[ ! -f $previous_workdir/package.json ]]; then
    refuse "$previous_unit runs 'npm start', and $previous_workdir has no package.json any more, so that daemon cannot start."
  fi
  restore_previous
  restart_daemon || die "the previous unit is back in place but the daemon did not answer on $socket within ${start_timeout}s. See: journalctl -u $service"
  echo "install-daemon: rolled back; $(service_lines "$unit" | awk 'index($0, "ExecStart=") == 1') is in the unit and the daemon answers"
  exit 0
fi

if [[ -z $source_binary ]]; then
  case $(uname -m) in
    x86_64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *) refuse "there is no build for $(uname -m)." ;;
  esac
  source_binary=$repo_root/dist/go/linux-$arch/the-broker
fi
[[ $source_binary == /* ]] || source_binary=$PWD/$source_binary
[[ -f $source_binary ]] || refuse "there is no $source_binary; build it with tools/build-go.sh."
[[ $(head -c 4 "$source_binary" | od -An -tx1 | tr -d ' \n') == 7f454c46 ]] || refuse "$source_binary is not a Linux binary."

trusted_uids=" 0 $owner_uid $user_uid ${SUDO_UID:-} "
require_trusted "$source_binary"
[[ -n $existing ]] || require_trusted "$main_unit"
trusted_uids=$installed_trust
require_trusted "$(nearest_existing "$lib_dir")"
require_trusted "$unit_dir"
[[ -z $existing ]] || require_trusted "$unit"

LC_ALL=C grep -qaF -- "$check_marker" "$source_binary" || refuse "$source_binary has no policy-check command, so it was not run; build it again with tools/build-go.sh."
[[ -f $policy ]] || refuse "there is no policy at $policy, which is the one this unit uses."

echo "install-daemon: checking $policy, as $user"
status=0
as_broker env -i HOME="$home" USER="$user" LOGNAME="$user" PATH="$unit_path" POLICY_PATH="$policy" BROKER_SITE_CONFIG="$site" \
  ${dotenv:+"BROKER_ENV_FILE=$dotenv"} \
  /bin/bash -c 'cd "$1" && shift && exec "$@"' policy-check "$workdir" "$source_binary" policy-check "$policy" "$site" || status=$?
[[ $status == 0 ]] || refuse "the policy check failed (exit $status); the daemon that is running stays as it is."

new_unit=$(sed "s|^[[:space:]]*ExecStart[[:space:]]*=.*|ExecStart=$binary|" "$main_unit")
changed=""
[[ -n $existing && $new_unit == "$(cat "$unit")" ]] || changed=1
cmp -s "$source_binary" "$binary" || changed=1

if [[ -z $changed ]]; then
  if wait_for_daemon; then
    echo "install-daemon: unchanged; $binary is running"
    exit 0
  fi
  restart_daemon || die "nothing needed to change, but the daemon does not answer on $socket. See: journalctl -u $service"
  echo "install-daemon: unchanged; the daemon was restarted"
  exit 0
fi

[[ -d $lib_dir ]] || install -d -o "$owner" -g "$group" -m 0755 "$lib_dir"
rm -f "$previous_unit" "$previous_binary"
[[ -z $existing ]] || cp -p "$unit" "$previous_unit"
[[ ! -f $binary ]] || cp -p "$binary" "$previous_binary"

pending=1
on_exit() {
  local rc=$?
  [[ -n $pending ]] || exit "$rc"
  trap - EXIT
  set +e
  echo "install-daemon: the new daemon did not come up; putting back what was there" >&2
  if [[ -n $existing ]]; then
    restore_previous
    if restart_daemon; then
      echo "install-daemon: the previous daemon is running again" >&2
    else
      echo "install-daemon: THE PREVIOUS DAEMON DID NOT ANSWER EITHER. See: journalctl -u $service" >&2
    fi
  else
    systemctl disable --now "$service"
    rm -f "$unit" "$binary"
    systemctl daemon-reload
  fi
  exit 1
}
trap on_exit EXIT
trap 'exit 130' INT TERM HUP

place "$source_binary" "$binary" 0755
built=$(mktemp)
printf '%s\n' "$new_unit" >"$built"
place "$built" "$unit" 0644
rm -f "$built"
systemctl daemon-reload
[[ -n $existing ]] || systemctl enable "$service"
restart_daemon
pending=""

echo "install-daemon: $service now runs $binary"
if [[ -n $existing ]]; then
  echo "install-daemon: the unit it replaced is $previous_unit; go back with: sudo bash deploy/install-daemon.sh --rollback"
fi
