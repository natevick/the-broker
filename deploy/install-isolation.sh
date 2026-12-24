#!/usr/bin/env bash
set -euo pipefail

os=$(/usr/bin/uname -s)
if [[ $os == Darwin && $EUID -eq 0 ]]; then
  PATH=/usr/bin:/bin:/usr/sbin:/sbin
fi

owner=${INSTALL_OWNER:-root}
group=${INSTALL_GROUP:-$(id -gn root)}
bin_dir=${BIN_DIR:-/usr/local/bin}
lib_dir=${LIB_DIR:-/usr/local/lib/the-broker}
etc_dir=${ETC_DIR:-/etc/the-broker}
runner=${BROKER_RUNNER_USER:-agentrun}
backup_dir=${BACKUP_ROOT:-/var/backups}/agent-isolation-$(date +%Y%m%d%H%M%S)-$$
curl_wrappers=(perplexity-api tailscale-api gemini-image)
retired_wrappers=(composio-api)
dry_run=""
[[ ${DRY_RUN:-} != 1 ]] || dry_run=1
prefix=""
[[ -z $dry_run || $EUID -eq 0 ]] || prefix=${DRY_RUN_PREFIX:-}
gh_path=${GH_PATH:-}
[[ -n $gh_path || $os != Darwin || $owner != root ]] || gh_path=/usr/local/bin/gh

if [[ $owner == root && $EUID -ne 0 && -z $dry_run ]]; then
  echo "install-isolation: must run as root (sudo bash deploy/install-isolation.sh)" >&2
  exit 1
fi

repo_root=$(realpath "$(dirname "$(realpath "$0")")/..")
sources=("$repo_root/host/runner.py" "$repo_root/host/broker-umask-exec" "$repo_root/deploy/the-broker-gitconfig")
for name in "${curl_wrappers[@]}"; do sources+=("$repo_root/host/$name"); done

trusted_uids=" 0 $(id -u "$owner") ${SUDO_USER:+$(id -u "$SUDO_USER")} "
[[ -z $dry_run ]] || trusted_uids+="$EUID "

uid_mode() {
  if [[ $os == Darwin ]]; then
    /usr/bin/stat -f '%u %Mp%Lp' "$1"
  else
    stat -c '%u %a' "$1"
  fi
}

owner_mode() {
  local facts
  if [[ $os != Darwin ]]; then
    stat -c '%U:%G %a' "$1"
    return
  fi
  facts=$(/usr/bin/stat -f '%Su:%Sg %Mp%Lp' "$1") || return
  echo "${facts/ 0/ }"
}

describe() {
  local path facts
  for path in "$@"; do
    facts=$(owner_mode "$path")
    echo "$facts $path"
  done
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

for source in "${sources[@]}"; do
  [[ -f $source ]] || { echo "install-isolation: missing $source" >&2; exit 1; }
  path=$(realpath "$source")
  while :; do
    if problem=$(untrusted "$path"); then
      echo "install-isolation: refusing to install from an untrusted source: $problem" >&2
      exit 1
    fi
    [[ $path == / ]] && break
    path=$(dirname "$path")
  done
done

if [[ -n $gh_path ]]; then
  [[ $gh_path =~ ^/[A-Za-z0-9._/+-]+$ && -f $gh_path && -x $gh_path ]] || {
    echo "install-isolation: there is no gh at '$gh_path'. Put a root-owned copy there (sudo install -o root -m 0755 <your gh> $gh_path) or set GH_PATH. Nothing was changed." >&2
    exit 1
  }
  source_trust=$trusted_uids
  trusted_uids=" 0 "
  for path in "$(dirname "$gh_path")" "$gh_path"; do
    path=$(realpath "$path")
    while :; do
      if problem=$(untrusted "$path"); then
        echo "install-isolation: refusing to name $gh_path in the gitconfig, because brokered git runs it with a token: $problem. Nothing was changed." >&2
        exit 1
      fi
      [[ $path == / ]] && break
      path=$(dirname "$path")
    done
  done
  trusted_uids=$source_trust
fi

changed=0
failures=0

run() {
  if [[ -n $dry_run ]]; then
    printf '+'
    printf ' %q' "$@"
    printf '\n'
  else
    "$@"
  fi
}

gitconfig_text() {
  if [[ -n $gh_path ]]; then
    sed "s|/usr/bin/gh |$gh_path |g" "$repo_root/deploy/the-broker-gitconfig"
  else
    cat "$repo_root/deploy/the-broker-gitconfig"
  fi
}

contents() {
  if [[ $1 == "<gitconfig>" ]]; then
    gitconfig_text
  else
    cat "$1"
  fi
}

if [[ -n $dry_run ]]; then
  empty=/dev/null
  gitconfig="<gitconfig>"
else
  empty=$(mktemp)
  gitconfig=$(mktemp)
  trap 'rm -f "$empty" "$gitconfig"' EXIT
  gitconfig_text >"$gitconfig"
fi

same_facts() {
  if [[ -n $prefix ]]; then
    [[ $(uid_mode "$prefix$1") == *" $2" || $(uid_mode "$prefix$1") == *" 0$2" ]]
  else
    [[ $(owner_mode "$1") == "$owner:$group $2" ]]
  fi
}

backup() {
  local dest=$1
  [[ -d $backup_dir ]] || run install -d -m 0700 "$backup_dir"
  run cp -p "$dest" "$backup_dir/$(echo "${dest#/}" | tr / _)"
}

install_file() {
  local src=$1 dest=$2 mode=$3
  if [[ -f $prefix$dest ]] && cmp -s <(contents "$src" 2>/dev/null) "$prefix$dest" && same_facts "$dest" "${mode#0}"; then
    echo "unchanged  $dest"
    return
  fi
  [[ -e $prefix$dest ]] && backup "$dest"
  run install -o "$owner" -g "$group" -m "$mode" "$src" "$dest"
  changed=$((changed + 1))
  if [[ -n $dry_run ]]; then
    echo "===== write $dest ($owner:$group $mode) ====="
    contents "$src"
    echo "===== end $dest ====="
  else
    echo "installed  $dest"
  fi
}

as_runner() {
  if [[ $os == Darwin ]]; then
    sudo -n -u "$runner" -- "$@"
  else
    runuser -u "$runner" -- "$@"
  fi
}

check() {
  local label=$1
  shift
  if "$@" >/dev/null 2>&1; then
    echo "ok    $label"
  else
    echo "FAIL  $label"
    failures=$((failures + 1))
  fi
}

[[ -d $prefix$etc_dir/curlhome && -d $prefix$lib_dir ]] || run install -d -o "$owner" -g "$group" -m 0755 "$etc_dir" "$etc_dir/curlhome" "$lib_dir"
install_file "$empty" "$etc_dir/curlhome/.curlrc" 0644
install_file "$gitconfig" "$etc_dir/gitconfig" 0644
install_file "$repo_root/host/runner.py" "$lib_dir/runner.py" 0755
install_file "$repo_root/host/broker-umask-exec" "$bin_dir/broker-umask-exec" 0755
for name in "${curl_wrappers[@]}"; do
  install_file "$repo_root/host/$name" "$bin_dir/$name" 0755
done
for name in "${retired_wrappers[@]}"; do
  [[ -e $prefix$bin_dir/$name ]] || continue
  backup "$bin_dir/$name"
  run rm -f "$bin_dir/$name"
  changed=$((changed + 1))
  echo "removed    $bin_dir/$name"
done

if [[ -n $dry_run ]]; then
  echo "install-isolation: dry run; after a real install it checks the files and, as $runner, the wrapper, gitconfig and curl"
  exit 0
fi

echo
echo "verification"
describe "$etc_dir" "$etc_dir/curlhome" "$etc_dir/curlhome/.curlrc" "$etc_dir/gitconfig" "$lib_dir/runner.py" "$bin_dir/broker-umask-exec" "${curl_wrappers[@]/#/$bin_dir/}"
for name in broker-umask-exec "${curl_wrappers[@]}"; do
  check "$name is identical to the repo copy" cmp -s "$repo_root/host/$name" "$bin_dir/$name"
done
check "runner.py is identical to the repo copy" cmp -s "$repo_root/host/runner.py" "$lib_dir/runner.py"
check ".curlrc is empty" test ! -s "$etc_dir/curlhome/.curlrc"
check "gitconfig is identical to the repo template" cmp -s "$gitconfig" "$etc_dir/gitconfig"
check "runner makes a private fresh dir and removes it" \
  bash -c 'd=$(python3 -I "$1" --fresh-dir PROBE -- sh -c '\''test "$(ls -ld "$PROBE" | cut -c1-10)" = drwx------ && echo "$PROBE"'\'') && test -n "$d" && test ! -e "$d"' _ "$lib_dir/runner.py"
check "runner sets variables with --setenv and runs argv0 after -- as the command" \
  python3 -I "$lib_dir/runner.py" --setenv PROBE=ok -- sh -c 'test "$PROBE" = ok'
if [[ $EUID -eq 0 ]] && id "$runner" >/dev/null 2>&1; then
  check "$runner can run the wrapper with a fresh dir" \
    as_runner "$bin_dir/broker-umask-exec" --fresh-dir PROBE -- sh -c 'test -w "$PROBE"'
  check "$runner can read the empty curlhome .curlrc" as_runner test -r "$etc_dir/curlhome/.curlrc"
  # git stats its cwd even for `config --global`. The installer runs from the
  # owner's checkout, which $runner cannot enter, so git starts in / here;
  # brokered runs start in the pinned empty dir.
  check "$runner can read the gitconfig through GIT_CONFIG_GLOBAL" \
    as_runner env GIT_CONFIG_GLOBAL="$etc_dir/gitconfig" git -C / config --global --get core.sharedRepository
  check "curl run by $runner with CURL_HOME set starts" \
    as_runner env CURL_HOME="$etc_dir/curlhome" curl --version
fi

echo
if [[ $failures -ne 0 ]]; then
  echo "install-isolation: $failures check(s) failed" >&2
  exit 1
fi
[[ -d $backup_dir ]] && echo "previous files backed up in $backup_dir"
echo "install-isolation: ok ($changed file(s) changed). Restart the-broker to start isolating credentialed runs."
