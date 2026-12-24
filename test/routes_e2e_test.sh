#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
BASE=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
[ -w "$BASE" ] || BASE=$(cd "${TMPDIR:-/tmp}" && pwd -P)
ROOT=$(mktemp -d "$BASE/re.XXXXXX")
. test/fixtures/host_isolation.sh
. test/fixtures/broker_impl.sh
broker_cmd || exit 2
trap 'killgrp "${BROKER_PID:-}"; [ -n "${KEEP:-}" ] && echo "kept: $ROOT" || rm -rf "$ROOT"' EXIT

mkdir -p "$ROOT/broker" "$ROOT/run" "$ROOT/aws"
SOCK="$ROOT/run/exec.sock"
APPROVE="$ROOT/run/approve.sock"
cat > "$ROOT/aws/config" <<'AWS'
[sso-session ops]
sso_start_url = https://example.awsapps.com/start
sso_region = us-east-1

[profile alpha-ro]
sso_session = ops
sso_account_id = 111111111111
sso_role_name = ReadOnly
region = us-west-2

[profile alpha-rw]
sso_session = ops
sso_account_id = 111111111111
sso_role_name = Admin
region = us-east-1
AWS
cat > "$ROOT/broker/policy.yaml" <<'POL'
default: ask
rules:
  - match: "echo *"
    action: allow
  - match: "rm -rf *"
    action: deny
aws_profiles:
  alpha-ro: allow
  alpha-rw: ask
POL

BROKER_SOCKET="$SOCK" POLICY_PATH="$ROOT/broker/policy.yaml" GRANTS_PATH="$ROOT/broker/grants.json" AUDIT_PATH="$ROOT/run/audit.jsonl" \
  QUEUE_PATH="$ROOT/run/queue.jsonl" APPROVE_SOCKET="$APPROVE" BROKER_ENV_FILE="$ROOT/none.env" \
  AWS_HOME="$ROOT/aws" AWS_CONFIG_FILE="$ROOT/aws/config" AWS_SSO_CACHE_DIR="$ROOT/aws/sso/cache" \
  setsid "${BROKER_CMD[@]}" > "$ROOT/broker.log" 2>&1 &
BROKER_PID=$!
for _ in $(seq 1 60); do [ -S "$SOCK" ] && [ -S "$APPROVE" ] && break; sleep 0.25; done
[ -S "$SOCK" ] || { echo "FAIL: broker never opened its socket"; cat "$ROOT/broker.log"; exit 2; }

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }
has() { case "$1" in *"$2"*) echo 1;; *) echo 0;; esac; }
req() { curl -s --max-time 15 -w '\n%{http_code}' --unix-socket "$SOCK" "$@"; }
body_of() { printf '%s' "$1" | sed '$d'; }
code_of() { printf '%s' "$1" | tail -n 1; }
jf() { python3 -I -c 'import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))' "$1"; }

R=$(req http://localhost/status)
B=$(body_of "$R")
ok "R1: GET /status is 200 JSON" "$([ "$(code_of "$R")" = 200 ] && echo 1 || echo 0)" "$R"
ok "R1b: /status reports mode normal and no bypass expiry" "$([ "$(echo "$B" | jf "d['mode']")" = normal ] && [ "$(echo "$B" | jf "d['expiresAt']")" = None ] && echo 1 || echo 0)" "$B"
ok "R1c: /status reports the policy lint as ok with no errors" "$([ "$(echo "$B" | jf "d['policyLint']")" = "{'ok': True, 'errors': []}" ] && echo 1 || echo 0)" "$B"
ok "R1d: /status carries the op block with the secret hold counters" "$([ "$(echo "$B" | jf "sorted(d['op']['secretHold'])")" = "['fallbacks', 'held', 'hits', 'misses', 'readsLast10m', 'ttlMs']" ] && echo 1 || echo 0)" "$B"
ok "R1e: /status carries requestCount and idMismatches as numbers" "$([ "$(echo "$B" | jf "type(d['requestCount']).__name__ + type(d['idMismatches']).__name__")" = intint ] && echo 1 || echo 0)" "$B"
ok "R1f: /status field names are exactly the documented set" "$([ "$(echo "$B" | jf "sorted(d)")" = "['expiresAt', 'idMismatches', 'mode', 'op', 'policyLint', 'requestCount']" ] && echo 1 || echo 0)" "$B"

R=$(req -X POST -H 'content-type: application/json' -d '{"command":"echo","args":["hi"]}' http://localhost/exec)
C1=$(req http://localhost/status | sed '$d' | jf "d['requestCount']")
ok "R1g: a request moves requestCount" "$([ "$C1" -ge 1 ] && echo 1 || echo 0)" "$C1"

R=$(req http://localhost/policy)
B=$(body_of "$R")
ok "R2: GET /policy is 200 and dumps the enforced rules with their actions" "$([ "$(code_of "$R")" = 200 ] && [ "$(has "$B" '"default":"ask"')" = 1 ] && [ "$(has "$B" 'echo *')" = 1 ] && [ "$(has "$B" 'rm -rf *')" = 1 ] && echo 1 || echo 0)" "$R"
ok "R2b: /policy carries runtimeRules and grants arrays, both empty" "$([ "$(echo "$B" | jf "d['runtimeRules']")" = "[]" ] && [ "$(echo "$B" | jf "d['grants']")" = "[]" ] && echo 1 || echo 0)" "$B"
ok "R2c: /policy carries the AWS profile tiers" "$([ "$(has "$B" 'alpha-ro')" = 1 ] && [ "$(has "$B" 'alpha-rw')" = 1 ] && echo 1 || echo 0)" "$B"

R=$(req http://localhost/grants)
ok "R3: GET /grants lists grants" "$([ "$(code_of "$R")" = 200 ] && [ "$(body_of "$R")" = '{"grants":[]}' ] && echo 1 || echo 0)" "$R"
for method in POST PUT DELETE PATCH; do
  R=$(req -X "$method" -H 'content-type: application/json' -d '{"id":"x"}' http://localhost/grants)
  ok "R3b: $method /grants is 403 and names the approval socket" "$([ "$(code_of "$R")" = 403 ] && [ "$(has "$R" 'only be created, edited, extended or revoked by a human on the approval socket')" = 1 ] && echo 1 || echo 0)" "$R"
done
R=$(req -X DELETE http://localhost/grants/abc)
ok "R3c: DELETE /grants/<id> is 403 too" "$([ "$(code_of "$R")" = 403 ] && echo 1 || echo 0)" "$R"
R=$(req "http://localhost/grants?x=1")
ok "R3d: GET /grants?query is 403, only the bare path lists" "$([ "$(code_of "$R")" = 403 ] && echo 1 || echo 0)" "$R"
R=$(req http://localhost/grantsfoo)
ok "R3e: a different path that merely starts with /grants is a 404" "$([ "$(code_of "$R")" = 404 ] && echo 1 || echo 0)" "$R"

for body in '{"type":"grant.create","pattern":"id"}' '{"type":"grant.revoke","id":"1"}' '{"grant":"x","command":"id"}'; do
  R=$(req -X POST -H 'content-type: application/json' -d "$body" http://localhost/exec)
  ok "R4: grant writes on /exec are 403 ($body)" "$([ "$(code_of "$R")" = 403 ] && [ "$(has "$R" 'human on the approval socket')" = 1 ] && echo 1 || echo 0)" "$R"
done
for body in '{"type":"mode.set","mode":"bypass"}' '{"type":"mode.get"}' '{"type":"activity.list"}' '{"type":"mode.set","mode":"lockdown","command":"echo","args":["x"]}'; do
  R=$(req -X POST -H 'content-type: application/json' -d "$body" http://localhost/exec)
  ok "R5: mode and activity types on /exec are 403 ($body)" "$([ "$(code_of "$R")" = 403 ] && [ "$(has "$R" 'only accepted on the approval socket')" = 1 ] && echo 1 || echo 0)" "$R"
done
M=$(req http://localhost/status | sed '$d' | jf "d['mode']")
ok "R5b: those refusals did not change the mode" "$([ "$M" = normal ] && echo 1 || echo 0)" "$M"

R=$(req http://localhost/aws/profiles)
B=$(body_of "$R")
ok "R6: GET /aws/profiles lists each profile with name, account, role, region and tier" "$([ "$(code_of "$R")" = 200 ] && [ "$(echo "$B" | jf "[(p['name'], p['accountId'], p['roleName'], p['region'], p['policy']) for p in d['profiles']]")" = "[('alpha-ro', '111111111111', 'ReadOnly', 'us-west-2', 'allow'), ('alpha-rw', '111111111111', 'Admin', 'us-east-1', 'ask')]" ] && echo 1 || echo 0)" "$R"
ok "R6b: no profile entry carries a credential field" "$(echo "$B" | jf "all(set(p) == {'name','accountId','roleName','region','policy'} for p in d['profiles'])" | grep -q True && echo 1 || echo 0)" "$B"
R=$(req -X POST -d '{}' http://localhost/aws/profiles)
ok "R6c: POST /aws/profiles is a 404" "$([ "$(code_of "$R")" = 404 ] && echo 1 || echo 0)" "$R"

R=$(req http://localhost/nope)
ok "R7: an unknown path is 404 with a JSON error" "$([ "$(code_of "$R")" = 404 ] && [ "$(body_of "$R")" = '{"error":"Not found"}' ] && echo 1 || echo 0)" "$R"
R=$(req -X POST -d '{}' http://localhost/status)
ok "R7b: POST /status is a 404" "$([ "$(code_of "$R")" = 404 ] && echo 1 || echo 0)" "$R"
R=$(req -X POST -d '{}' http://localhost/policy)
ok "R7c: POST /policy is a 404" "$([ "$(code_of "$R")" = 404 ] && echo 1 || echo 0)" "$R"
R=$(req http://localhost/exec)
ok "R7d: GET /exec is a 404" "$([ "$(code_of "$R")" = 404 ] && echo 1 || echo 0)" "$R"

R=$(req -X POST -H 'content-type: application/json' -d '{not json' http://localhost/exec)
ok "R8: a malformed JSON body is a 500 with an error string" "$([ "$(code_of "$R")" = 500 ] && [ "$(body_of "$R" | jf "type(d['error']).__name__")" = str ] && echo 1 || echo 0)" "$R"
R=$(req -X POST -H 'content-type: application/json' -d '{not json' http://localhost/notify)
ok "R8b: a malformed JSON body on /notify is a 500 too" "$([ "$(code_of "$R")" = 500 ] && echo 1 || echo 0)" "$R"
R=$(req http://localhost/status)
ok "R8c: the daemon survived the bad bodies" "$([ "$(code_of "$R")" = 200 ] && echo 1 || echo 0)" "$R"

ok "R9: the exec socket is mode 660 and the approve socket is 600" "$([ "$(file_mode "$SOCK")" = 660 ] && [ "$(file_mode "$APPROVE")" = 600 ] && echo 1 || echo 0)" "$(file_mode "$SOCK") $(file_mode "$APPROVE")"

EXPECTED=37
echo
echo "$n assertions executed (expected $EXPECTED), $failed failed"
[ "$n" = "$EXPECTED" ] || { echo "HARNESS DEFECT: assertion count mismatch"; exit 2; }
[ "$failed" = "0" ] || exit 1
