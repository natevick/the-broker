#!/usr/bin/env bash
# shellcheck disable=SC2016
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
ROOT=$PWD
[ "$(id -u)" != 0 ] || { echo "run as a normal user: the check refuses root" >&2; exit 2; }
command -v go >/dev/null 2>&1 || { echo "needs go on PATH" >&2; exit 2; }

T=$(mktemp -d "${TMPDIR:-/tmp}/policy-check.XXXXXX") || exit 2
T=$(cd "$T" && pwd -P)
trap 'chmod -R u+rwX "$T" 2>/dev/null; rm -rf "$T"' EXIT
unset POLICY_PATH BROKER_SITE_CONFIG BROKER_ENV_FILE BROKER_POLICY_CHECK_TIMEOUT

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }

run() { OUT=$("$@" 2>"$T/stderr"); RC=$?; ERR=$(cat "$T/stderr"); }

expect() {
  local name=$1 want=$2 text=$3 line other verdict=0
  if [ "$want" = 0 ]; then line=$OUT other=$ERR; else line=$ERR other=$OUT; fi
  if [ "$RC" = "$want" ] && [[ $line == "policy-check: "*"$text"* ]] && [ -z "$other" ] && [[ $line != *$'\n'* ]] && [ "${#line}" -lt 1200 ]; then verdict=1; fi
  ok "$name" "$verdict" "rc=$RC out=$OUT err=$ERR"
}

holds() { local name=$1; shift; if "$@"; then ok "$name" 1; else ok "$name" 0 "rc=$RC out=$OUT err=$ERR"; fi; }

mkdir "$T/bin dir" "$T/a policy dir" "$T/work"
BIN="$T/bin dir/the-broker"
CGO_ENABLED=0 go build -o "$BIN" ./cmd/the-broker || { echo "go build failed" >&2; exit 2; }
SITE=$ROOT/config/site.example.json
P="$T/a policy dir/policy file.yaml"
write() { printf '%b' "$2" > "$1"; }
policy() { write "$P" "$1"; }
cd "$T/work" || exit 2
check() { run "$BIN" policy-check "$@"; }
base='default: ask\nautoApproveReads: false\nrules:\n  - match: "ls"\n    action: ask\n'

private=0
if [ -f "$ROOT/policy.yaml" ]; then
  private=1
  check "$ROOT/policy.yaml" "$ROOT/config/site.json"
  expect "policy.yaml passes" 0 "$ROOT/policy.yaml loads and passes lint; site: $ROOT/config/site.json"
fi

check "$ROOT/policy.example.yaml" "$SITE"
expect "policy.example.yaml passes, and its GCP profiles are named" 0 '2 GCP profile(s): example-ro, example-rw'
awk '/^gcp_profiles:/{skip=1;next} skip && /^[^ #]/{skip=0} !skip' "$ROOT/policy.example.yaml" > "$P"
check "$P" "$SITE"
expect "without gcp_profiles it passes too, in a path with spaces" 0 "$P loads and passes lint"
holds "and the line says there are none" eval '[[ $OUT == *"no GCP profiles"* ]]'
digest=$( { sha256sum "$BIN" 2>/dev/null || shasum -a 256 "$BIN"; } | cut -d' ' -f1)
holds "the ok line names the binary and its hash" eval '[[ $OUT == *"binary $BIN sha256 $digest" ]]'

policy "$base"'# a\xe2\x80\xa8b\n'
check "$P" "$SITE"
expect "U+2028 is refused and named" 4 '[policy] INVALID: YAML parse failed: U+2028 LINE SEPARATOR'
policy "$base"'# a\xc2\x85b\n'
check "$P" "$SITE"
expect "U+0085 is refused and named" 4 'U+0085 NEXT LINE is refused'
policy "$base"'# echo ! x\n'
check "$P" "$SITE"
expect "a bare ! is refused and named" 4 'a bare `!` tag is refused'
policy 'default: ask\nrules:\n  - match: "ls \\/tmp"\n    action: ask\n'
check "$P" "$SITE"
expect "an escaped slash is refused and named" 4 'unknown escape character'
policy 'default: ask\nrules:\n  - match: "ls"\n    action: !!binary aGk=\n'
check "$P" "$SITE"
expect "a binary value is refused" 4 "lint fails for $P: "
policy 'default: allow\nrules: []\n'
check "$P" "$SITE"
expect "default: allow fails lint" 4 '[policy] INVALID: `default: allow` is forbidden'
policy 'default: ask\nrules: [\n'
check "$P" "$SITE"
expect "a YAML syntax error fails lint" 4 '[policy] INVALID: YAML parse failed'
policy 'default: ask\nrules:\n  - match: "bash **"\n    action: allow\n'
check "$P" "$SITE"
expect "a canary bypass fails lint" 4 'resolves to ALLOW'
policy 'default: ask\nrules:\n  - match: "aws * list-* **"\n    action: allow\n'
check "$P" "$SITE"
expect "an open allow rule fails lint" 4 'aws * list-* **'
policy "$base"'gcp_profiles: nope\n'
check "$P" "$SITE"
expect "a gcp_profiles section that is no mapping fails lint" 4 '[policy] INVALID: gcp_profiles must be a mapping'
policy "$base"'gcp_profiles: {}\n'
check "$P" "$SITE"
expect "an empty gcp_profiles section passes" 0 'no GCP profiles'

mkdir "$T/canary policy"
C="$T/canary policy/policy.yaml"
write "$C" "$base"'# CANARY-7f3a a private note\n'
cp "$C" "$T/canary.before"
: > "$T/marker"
check "$C" "$SITE"
holds "nothing is written next to the policy or in the working directory, and the policy is unchanged" eval '[ "$RC" = 0 ] && [ "$(ls -A "$T/canary policy")" = policy.yaml ] && [ -z "$(ls -A "$T/work")" ] && cmp -s "$C" "$T/canary.before" && [ ! "$C" -nt "$T/marker" ]'
holds "a pass does not print the policy" eval '[[ $OUT != *CANARY-7f3a* ]]'
printf '# a\xe2\x80\xa8b\n' >> "$C"
check "$C" "$SITE"
holds "nor does a failure" eval '[ "$RC" = 4 ] && [[ $ERR != *CANARY-7f3a* ]]'

policy "$base"
check "$T/absent.yaml" "$SITE"
expect "a missing file" 5 "no such policy file: $T/absent.yaml"
check "$T/a policy dir" "$SITE"
expect "a directory" 5 'not a regular file'
mkfifo "$T/pipe"
check "$T/pipe" "$SITE"
expect "a named pipe is refused instead of waited for" 5 'not a regular file'
chmod 000 "$P"
check "$P" "$SITE"
expect "an unreadable file" 5 'not readable'
chmod 600 "$P"
check "" "$SITE"
expect "an empty path argument" 5 'usage:'
check "$P"
expect "one argument" 5 'usage:'
check "$P" "$SITE" "$SITE"
expect "three arguments" 5 'usage:'
check --help
expect "an option" 5 'usage: the-broker policy-check <policy.yaml> <site.json> (broker-policy-check-v1)'
run env BROKER_POLICY_CHECK_TIMEOUT=0 "$BIN" policy-check "$P" "$SITE"
expect "a time limit of zero is refused" 5 'BROKER_POLICY_CHECK_TIMEOUT'

check "$P" "$T/no site.json"
expect "a site config that is not there is allowed, as in the daemon, and named" 0 "site: no $T/no site.json"
printf '{' > "$T/bad.json"
check "$P" "$T/bad.json"
expect "a site config the daemon refuses" 5 "the site config is refused: $T/bad.json"

cd "$T/a policy dir" || exit 2
cp "$SITE" "$T/site.json"
run "../bin dir/the-broker" policy-check "policy file.yaml" ../site.json
expect "relative arguments are read from the current directory" 0 "$P loads and passes lint; site: $T/site.json"

cd "$T/work" || exit 2
printf '  POLICY_PATH = /srv/policy.yaml\n' > .env
check "$P" "$SITE"
expect "a .env that moves the policy stops the check" 5 '.env sets POLICY_PATH to another file'
run env POLICY_PATH="$P" "$BIN" policy-check "$P" "$SITE"
expect "but not when POLICY_PATH is exported, which wins in the daemon too" 0 "$P loads"
run env BROKER_ENV_FILE="$T/none.env" "$BIN" policy-check "$P" "$SITE"
expect "nor when BROKER_ENV_FILE names another file" 0 "$P loads"
printf '\xef\xbb\xbfBROKER_SITE_CONFIG=/srv/site.json\n' > .env
check "$P" "$SITE"
expect "a .env that moves the site config stops the check" 5 '.env sets BROKER_SITE_CONFIG to another file'
printf '# POLICY_PATH=/srv/policy.yaml\nOTHER=1\n' > .env
check "$P" "$SITE"
expect "a commented line does not" 0 "$P loads"
chmod 000 .env
check "$P" "$SITE"
expect "a .env that cannot be read stops the check" 5 'cannot read'
chmod 600 .env

expected=$((36 + private))
echo "$n assertions executed (expected $expected), $failed failed"
[ "$failed" = 0 ] && [ "$n" = "$expected" ]
