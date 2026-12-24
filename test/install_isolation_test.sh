#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
. test/fixtures/portable.sh
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
mkdir "$T/bin"
export INSTALL_OWNER=$(id -un) INSTALL_GROUP=$(id -gn) BIN_DIR="$T/bin" LIB_DIR="$T/lib" ETC_DIR="$T/etc" BACKUP_ROOT="$T/backups"
mkdir "$T/backups"
mkdir -p "$T/repo"
cp -r host deploy "$T/repo/"
cd "$T/repo" || exit 2

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }
installer() { bash "$T/repo/deploy/install-isolation.sh" 2>&1; }
backups() { ls "$T/backups" | wc -l | tr -d " "; }

echo "old wrapper" > "$T/bin/broker-umask-exec"
OUT=$(installer); RC=$?
ok "I1: a first install succeeds" "$([ $RC = 0 ] && echo 1 || echo 0)" "$OUT"
ok "I2: it installs the new broker-umask-exec at the path the broker already uses" "$(cmp -s host/broker-umask-exec "$T/bin/broker-umask-exec" && echo 1 || echo 0)"
ok "I3: it backs up the file it replaced" "$([ "$(backups)" = 1 ] && grep -qr "old wrapper" "$T/backups" && echo 1 || echo 0)"
ok "I4: curlhome is 0755 with an empty 0644 .curlrc" "$([ "$(file_mode "$T/etc/curlhome")" = 755 ] && [ "$(file_mode "$T/etc/curlhome/.curlrc")" = 644 ] && [ ! -s "$T/etc/curlhome/.curlrc" ] && echo 1 || echo 0)"
ok "I5: all three curl wrappers are installed 0755 and identical to the repo" "$(for w in perplexity-api tailscale-api gemini-image; do cmp -s host/$w "$T/bin/$w" && [ "$(file_mode "$T/bin/$w")" = 755 ] || echo bad; done | grep -q bad && echo 0 || echo 1)"
ok "I6: the gitconfig is installed 0644, identical to the reviewed template" "$(cmp -s deploy/the-broker-gitconfig "$T/etc/gitconfig" && [ "$(file_mode "$T/etc/gitconfig")" = 644 ] && echo 1 || echo 0)"
G=deploy/the-broker-gitconfig
ok "I7: the template carries group sharing and the gh helpers, and no safe.directory entries" "$([ -z "$(git config --file $G --get-all safe.directory)" ] && [ "$(git config --file $G core.sharedRepository)" = group ] && [ "$(git config --file $G --get-all credential.https://github.com.helper | tail -1)" = '!/usr/bin/gh auth git-credential' ] && [ "$(git config --file $G --get-all credential.https://gist.github.com.helper | tail -1)" = '!/usr/bin/gh auth git-credential' ] && echo 1 || echo 0)"
ok "I8: the output ends with a verification section" "$(echo "$OUT" | grep -q '^verification' && echo "$OUT" | grep -q 'install-isolation: ok' && echo 1 || echo 0)"

OUT=$(installer); RC=$?
ok "I9: a second run changes nothing and makes no new backup" "$([ $RC = 0 ] && [ "$(backups)" = 1 ] && echo "$OUT" | grep -q '0 file(s) changed' && echo 1 || echo 0)" "$OUT"

echo junk > "$T/etc/curlhome/.curlrc"; echo "[http]" >> "$T/etc/gitconfig"; echo tampered >> "$T/bin/gemini-image"; chmod 777 "$T/bin/perplexity-api"
OUT=$(installer); RC=$?
ok "I10: tampered content, a non-empty .curlrc and a wrong mode are all repaired" "$([ $RC = 0 ] && [ ! -s "$T/etc/curlhome/.curlrc" ] && cmp -s host/gemini-image "$T/bin/gemini-image" && cmp -s deploy/the-broker-gitconfig "$T/etc/gitconfig" && [ "$(file_mode "$T/bin/perplexity-api")" = 755 ] && echo 1 || echo 0)" "$OUT"
ok "I11: the repair backed the old files up" "$([ "$(backups)" = 2 ] && echo 1 || echo 0)"

rm -rf "$T/bin" "$T/lib" "$T/etc"; mkdir "$T/bin"
ok "I12: the runner is installed 0755 under the lib dir and identical to the repo" "$(installer >/dev/null; cmp -s host/runner.py "$T/lib/runner.py" && [ "$(file_mode "$T/lib/runner.py")" = 755 ] && echo 1 || echo 0)"

rm -rf "$T/bin" "$T/lib" "$T/etc"; mkdir "$T/bin"
chmod g+w host/runner.py
OUT=$(installer); RC=$?
ok "I13: a group-writable source file is refused and nothing is installed" "$([ $RC != 0 ] && [ "$(echo "$OUT" | grep -c 'untrusted source')" = 1 ] && [ ! -e "$T/lib/runner.py" ] && echo 1 || echo 0)" "$OUT"
chmod g-w host/runner.py

chmod 777 "$T/repo"
OUT=$(installer); RC=$?
ok "I14: a world-writable, non-sticky ancestor of the sources is refused" "$([ $RC != 0 ] && [ "$(echo "$OUT" | grep -c 'untrusted source')" = 1 ] && [ ! -e "$T/lib/runner.py" ] && echo 1 || echo 0)" "$OUT"
chmod 755 "$T/repo"
OUT=$(installer); RC=$?
ok "I15: and the same tree installs once the ancestor is fixed" "$([ $RC = 0 ] && [ -e "$T/lib/runner.py" ] && echo 1 || echo 0)" "$OUT"

echo "retired wrapper" > "$T/bin/composio-api"
before=$(backups)
OUT=$(installer); RC=$?
ok "I16: a wrapper that is no longer shipped is backed up and removed" "$([ $RC = 0 ] && [ ! -e "$T/bin/composio-api" ] && [ "$(backups)" = $((before+1)) ] && grep -qr "retired wrapper" "$T/backups" && echo 1 || echo 0)" "$OUT"

echo "$n assertions executed (expected 16), $failed failed"
[ "$failed" = 0 ] && [ "$n" = 16 ]
