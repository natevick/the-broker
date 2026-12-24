#!/usr/bin/env bash
set -euo pipefail

os=$(/usr/bin/uname -s)
invoker_path=$PATH
if [[ $os == Darwin && $EUID -eq 0 ]]; then
  PATH=/usr/bin:/bin:/usr/sbin:/sbin
fi

owner=${INSTALL_OWNER:-root}
group=${INSTALL_GROUP:-$(id -gn root)}
bin_dir=${BIN_DIR:-/usr/local/bin}
backup_dir=${BACKUP_ROOT:-/var/backups}/broker-rex-$(date +%Y%m%d%H%M%S)-$$
name=broker-rex
module=brokerrex

if [[ $owner == root && $EUID -ne 0 ]]; then
  echo "install-broker-rex: must run as root (sudo bash deploy/install-broker-rex.sh)" >&2
  exit 1
fi

repo_root=$(realpath "$(dirname "$(realpath "$0")")/..")
sources=("$repo_root/rex/go.mod" "$repo_root/.git")

trusted_uids=" 0 $(id -u "$owner") ${SUDO_USER:+$(id -u "$SUDO_USER")} "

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
  [[ -e $source ]] || { echo "install-broker-rex: missing $source" >&2; exit 1; }
  path=$(realpath "$source")
  while :; do
    if problem=$(untrusted "$path"); then
      echo "install-broker-rex: refusing to install from an untrusted source: $problem" >&2
      exit 1
    fi
    [[ $path == / ]] && break
    path=$(dirname "$path")
  done
done

as_builder=(env)
inspect_as=(env)
if [[ $EUID -eq 0 && -n ${SUDO_USER:-} ]]; then
  as_builder=(sudo -n -u "$SUDO_USER" -H --)
  if [[ $os == Darwin ]]; then
    as_builder+=(env "PATH=$invoker_path")
    inspect_as=("${as_builder[@]}")
  fi
fi

changed=0
failures=0
staged=""
work=""

cleanup() {
  [[ -z $staged ]] || rm -f "$staged"
  [[ -z $work ]] && return 0
  "${as_builder[@]}" git -C "$repo_root" worktree remove --force "$work/src" >/dev/null 2>&1 || true
  "${as_builder[@]}" rm -rf "$work"
  "${as_builder[@]}" git -C "$repo_root" worktree prune >/dev/null 2>&1 || true
}
trap cleanup EXIT

backup() {
  local dest=$1
  [[ -d $backup_dir ]] || install -d -m 0700 "$backup_dir"
  cp -p "$dest" "$backup_dir/$(echo "${dest#/}" | tr / _)"
}

is_module_binary() {
  "${inspect_as[@]}" go version -m "$1" 2>/dev/null | grep -q "^[[:space:]]mod[[:space:]]$module[[:space:]]"
}

install_file() {
  local src=$1 dest=$2 mode=$3
  if [[ -f $dest ]] && cmp -s "$src" "$dest" && [[ $(owner_mode "$dest") == "$owner:$group ${mode#0}" ]]; then
    echo "unchanged  $dest"
    return
  fi
  staged="$dest.new-$$"
  install -o "$owner" -g "$group" -m "$mode" "$src" "$staged"
  if ! is_module_binary "$staged"; then
    echo "install-broker-rex: the staged binary is not a build of module $module; $dest is untouched" >&2
    exit 1
  fi
  [[ -e $dest ]] && backup "$dest"
  mv -f "$staged" "$dest"
  staged=""
  changed=$((changed + 1))
  echo "installed  $dest"
}

check() {
  local label=$1 output
  shift
  if output=$("$@" 2>&1); then
    echo "ok    $label"
  else
    echo "FAIL  $label"
    [[ -z $output ]] || echo "$output" | sed 's/^/      /'
    failures=$((failures + 1))
  fi
}

work=$("${as_builder[@]}" mktemp -d)
"${as_builder[@]}" git -C "$repo_root" worktree add --quiet --detach "$work/src" HEAD
[[ -f $work/src/rex/go.mod ]] || { echo "install-broker-rex: rex/go.mod is not committed at HEAD of $repo_root" >&2; exit 1; }

mains=$("${as_builder[@]}" env CGO_ENABLED=0 GOFLAGS=-mod=readonly \
  go -C "$work/src/rex" list -f '{{if eq .Name "main"}}{{.ImportPath}}{{end}}' ./... | sed '/^$/d')
if [[ $(printf '%s\n' "$mains" | sed '/^$/d' | wc -l) -ne 1 ]]; then
  echo "install-broker-rex: rex/ must hold exactly one main package, found: ${mains:-none}" >&2
  exit 1
fi

built="$work/$name"
if ! output=$("${as_builder[@]}" env CGO_ENABLED=0 GOFLAGS=-mod=readonly \
  go -C "$work/src/rex" build -trimpath -buildvcs=false -ldflags="-s -w" -o "$built" "$mains" 2>&1); then
  echo "$output" | sed 's/^/    /' >&2
  echo "install-broker-rex: the build failed; $bin_dir/$name is untouched" >&2
  exit 1
fi

install_file "$built" "$bin_dir/$name" 0755

echo
echo "verification"
describe "$bin_dir/$name"
check "$name is identical to the fresh build of HEAD" cmp -s "$built" "$bin_dir/$name"
check "$name is $owner:$group 0755" test "$(owner_mode "$bin_dir/$name")" = "$owner:$group 755"
check "$name is a build of module $module" is_module_binary "$bin_dir/$name"

echo
if [[ $failures -ne 0 ]]; then
  echo "install-broker-rex: $failures check(s) failed" >&2
  [[ -d $backup_dir ]] && echo "previous $name is in $backup_dir; restore with: sudo install -o $owner -g $group -m 0755 $backup_dir/$(echo "${bin_dir#/}/$name" | tr / _) $bin_dir/$name" >&2
  exit 1
fi
[[ -d $backup_dir ]] && echo "previous $name backed up in $backup_dir"
echo "install-broker-rex: ok ($changed file(s) changed)"
