#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
. test/fixtures/portable.sh
umask 022
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
mkdir "$T/bin" "$T/backups" "$T/repo"
export INSTALL_OWNER=$(id -un) INSTALL_GROUP=$(id -gn) BIN_DIR="$T/bin" BACKUP_ROOT="$T/backups"
cp -r deploy "$T/repo/"
cd "$T/repo" || exit 2

git init -q .
git config user.name test
git config user.email test@example.invalid
git config commit.gpgsign false
git add -A && git commit -q -m "deploy"

stub() {
  mkdir -p rex
  printf 'module brokerrex\n\ngo 1.21\n' > rex/go.mod
  printf 'package main\n\nimport "fmt"\n\nfunc main() { fmt.Println("%s") }\n' "$1" > rex/main.go
}
commit() { git add -A && git commit -q -m "$1"; }

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }
installer() { bash "$T/repo/deploy/install-broker-rex.sh" 2>&1; }
backups() { ls "$T/backups" | wc -l | tr -d " "; }
worktrees() { git worktree list | wc -l | tr -d " "; }
dest="$T/bin/broker-rex"

OUT=$(installer); RC=$?
ok "B1: a repo with no rex/ is refused and nothing is installed" "$([ $RC != 0 ] && grep -q 'install-broker-rex: missing .*rex/go.mod' <<<"$OUT" && [ ! -e "$dest" ] && echo 1 || echo 0)" "$OUT"

stub zero
OUT=$(installer); RC=$?
ok "B1b: a rex/ that exists only in the working tree is refused, since only HEAD is built" "$([ $RC != 0 ] && grep -q 'rex/go.mod is not committed at HEAD' <<<"$OUT" && [ ! -e "$dest" ] && echo 1 || echo 0)" "$OUT"
rm -r rex
ok "B2: the refused runs leave no build worktree behind" "$([ "$(worktrees)" = 1 ] && echo 1 || echo 0)"

stub one; commit "stub rex one"
OUT=$(installer); RC=$?
ok "B3: a first install builds HEAD, installs 0755 as the owner and leaves no backup" "$([ $RC = 0 ] && [ -x "$dest" ] && [ "$(file_mode "$dest")" = 755 ] && [ "$(file_user "$dest")" = "$INSTALL_OWNER" ] && [ "$(backups)" = 0 ] && echo 1 || echo 0)" "$OUT"
ok "B4: the installed binary is the module's own build and the output verifies it" "$(go version -m "$dest" | grep -q '^[[:space:]]mod[[:space:]]brokerrex[[:space:]]' && grep -q 'ok    broker-rex is a build of module brokerrex' <<<"$OUT" && grep -q 'install-broker-rex: ok (1 file(s) changed)' <<<"$OUT" && echo 1 || echo 0)" "$OUT"
ok "B5: the build worktree is removed afterwards" "$([ "$(worktrees)" = 1 ] && echo 1 || echo 0)"
ok "B6: no staging file is left beside the binary" "$([ "$(ls "$T/bin" | wc -l | tr -d " ")" = 1 ] && echo 1 || echo 0)"
FIRST="$T/first.bin"; cp "$dest" "$FIRST"

OUT=$(installer); RC=$?
ok "B7: a second run rebuilds byte-identically, changes nothing and makes no backup" "$([ $RC = 0 ] && cmp -s "$FIRST" "$dest" && [ "$(backups)" = 0 ] && grep -q '0 file(s) changed' <<<"$OUT" && echo 1 || echo 0)" "$OUT"

printf 'package main\n\nfunc main() { println("uncommitted") }\n' > rex/main.go
OUT=$(installer); RC=$?
ok "B8: an uncommitted edit is not built, only HEAD is" "$([ $RC = 0 ] && cmp -s "$FIRST" "$dest" && grep -q '0 file(s) changed' <<<"$OUT" && echo 1 || echo 0)" "$OUT"

stub two; commit "stub rex two"
chmod 777 "$dest"
OUT=$(installer); RC=$?
ok "B9: a new commit replaces a wrongly-moded binary and restores 0755" "$([ $RC = 0 ] && ! cmp -s "$FIRST" "$dest" && [ "$(file_mode "$dest")" = 755 ] && echo 1 || echo 0)" "$OUT"
ok "B10: the replaced binary is backed up with its content and the output names the backup" "$([ "$(backups)" = 1 ] && cmp -s "$FIRST" "$T"/backups/*/* && grep -q 'previous broker-rex backed up in' <<<"$OUT" && echo 1 || echo 0)"

cp "$dest" "$T/live.before"
printf 'package main\n\nfunc main() { undefined() }\n' > rex/main.go; commit "broken rex"
BEFORE=$(backups)
OUT=$(installer); RC=$?
ok "B11: a build that fails is refused, the live binary is untouched, nothing is staged or backed up, and the compiler output is shown" "$([ $RC != 0 ] && cmp -s "$T/live.before" "$dest" && [ "$(ls "$T/bin" | wc -l | tr -d " ")" = 1 ] && [ "$(backups)" = "$BEFORE" ] && grep -q 'the build failed; .* is untouched' <<<"$OUT" && grep -q 'undefined' <<<"$OUT" && [ "$(worktrees)" = 1 ] && echo 1 || echo 0)" "$OUT"

stub three; printf 'module otherthing\n\ngo 1.21\n' > rex/go.mod; commit "wrong module"
OUT=$(installer); RC=$?
ok "B12: a build of a different module is refused before the swap" "$([ $RC != 0 ] && cmp -s "$T/live.before" "$dest" && grep -q 'is not a build of module brokerrex; .* is untouched' <<<"$OUT" && [ "$(ls "$T/bin" | wc -l | tr -d " ")" = 1 ] && echo 1 || echo 0)" "$OUT"

git rm -q -r rex; stub four; rm rex/main.go; mkdir -p rex/a rex/b
printf 'package main\n\nfunc main() {}\n' > rex/a/main.go; cp rex/a/main.go rex/b/main.go
commit "two mains"
OUT=$(installer); RC=$?
ok "B13: two main packages are refused rather than guessing which to install" "$([ $RC != 0 ] && cmp -s "$T/live.before" "$dest" && grep -q 'exactly one main package' <<<"$OUT" && echo 1 || echo 0)" "$OUT"

git rm -q -r rex; stub five; commit "good again"
chmod 777 "$T/repo"
OUT=$(installer); RC=$?
ok "B14: a world-writable, non-sticky ancestor of the sources is refused" "$([ $RC != 0 ] && grep -q 'untrusted source' <<<"$OUT" && cmp -s "$T/live.before" "$dest" && echo 1 || echo 0)" "$OUT"
chmod 755 "$T/repo"
chmod g+w "$T/repo/rex/go.mod"
OUT=$(installer); RC=$?
ok "B15: a group-writable rex/go.mod is refused" "$([ $RC != 0 ] && [ "$(grep -c 'untrusted source' <<<"$OUT")" = 1 ] && cmp -s "$T/live.before" "$dest" && echo 1 || echo 0)" "$OUT"
chmod g-w "$T/repo/rex/go.mod"
OUT=$(installer); RC=$?
ok "B16: and the same tree installs once the permissions are fixed" "$([ $RC = 0 ] && ! cmp -s "$T/live.before" "$dest" && [ "$(file_mode "$dest")" = 755 ] && echo 1 || echo 0)" "$OUT"

OUT=$(INSTALL_OWNER=root bash "$T/repo/deploy/install-broker-rex.sh" 2>&1); RC=$?
if [ "$(id -u)" != 0 ]; then
  ok "B17: a root-owned install run without root is refused" "$([ $RC != 0 ] && grep -q 'must run as root' <<<"$OUT" && echo 1 || echo 0)" "$OUT"
else
  ok "B17: a root-owned install run without root is refused" 1
fi

echo "$n assertions executed (expected 18), $failed failed"
[ "$failed" = 0 ] && [ "$n" = 18 ]
