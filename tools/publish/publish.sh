#!/usr/bin/env bash
# Publish this private repo's HEAD to the public reference repo as one commit.
#
#   tools/publish/publish.sh <clone of natevick/the-broker> [--push]
#
# It copies the files at HEAD (never the working tree, never history) into the
# clone, leaving out the paths in tools/publish/exclude, that file and rename.pl.
# When tools/publish/rename.pl exists it rewrites the copy's text and file
# names to generic ones (see that file); the deny scan runs on the result.
# It refuses when:
#   - HEAD is not origin/main, or either repo has uncommitted changes
#   - the clone's fetch or push URL is not the-broker
#   - an exclude entry matches no tracked file
#   - the copy holds a symlink
#   - any file name or content matches a secret pattern below, or a line of
#     the deny file (~/.config/publish-deny/patterns: one extended regex per
#     line, case-insensitive, # comments and blank lines skipped; required,
#     never committed anywhere)
# The commit's author and committer are the GitHub noreply address, checked
# before anything is pushed. Without --push it stops after the commit and
# prints the push command.
set -euo pipefail
export LC_ALL=C

PUBLIC_REPO=natevick/the-broker
NOREPLY=327614+natevick@users.noreply.github.com
DENY="${PUBLISH_DENY:-$HOME/.config/publish-deny/patterns}"
SKIP_FETCH="${PUBLISH_SKIP_FETCH:-}" # tests only: they have no network remote

die() { echo "publish: $*" >&2; exit 1; }

[ $# -ge 1 ] && [ $# -le 2 ] || die "usage: $0 <clone of $PUBLIC_REPO> [--push]"
clone=$1
push=0
if [ $# = 2 ]; then [ "$2" = --push ] || die "unknown option $2"; push=1; fi

root=$(git -C "$(dirname "$(readlink -f "$0")")" rev-parse --show-toplevel)
[ -z "$(git -C "$root" status --porcelain)" ] || die "the private repo has uncommitted changes; commit or drop them first"
[ -n "$SKIP_FETCH" ] || git -C "$root" fetch -q origin main
[ "$(git -C "$root" rev-parse HEAD)" = "$(git -C "$root" rev-parse origin/main)" ] || die "HEAD is not origin/main; publish only what is merged"

[ -d "$clone/.git" ] || die "$clone is not a git clone"
clone=$(cd "$clone" && pwd -P)
public_url() {
  case "$1" in
    "git@github.com:$PUBLIC_REPO"|"git@github.com:$PUBLIC_REPO.git"|"https://github.com/$PUBLIC_REPO"|"https://github.com/$PUBLIC_REPO.git") return 0 ;;
  esac
  return 1
}
fetch_urls=$(git -C "$clone" remote get-url --all origin 2>/dev/null) || die "$clone has no origin remote"
push_urls=$(git -C "$clone" remote get-url --push --all origin)
while IFS= read -r u; do public_url "$u" || die "$clone's origin is $u, not $PUBLIC_REPO"; done <<< "$fetch_urls"
while IFS= read -r u; do public_url "$u" || die "$clone pushes to $u, not $PUBLIC_REPO"; done <<< "$push_urls"
name=$(git -C "$root" config user.name) || die "set git user.name; it is the public commit's author name"
[ -z "$(git -C "$clone" status --porcelain)" ] || die "$clone has uncommitted changes"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
stage=$work/stage
mkdir -m 755 "$stage"

# Deny patterns: skip comments and blank lines, drop CRs, need at least one,
# and refuse a file grep cannot parse (a bad regex must never turn the check off).
[ -f "$DENY" ] || die "no deny file at $DENY; write one regex per line (your email, work names, account ids)"
grep -vE '^[[:space:]]*(#|$)' "$DENY" | tr -d '\r' > "$work/deny" || true
[ -s "$work/deny" ] || die "$DENY has no patterns"
rc=0; grep -qiE -f "$work/deny" < /dev/null || rc=$?
[ $rc = 1 ] || die "$DENY has a pattern grep cannot parse"

# Excludes become git pathspecs, so globs, ** and spaces work and nothing
# outside the archive is touched. An entry that matches nothing is a typo.
specs=(':(exclude)tools/publish/exclude' ':(exclude)tools/publish/rename.pl' ':(exclude)tools/publish/drop-cases' ':(exclude)tools/publish/drop-cases.pl' ':(exclude)tools/publish/deny-except' ':(exclude)tools/publish/deny-except.pl')
while IFS= read -r line || [ -n "$line" ]; do
  line=${line%$'\r'}
  case "$line" in ''|'#'*) continue ;; esac
  case "$line" in /*|*..*) die "exclude entry '$line' must be a relative path inside the repo" ;; esac
  [ -n "$(git -C "$root" ls-files -- ":(glob)$line")" ] || die "exclude entry '$line' matches no tracked file"
  specs+=(":(exclude,glob)$line")
done < "$root/tools/publish/exclude"
git -C "$root" archive HEAD -- . "${specs[@]}" | tar -x -C "$stage"

if [ -f "$root/tools/publish/drop-cases" ]; then
  find "$stage/test/diff" -type f \( -name '*.jsonl' -o -name '*.tsv' -o -name known-divergences.txt \) -print0 |
    xargs -0 perl "$root/tools/publish/drop-cases.pl" "$root/tools/publish/drop-cases" || die "tools/publish/drop-cases does not match the corpus"
fi

# Generic names: tools/publish/rename.pl (when present; left out of the public
# copy) rewrites every text file, then every path, deepest first.
rename=$root/tools/publish/rename.pl
if [ -f "$rename" ]; then
  (cd "$stage" && find . -type f -print0 | xargs -0r grep -lI --null '' | xargs -0r perl -i -p "$rename") || die "the rename map failed"
  (cd "$stage" && find . -mindepth 1 -depth | sed 's|^\./||') | while IFS= read -r p; do
    dir=$(dirname "$p"); base=$(basename "$p")
    new=$(printf '%s\n' "$base" | perl -p "$rename") || die "the rename map failed on $p"
    [ "$new" = "$base" ] && continue
    [ ! -e "$stage/$dir/$new" ] || die "renaming $p to $new would overwrite a file"
    mv "$stage/$p" "$stage/$dir/$new"
  done
fi

links=$(cd "$stage" && find . -type l | sed 's|^\./||')
[ -z "$links" ] || die "refusing; the copy holds symlinks:"$'\n'"$links"

# Generic secret shapes. This repo's placeholders (tskey-auth-xxxx, AKIA-TEST…,
# user:pw@db.example.com) do not match.
generic='-----BEGIN [A-Z ]*PRIVATE KEY|(AKIA|ASIA)[0-9A-Z]{16}|(aws_secret_access_key|AWS_SECRET_ACCESS_KEY)["'"'"' ]*[:=]["'"'"' ]*[A-Za-z0-9/+]{40}|gh[pousr]_[A-Za-z0-9]{36}|github_pat_[A-Za-z0-9_]{22,}|sk-ant-[A-Za-z0-9_-]{20,}|sk-(proj-)?[A-Za-z0-9_-]{40,}|xai-[A-Za-z0-9]{40,}|pplx-[A-Za-z0-9]{40,}|xox[abeprs][.-][0-9A-Za-z-]{10,}|xapp-[0-9]+-[A-Za-z0-9-]{10,}|tskey-[a-z]+-[A-Za-z0-9]{4,}-[A-Za-z0-9]{10,}|ops_eyJ[A-Za-z0-9_-]{20,}|AIza[0-9A-Za-z_-]{35}|f[mo][12]r?_[A-Za-z0-9+/=_-]{20,}|FlyV1 [A-Za-z0-9+/=_,-]{20,}|NRAK-[A-Z0-9]{27}|hbp_[A-Za-z0-9]{20,}|eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}'
pgurl='postgres(ql)?://[^:/@[:space:]]+:[^@/[:space:]]+@[^/[:space:]?"'"'"']+'
scan() { local out=$1 rc=0; shift; "$@" > "$out" || rc=$?; [ $rc -le 1 ] || die "a scan failed (grep exit $rc)"; }
scan "$work/generic" grep -rlE -- "$generic" "$stage"
scan "$work/denied" grep -rliE -f "$work/deny" "$stage"
except=$root/tools/publish/deny-except
if [ -f "$except" ]; then
  : > "$work/cleared"
  cut -f1 "$except" | sort -u > "$work/excepted"
  while IFS= read -r f; do
    [ -f "$stage/$f" ] || die "deny-except names '$f', which is not in the copy"
    perl "$except.pl" "$except" "$f" < "$stage/$f" > "$work/rest" || die "tools/publish/deny-except does not match the copy"
    scan "$work/left" grep -iE -f "$work/deny" "$work/rest"
    if [ ! -s "$work/left" ]; then echo "$stage/$f" >> "$work/cleared"; fi
  done < "$work/excepted"
  if [ -s "$work/cleared" ]; then
    scan "$work/kept" grep -vxF -f "$work/cleared" "$work/denied"
    mv "$work/kept" "$work/denied"
  fi
fi
scan "$work/pg" grep -rlE -- "$pgurl" "$stage"
(cd "$stage" && find . -mindepth 1 | sed 's|^\./||') > "$work/names"
scan "$work/badnames" grep -iE -f "$work/deny" "$work/names"
: > "$work/pgreal"
while IFS= read -r f; do
  grep -aoE -- "$pgurl" "$f" > "$work/urls"
  scan "$work/real" grep -vE '@(([^/]*\.)?example\.(com|org|net)|[^/]*\.invalid|localhost|127\.0\.0\.1)([:/]|$)' "$work/urls"
  [ ! -s "$work/real" ] || echo "$f" >> "$work/pgreal"
done < "$work/pg"
cat "$work/generic" "$work/denied" "$work/pgreal" | sed "s#^$stage/##" | cat - "$work/badnames" | sort -u > "$work/hits"
if [ -s "$work/hits" ]; then
  echo "publish: refusing; these files match a secret or deny pattern:" >&2
  sed 's/^/  /' "$work/hits" >&2
  exit 1
fi

perl "$root/tools/publish/check-links.pl" "$stage" > /dev/null || die "refusing; these links in the copy lead nowhere, or their check failed (listed above)"

# Replace the clone's files with the staged tree; .git stays.
find "$clone" -mindepth 1 -maxdepth 1 ! -name .git -exec rm -rf {} +
cp -a "$stage/." "$clone/"
git -C "$clone" add -A
if git -C "$clone" diff --cached --quiet; then
  echo "publish: nothing changed since the last release"
  exit 0
fi

# The environment beats every config layer (global, includes, GIT_CONFIG_*),
# so the identity is set here, hooks are off, and the result is checked.
message="Release $(date +%Y-%m-%d)"
git -C "$clone" config user.email "$NOREPLY"
git -C "$clone" config user.name "$name"
GIT_AUTHOR_NAME="$name" GIT_AUTHOR_EMAIL="$NOREPLY" GIT_COMMITTER_NAME="$name" GIT_COMMITTER_EMAIL="$NOREPLY" \
  git -C "$clone" -c core.hooksPath=/dev/null -c commit.gpgsign=false commit -q --no-verify -m "$message"
[ "$(git -C "$clone" log -1 --format='%ae %ce')" = "$NOREPLY $NOREPLY" ] || die "the commit is not authored by $NOREPLY; not pushing. Inspect $clone"
[ "$(git -C "$clone" log -1 --format='%B')" = "$message" ] || die "the commit message was changed; not pushing. Inspect $clone"
git -C "$clone" log -1 --format='publish: committed %h as %an <%ae>, committer <%ce>'
if [ $push = 1 ]; then
  git -C "$clone" push -q --no-follow-tags origin HEAD:main
  echo "publish: pushed to $PUBLIC_REPO"
else
  echo "publish: review it, then: git -C $clone push --no-follow-tags origin HEAD:main"
fi
