#!/usr/bin/env bash
# tools/publish/publish.sh against throwaway repos: a private repo with the
# script in it, and a clone whose origin is the-broker. Nothing is pushed.
set -u
SRC=$(cd "$(dirname "$0")/.." && pwd)/tools/publish/publish.sh
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
pass=0; fail=0
ok() { if [ "$2" = 1 ]; then pass=$((pass+1)); echo "PASS  $1"; else fail=$((fail+1)); echo "FAIL  $1  — ${3:-}"; fi; }
g() { git -c user.name=T -c user.email=t@t -c commit.gpgsign=false "$@"; }

priv=$T/priv
setup() {
  rm -rf "$priv" "$T/clone"
  mkdir -p "$priv/tools/publish" "$priv/docs/deep/er"
  cp "$SRC" "$(dirname "$SRC")/check-links.pl" "$priv/tools/publish/"
  printf '# left out\nsecret.txt\ndocs/My Notes.md\n**/*.priv\n' > "$priv/tools/publish/exclude"
  echo hello > "$priv/README.md"
  echo private > "$priv/secret.txt"
  echo notes > "$priv/docs/My Notes.md"
  echo a > "$priv/top.priv"; echo b > "$priv/docs/deep/er/x.priv"
  echo 'url = "postgres://u:pw@db.example.com/x"' > "$priv/ok.toml"
  g init -q -b main "$priv" && g -C "$priv" add -A && g -C "$priv" commit -qm init
  g -C "$priv" update-ref refs/remotes/origin/main HEAD
  git -C "$priv" config user.name "Test Owner"
  g init -q -b main "$T/clone" && git -C "$T/clone" remote add origin git@github.com:natevick/the-broker.git
  printf '# deny\n\nsecretcorp\n' > "$T/deny"
}
commit_priv() { g -C "$priv" add -A && g -C "$priv" commit -qm "$1" && g -C "$priv" update-ref refs/remotes/origin/main HEAD; }
pub() { PUBLISH_DENY=${DENY:-$T/deny} PUBLISH_SKIP_FETCH=1 "$priv/tools/publish/publish.sh" "$T/clone" 2>&1; }

setup
OUT=$(pub); RC=$?
ok "P1: a clean tree publishes" "$([ $RC = 0 ] && echo 1 || echo 0)" "$OUT"
ok "P2: author and committer are the noreply address" "$([ "$(git -C "$T/clone" log -1 --format='%ae %ce')" = "327614+natevick@users.noreply.github.com 327614+natevick@users.noreply.github.com" ] && echo 1 || echo 0)"
ok "P3: excluded paths, a path with a space, ** globs and the exclude list itself are left out" "$(cd "$T/clone" && [ ! -e secret.txt ] && [ ! -e "docs/My Notes.md" ] && [ ! -e top.priv ] && [ ! -e docs/deep/er/x.priv ] && [ ! -e tools/publish/exclude ] && [ -e tools/publish/publish.sh ] && [ -e ok.toml ] && echo 1 || echo 0)"
OUT=$(pub); ok "P4: publishing again with no change makes no commit" "$(echo "$OUT" | grep -q 'nothing changed' && [ "$(git -C "$T/clone" rev-list --count HEAD)" = 1 ] && echo 1 || echo 0)" "$OUT"

setup; printf 'secretcorp\nnate(vick\n' > "$T/deny"
OUT=$(pub); ok "D1: a deny pattern grep cannot parse refuses" "$(echo "$OUT" | grep -q 'cannot parse' && echo 1 || echo 0)" "$OUT"
setup; printf '# only a comment\n\n' > "$T/deny"
OUT=$(pub); ok "D2: a deny file with no patterns refuses" "$(echo "$OUT" | grep -q 'has no patterns' && echo 1 || echo 0)" "$OUT"
setup; OUT=$(DENY=$T pub); ok "D3: a deny path that is a directory refuses" "$(echo "$OUT" | grep -q 'no deny file' && echo 1 || echo 0)" "$OUT"
setup; printf 'secretcorp\r\n' > "$T/deny"; echo 'owner: SecretCorp' > "$priv/a.md"; commit_priv a
OUT=$(pub); ok "D4: a CRLF deny line still matches, case-insensitively" "$(echo "$OUT" | grep -q '  a.md' && echo 1 || echo 0)" "$OUT"
setup; printf 'owner: secretcorp\n\0\1\2' > "$priv/blob.bin"; commit_priv bin
OUT=$(pub); ok "D5: a binary file is scanned too" "$(echo "$OUT" | grep -q '  blob.bin' && echo 1 || echo 0)" "$OUT"
setup; echo x > "$priv/secretcorp-notes.txt"; commit_priv name
OUT=$(pub); ok "D6: a file name is scanned" "$(echo "$OUT" | grep -q '  secretcorp-notes.txt' && echo 1 || echo 0)" "$OUT"

setup; ln -s /etc/hostname "$priv/link"; commit_priv link
OUT=$(pub); ok "S1: a symlink refuses" "$(echo "$OUT" | grep -q 'symlinks' && echo 1 || echo 0)" "$OUT"
setup; echo "k=AKIA$(printf 'ABCDEFGHIJKLMNOP')" > "$priv/k.txt"; commit_priv key
OUT=$(pub); ok "S2: an AWS access key id refuses" "$(echo "$OUT" | grep -q '  k.txt' && echo 1 || echo 0)" "$OUT"
setup; echo 'DATABASE_URL=postgres''://u:hunter2@prod-db.internal.co/app' > "$priv/db.env.example"; commit_priv pg
OUT=$(pub); ok "S3: a postgres URL with a real host and password refuses; example.com does not" "$(echo "$OUT" | grep -q '  db.env.example' && ! echo "$OUT" | grep -q 'ok.toml' && echo 1 || echo 0)" "$OUT"

setup; printf 'nope.txt\n' >> "$priv/tools/publish/exclude"; commit_priv typo
OUT=$(pub); ok "E1: an exclude entry that matches nothing refuses" "$(echo "$OUT" | grep -q 'matches no tracked file' && echo 1 || echo 0)" "$OUT"
setup; echo more >> "$priv/README.md"; g -C "$priv" commit -qam ahead
OUT=$(pub); ok "E2: HEAD ahead of origin/main refuses" "$(echo "$OUT" | grep -q 'not origin/main' && echo 1 || echo 0)" "$OUT"
setup; git -C "$T/clone" remote set-url --push origin git@github.com:someone/else.git
OUT=$(pub); ok "E3: a push URL that is not the-broker refuses" "$(echo "$OUT" | grep -q 'pushes to' && echo 1 || echo 0)" "$OUT"
setup; echo dirty >> "$priv/README.md"
OUT=$(pub); ok "E4: uncommitted changes in the private repo refuse" "$(echo "$OUT" | grep -q 'uncommitted' && echo 1 || echo 0)" "$OUT"

setup
OUT=$(GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=author.email GIT_CONFIG_VALUE_0=me@work.example GIT_CONFIG_KEY_1=committer.email GIT_CONFIG_VALUE_1=me@work.example pub); RC=$?
ok "I1: identity set through GIT_CONFIG_* is overridden" "$([ $RC = 0 ] && [ "$(git -C "$T/clone" log -1 --format='%ae %ce')" = "327614+natevick@users.noreply.github.com 327614+natevick@users.noreply.github.com" ] && echo 1 || echo 0)" "$OUT"
setup; mkdir -p "$T/hooks"; printf '#!/bin/sh\necho "Signed-off-by: me@work.example" >> "$1"\n' > "$T/hooks/prepare-commit-msg"; chmod +x "$T/hooks/prepare-commit-msg"
OUT=$(GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.hooksPath GIT_CONFIG_VALUE_0=$T/hooks pub); RC=$?
ok "I2: commit hooks do not run" "$([ $RC = 0 ] && [ "$(git -C "$T/clone" log -1 --format=%B)" = "Release $(date +%Y-%m-%d)" ] && echo 1 || echo 0)" "$OUT"

setup; pub > /dev/null; printf 'ok.toml\n' >> "$priv/tools/publish/exclude"; commit_priv drop
OUT=$(pub); ok "C1: a file excluded after a release is removed by the next one" "$([ ! -e "$T/clone/ok.toml" ] && [ -z "$(git -C "$T/clone" ls-files ok.toml)" ] && echo 1 || echo 0)" "$OUT"
setup; git -C "$T/clone" remote set-url origin git@github.com:someone/else.git
OUT=$(pub); ok "C2: a fetch URL that is not the-broker refuses" "$(echo "$OUT" | grep -q "origin is" && echo 1 || echo 0)" "$OUT"
setup; git -C "$T/clone" remote set-url --add --push origin git@github.com:natevick/the-broker.git; git -C "$T/clone" remote set-url --add --push origin git@github.com:someone/else.git
OUT=$(pub); ok "C3: a second push URL that is not the-broker refuses" "$(echo "$OUT" | grep -q 'pushes to git@github.com:someone/else.git' && echo 1 || echo 0)" "$OUT"
setup; echo stray > "$T/clone/stray.txt"
OUT=$(pub); ok "C4: uncommitted changes in the clone refuse" "$(echo "$OUT" | grep -q "$T/clone has uncommitted" && echo 1 || echo 0)" "$OUT"
setup; printf 'x\0\1 postgres''://u:hunter2@prod-db.internal.co/app\n' > "$priv/dump.bin"; commit_priv pgbin
OUT=$(pub); ok "S4: a postgres URL inside a binary file refuses" "$(echo "$OUT" | grep -q '  dump.bin' && echo 1 || echo 0)" "$OUT"
setup; git -C "$priv" config --unset user.name
OUT=$(HOME=$T/nohome XDG_CONFIG_HOME=$T/nohome GIT_CONFIG_NOSYSTEM=1 pub); ok "I3: with no user.name it refuses and says why" "$(echo "$OUT" | grep -q 'set git user.name' && echo 1 || echo 0)" "$OUT"

setup; mkdir -p "$T/badgrep"; printf '#!/bin/sh\ncase "$1" in -rlE) exit 2 ;; esac\nexec %s "$@"\n' "$(command -v grep)" > "$T/badgrep/grep"; chmod +x "$T/badgrep/grep"
OUT=$(PATH=$T/badgrep:$PATH pub); RC=$?
ok "S5: a scan that errors refuses instead of passing" "$([ $RC != 0 ] && echo "$OUT" | grep -q 'a scan failed' && [ -z "$(git -C "$T/clone" log --oneline 2>/dev/null)" ] && echo 1 || echo 0)" "$OUT"

setup; printf 's/secretcorp/acme/g;\n' > "$priv/tools/publish/rename.pl"; mkdir -p "$priv/secretcorp-dir"; echo 'run by secretcorp' > "$priv/secretcorp-dir/secretcorp.sh"; chmod 755 "$priv/secretcorp-dir/secretcorp.sh"; commit_priv rename
OUT=$(pub); RC=$?
ok "R1: rename.pl rewrites text and paths, keeps modes, and is not published" "$([ $RC = 0 ] && [ "$(cat "$T/clone/acme-dir/acme.sh" 2>/dev/null)" = "run by acme" ] && [ -x "$T/clone/acme-dir/acme.sh" ] && [ ! -e "$T/clone/secretcorp-dir" ] && [ ! -e "$T/clone/tools/publish/rename.pl" ] && echo 1 || echo 0)" "$OUT"
setup; printf 's/secretcorp/acme/g;\n' > "$priv/tools/publish/rename.pl"; echo a > "$priv/secretcorp.txt"; echo b > "$priv/acme.txt"; commit_priv clash
OUT=$(pub); ok "R2: a rename onto an existing path refuses" "$(echo "$OUT" | grep -q 'would overwrite' && [ -z "$(git -C "$T/clone" log --oneline 2>/dev/null)" ] && echo 1 || echo 0)" "$OUT"

links() { setup; mkdir -p "$priv/docs/sub"; printf '# Guide\n\n## The `run` step, twice\n\n## Same\n\n## Same\n' > "$priv/docs/guide.md"; printf "$1" > "$priv/docs/sub/a.md"; commit_priv links; }
none() { [ -z "$(git -C "$T/clone" log --oneline 2>/dev/null)" ]; }
links 'Text\n\n[x](../gone.md)\n'
OUT=$(pub); ok "L1: a link to a file that is not there refuses, and names the page, the line and the link" "$(echo "$OUT" | grep -qF '  docs/sub/a.md:3: ../gone.md (no such file)' && none && echo 1 || echo 0)" "$OUT"
links '[x](<../My Notes.md>)\n[y](../../secret.txt)\n'
OUT=$(pub); ok "L2: links to files that are left out of the copy refuse" "$(echo "$OUT" | grep -qF 'a.md:1: ../My Notes.md (no such file)' && echo "$OUT" | grep -qF 'a.md:2: ../../secret.txt (no such file)' && none && echo 1 || echo 0)" "$OUT"
links '[x](../guide.md#the-walk-step)\n[y](#nowhere)\n'
OUT=$(pub); ok "L3: a heading that is not there refuses" "$(echo "$OUT" | grep -qF 'a.md:1: ../guide.md#the-walk-step (no such heading)' && echo "$OUT" | grep -qF 'a.md:2: #nowhere (no such heading)' && none && echo 1 || echo 0)" "$OUT"
links '[x](../Guide.md)\n[y](../../../out.md)\n\n[z]: ../gone.md\n'
OUT=$(pub); ok "L4: another spelling of a name, a path out of the copy and a dead reference link refuse" "$([ "$(echo "$OUT" | grep -c '(no such file)')" = 3 ] && none && echo 1 || echo 0)" "$OUT"
links '# Top\n\n[a](../guide.md#the-run-step-twice) [b](../guide.md#same-1) [`c`](#top) [d](/ok.toml) [e](..) ![f](../../README.md "t")\n[g](https://example.com/x#y) [h](mailto:a@example.com)\n\n```\n[i](gone.md)\n```\n\nWrite `[j](gone.md)`.\n'
OUT=$(pub); RC=$?
ok "L5: good links, other sites and links in code publish" "$([ $RC = 0 ] && ! none && echo 1 || echo 0)" "$OUT"
setup; rm "$priv/tools/publish/check-links.pl"; commit_priv unchecked
OUT=$(pub); ok "L6: without the link check it refuses" "$(echo "$OUT" | grep -q 'their check failed' && none && echo 1 || echo 0)" "$OUT"

cases() {
  setup; cp "$(dirname "$SRC")/drop-cases.pl" "$priv/tools/publish/"; mkdir -p "$priv/test/diff/corpus" "$priv/test/diff/answers"
  printf '{"id":"a.1","fn":"f"}\n{"id":"a.10","fn":"f"}\n' > "$priv/test/diff/corpus/a.jsonl"
  printf 'a.1\t{}\na.10\t{}\n' > "$priv/test/diff/answers/a.tsv"; printf 'a.1\tx\ty\nb.2\tx\ty\n' > "$priv/test/diff/known-divergences.txt"
  printf "$1" > "$priv/tools/publish/drop-cases"; commit_priv cases
}
if [ -e "$(dirname "$SRC")/drop-cases.pl" ]; then
  cases 'a.1\nb.2\n'
  OUT=$(pub); RC=$?
  ok "K1: a listed case leaves the corpus, its answers and the known divergences, and the list is not published" "$([ $RC = 0 ] && [ "$(cat "$T/clone/test/diff/corpus/a.jsonl")" = '{"id":"a.10","fn":"f"}' ] && [ "$(cut -f1 "$T/clone/test/diff/answers/a.tsv")" = a.10 ] && [ ! -s "$T/clone/test/diff/known-divergences.txt" ] && [ -z "$(ls "$T/clone/tools/publish" | grep drop-cases)" ] && echo 1 || echo 0)" "$OUT"
  cases 'a.1\na.2\n'
  OUT=$(pub); ok "K2: a listed case that does not exist refuses" "$(echo "$OUT" | grep -q 'no such case: a.2' && [ -z "$(git -C "$T/clone" log --oneline 2>/dev/null)" ] && echo 1 || echo 0)" "$OUT"
  excepted() {
    setup; cp "$(dirname "$SRC")/deny-except.pl" "$priv/tools/publish/"; printf 'lib/secretcorp is a package\n' > "$priv/a.txt"
    printf 'a.txt\tlib/secretcorp\n' > "$priv/tools/publish/deny-except"; eval "$1"; commit_priv except
  }
  excepted :
  OUT=$(pub); RC=$?
  ok "X1: an excepted text in its own file publishes, and the list does not" "$([ $RC = 0 ] && grep -q lib/secretcorp "$T/clone/a.txt" && [ -z "$(ls "$T/clone/tools/publish" | grep deny-except)" ] && echo 1 || echo 0)" "$OUT"
  excepted 'echo "made by secretcorp" >> "$priv/a.txt"'
  OUT=$(pub); ok "X2: the same word elsewhere in that file refuses" "$(echo "$OUT" | grep -q '^  a.txt$' && [ -z "$(git -C "$T/clone" log --oneline 2>/dev/null)" ] && echo 1 || echo 0)" "$OUT"
  excepted 'cp "$priv/a.txt" "$priv/b.txt"'
  OUT=$(pub); ok "X3: the excepted text in another file refuses, and only that file is named" "$(echo "$OUT" | grep -q '^  b.txt$' && ! echo "$OUT" | grep -q '^  a.txt$' && echo 1 || echo 0)" "$OUT"
  excepted 'echo "lib/secretcorps" > "$priv/a.txt"'
  OUT=$(pub); ok "X4: a longer word that starts with the text is not excepted, and an unused entry refuses" "$(echo "$OUT" | grep -q "'lib/secretcorp' is not in a.txt" && [ -z "$(git -C "$T/clone" log --oneline 2>/dev/null)" ] && echo 1 || echo 0)" "$OUT"
  excepted 'printf "a.txt\n" > "$priv/tools/publish/deny-except"'
  OUT=$(pub); ok "X5: an entry with no text refuses" "$(echo "$OUT" | grep -q 'no text to except' && echo 1 || echo 0)" "$OUT"
  expected=41
else
  expected=34
fi

echo
echo "$((pass+fail)) assertions executed (expected $expected), $fail failed"
[ $fail = 0 ] && [ $((pass+fail)) = $expected ]
