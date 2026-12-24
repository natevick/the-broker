#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
INSTALL_OWNER=$(id -un)
INSTALL_GROUP=$(id -gn)
export INSTALL_OWNER INSTALL_GROUP

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }

mkdir "$T/stub"
printf '#!/bin/sh\necho Darwin\n' > "$T/stub/uname"
for command in install cp date stat systemctl systemd-run; do
  printf '#!/bin/sh\necho "%s $*" >> "%s"\n' "$command" "$T/calls" > "$T/stub/$command"
done
chmod 755 "$T/stub"/*
OUT=$(PATH="$T/stub" /bin/sh deploy/install-tool-updates.sh 2>&1); RC=$?
ok "P1: on macOS install-tool-updates stops with a message naming T15 before it runs any command" "$([ $RC = 1 ] && grep -q 'T15.*Nothing was changed' <<<"$OUT" && [ ! -e "$T/calls" ] && echo 1 || echo 0)" "$OUT"

installers=()
for script in deploy/install-*.sh; do
  name=${script#deploy/install-}; name=${name%.sh}
  case $name in daemon|root-access|tool-updates) ;; *) installers+=("$name") ;; esac
done

block() { sed -n "/^$1() {\$/,/^}\$/p" "$2"; }
matches_isolation() {
  local copy
  copy=$(block "$2" "$1")
  [ -n "$copy" ] && [ "$copy" = "$(block "$2" deploy/install-isolation.sh)" ]
}
drifted=""
for name in "${installers[@]}" root-access; do
  for helper in uid_mode acl_grants_write untrusted; do
    matches_isolation "deploy/install-$name.sh" "$helper" || drifted+=" $name:$helper"
  done
done
for name in "${installers[@]}"; do
  matches_isolation "deploy/install-$name.sh" owner_mode || drifted+=" $name:owner_mode"
done
ok "P2: every installer carries the same copy of the trust and file-mode helpers" "$([ -z "$drifted" ] && echo 1 || echo 0)" "$drifted"

stray=""
for name in "${installers[@]}"; do
  script="deploy/install-$name.sh"
  [ "$(grep -c 'stat -c' "$script")" = "$({ block uid_mode "$script"; block owner_mode "$script"; } | grep -c 'stat -c')" ] || stray+=" $name:stat"
  [ "$(grep -c 'runuser ' "$script")" = "$(block as_runner "$script" | grep -c 'runuser ')" ] || stray+=" $name:runuser"
done
ok "P3: no installer calls GNU stat or runuser outside the helper that picks the platform's command" "$([ -z "$stray" ] && echo 1 || echo 0)" "$stray"

trusting=""
for name in "${installers[@]}" root-access; do
  for helper in uid_mode acl_grants_write untrusted; do block "$helper" "deploy/install-$name.sh"; done > "$T/helpers"
  PROBLEM=$(. "$T/helpers"; os=Linux; trusted_uids=" 0  "; stat() { return 1; }; untrusted /etc) && grep -q 'cannot be read' <<<"$PROBLEM" || trusting+=" $name"
done
ok "P6: a path whose owner cannot be read is refused" "$([ -z "$trusting" ] && echo 1 || echo 0)" "$trusting"

block nearest_existing deploy/install-root-access.sh > "$T/helpers"
mkdir "$T/present"
FOUND=$(. "$T/helpers"; nearest_existing "$T/present/absent/deeper"; nearest_existing "$T/present")
ok "P7: install-root-access checks the nearest existing parent of a directory it has to create" "$([ "$FOUND" = "$T/present
$T/present" ] && grep -q 'require_trusted "$(nearest_existing "$directory")"' deploy/install-root-access.sh && echo 1 || echo 0)" "$FOUND"

grant_write() {
  if [ "$(uname -s)" = Darwin ]; then
    chmod +a "everyone allow add_file,delete_child" "$1"
  else
    chmod g+w "$1"
  fi
}
revoke_write() {
  if [ "$(uname -s)" = Darwin ]; then chmod -N "$1"; else chmod g-w "$1"; fi
}

for name in "${installers[@]}"; do
  root="$T/$name"
  mkdir -p "$root/repo/test" "$root/bin"
  chmod 755 "$root" "$root/repo"
  cp -R host deploy "$root/repo/"
  [ "$name" != flyio ] || cp test/flyio_wrapper_test.py "$root/repo/test/"
  if [ "$name" = broker-rex ]; then
    mkdir "$root/repo/rex"
    printf 'module brokerrex\n\ngo 1.21\n' > "$root/repo/rex/go.mod"
    printf 'package main\n\nfunc main() {}\n' > "$root/repo/rex/main.go"
    git -C "$root/repo" init -q
    git -C "$root/repo" add -A
    git -C "$root/repo" -c user.name=test -c user.email=test@example.invalid -c commit.gpgsign=false commit -q -m stub
  fi
  : > "$root/flyctl"; chmod 755 "$root/flyctl"
  run_installer() {
    BIN_DIR="$root/bin" LIB_DIR="$root/lib" ETC_DIR="$root/etc" BACKUP_ROOT="$root/backups" FLYCTL_PATH="$root/flyctl" PSQL_BIN=/bin/cat \
      /bin/bash "$root/repo/deploy/install-$name.sh" 2>&1
  }

  OUT=$(run_installer); RC=$?
  ok "P4 $name: installs under the system /bin/bash" "$([ $RC = 0 ] && [ -n "$(ls "$root/bin")" ] && echo 1 || echo 0)" "$OUT"

  rm -rf "${root:?}/bin" "${root:?}/lib" "${root:?}/etc"; mkdir "$root/bin"
  grant_write "$root"
  OUT=$(run_installer); RC=$?
  ok "P5 $name: an ancestor of the sources that someone else may write is refused and nothing is installed" "$([ $RC != 0 ] && grep -q 'untrusted source' <<<"$OUT" && [ -z "$(ls -A "$root/bin")" ] && [ ! -e "$root/lib" ] && echo 1 || echo 0)" "$OUT"
  revoke_write "$root"
done

diverged=""
for script in deploy/install-daemon.sh deploy/macos/install.sh; do
  for helper in uid_mode acl_grants_write untrusted; do
    matches_isolation "$script" "$helper" || diverged+=" $script:$helper"
  done
  [ "$(block nearest_existing "$script")" = "$(block nearest_existing deploy/install-root-access.sh)" ] || diverged+=" $script:nearest_existing"
done
matches_isolation deploy/macos/install.sh owner_mode || diverged+=" deploy/macos/install.sh:owner_mode"
ok "P8: the daemon installers carry the same copy of the trust and file-mode helpers" "$([ -z "$diverged" ] && echo 1 || echo 0)" "$diverged"

expected=$((6 + 2 * ${#installers[@]}))
echo "$n assertions executed (expected $expected), $failed failed"
[ "$failed" = 0 ] && [ "$n" = "$expected" ]
