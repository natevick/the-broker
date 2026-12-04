#!/usr/bin/env bash
set -euo pipefail

owner=${INSTALL_OWNER:-root}
group=${INSTALL_GROUP:-root}
bin_dir=${BIN_DIR:-/usr/local/bin}
lib_dir=${LIB_DIR:-/usr/local/lib/the-broker}
etc_dir=${ETC_DIR:-/etc/the-broker}
runner=${BROKER_RUNNER_USER:-agentrun}
backup_dir=${BACKUP_ROOT:-/var/backups}/agent-isolation-$(date +%Y%m%d%H%M%S)-$$
curl_wrappers=(perplexity-api composio-api tailscale-api gemini-image)

if [[ $owner == root && $EUID -ne 0 ]]; then
  echo "install-isolation: must run as root (sudo bash deploy/install-isolation.sh)" >&2
  exit 1
fi

repo_root=$(realpath "$(dirname "$(realpath "$0")")/..")
sources=("$repo_root/host/runner.py" "$repo_root/host/broker-umask-exec" "$repo_root/deploy/the-broker-gitconfig")
for name in "${curl_wrappers[@]}"; do sources+=("$repo_root/host/$name"); done

trusted_uids=" 0 $(id -u "$owner") ${SUDO_USER:+$(id -u "$SUDO_USER")} "

untrusted() {
  local path=$1 uid perm
  read -r uid perm <<<"$(stat -c '%u %a' "$path")"
  perm=$((8#$perm))
  [[ $trusted_uids != *" $uid "* ]] && { echo "$path is owned by uid $uid"; return 0; }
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

empty=$(mktemp)
trap 'rm -f "$empty"' EXIT
changed=0
failures=0

backup() {
  local dest=$1
  [[ -d $backup_dir ]] || install -d -m 0700 "$backup_dir"
  cp -p "$dest" "$backup_dir/$(echo "${dest#/}" | tr / _)"
}

install_file() {
  local src=$1 dest=$2 mode=$3
  if [[ -f $dest ]] && cmp -s "$src" "$dest" && [[ $(stat -c '%U:%G %a' "$dest") == "$owner:$group ${mode#0}" ]]; then
    echo "unchanged  $dest"
    return
  fi
  [[ -e $dest ]] && backup "$dest"
  install -o "$owner" -g "$group" -m "$mode" "$src" "$dest"
  changed=$((changed + 1))
  echo "installed  $dest"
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

install -d -o "$owner" -g "$group" -m 0755 "$etc_dir" "$etc_dir/curlhome" "$lib_dir"
install_file "$empty" "$etc_dir/curlhome/.curlrc" 0644
install_file "$repo_root/deploy/the-broker-gitconfig" "$etc_dir/gitconfig" 0644
install_file "$repo_root/host/runner.py" "$lib_dir/runner.py" 0755
install_file "$repo_root/host/broker-umask-exec" "$bin_dir/broker-umask-exec" 0755
for name in "${curl_wrappers[@]}"; do
  install_file "$repo_root/host/$name" "$bin_dir/$name" 0755
done

echo
echo "verification"
stat -c '%U:%G %a %n' "$etc_dir" "$etc_dir/curlhome" "$etc_dir/curlhome/.curlrc" "$etc_dir/gitconfig" "$lib_dir/runner.py" "$bin_dir/broker-umask-exec" "${curl_wrappers[@]/#/$bin_dir/}"
for name in broker-umask-exec "${curl_wrappers[@]}"; do
  check "$name is identical to the repo copy" cmp -s "$repo_root/host/$name" "$bin_dir/$name"
done
check "runner.py is identical to the repo copy" cmp -s "$repo_root/host/runner.py" "$lib_dir/runner.py"
check ".curlrc is empty" test ! -s "$etc_dir/curlhome/.curlrc"
check "gitconfig is identical to the repo template" cmp -s "$repo_root/deploy/the-broker-gitconfig" "$etc_dir/gitconfig"
check "runner makes a private fresh dir and removes it" \
  bash -c 'd=$(python3 -I "$1" --fresh-dir PROBE -- sh -c '\''test "$(stat -c %a "$PROBE")" = 700 && echo "$PROBE"'\'') && test -n "$d" && test ! -e "$d"' _ "$lib_dir/runner.py"
check "runner sets variables with --setenv and runs argv0 after -- as the command" \
  python3 -I "$lib_dir/runner.py" --setenv PROBE=ok -- sh -c 'test "$PROBE" = ok'
if [[ $EUID -eq 0 ]] && id "$runner" >/dev/null 2>&1; then
  check "$runner can run the wrapper with a fresh dir" \
    runuser -u "$runner" -- "$bin_dir/broker-umask-exec" --fresh-dir PROBE -- sh -c 'test -w "$PROBE"'
  check "$runner can read the empty curlhome .curlrc" runuser -u "$runner" -- test -r "$etc_dir/curlhome/.curlrc"
  # git stats its cwd even for `config --global`. The installer runs from the
  # owner's checkout, which $runner cannot enter, so git starts in / here;
  # brokered runs start in the pinned empty dir.
  check "$runner can read the gitconfig through GIT_CONFIG_GLOBAL" \
    runuser -u "$runner" -- env GIT_CONFIG_GLOBAL="$etc_dir/gitconfig" git -C / config --global --get core.sharedRepository
  check "curl run by $runner with CURL_HOME set starts" \
    runuser -u "$runner" -- env CURL_HOME="$etc_dir/curlhome" curl --version
fi

echo
if [[ $failures -ne 0 ]]; then
  echo "install-isolation: $failures check(s) failed" >&2
  exit 1
fi
[[ -d $backup_dir ]] && echo "previous files backed up in $backup_dir"
echo "install-isolation: ok ($changed file(s) changed). Restart the-broker to start isolating credentialed runs."
