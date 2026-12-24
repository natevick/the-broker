#!/usr/bin/env bash

# Boots a real broker against a fake ~/.aws and a fake `aws`, then drives /exec
# over its socket. No approval channel is configured, so every ask-tier request
# must come back REFUSED rather than executed.
set -uo pipefail
cd "$(dirname "$0")/.."
ROOT=$(mktemp -d)
. test/fixtures/host_isolation.sh
. test/fixtures/broker_impl.sh
. test/fixtures/sso_portal.sh
broker_cmd || exit 2
trap 'killgrp "${BROKER_PID:-}" "${PORTAL_PID:-}"; [ -n "${KEEP:-}" ] && echo "kept: $ROOT" || rm -rf "$ROOT"' EXIT

mkdir -p "$ROOT/broker" "$ROOT/run" "$ROOT/aws/sso/cache"
CALLS="$ROOT/aws-calls.log"
cat > "$ROOT/aws-bin" <<EOF
#!/bin/sh
echo "\$@" >> "$CALLS"
role=""; acct=""
while [ \$# -gt 0 ]; do
  case "\$1" in
    --role-name) role="\$2"; shift 2;;
    --account-id) acct="\$2"; shift 2;;
    *) shift;;
  esac
done
exp=\$(( ( \$(date +%s) + 3600 ) * 1000 ))
printf '{"roleCredentials":{"accessKeyId":"AKIA-TESTKEY-%s","secretAccessKey":"S","sessionToken":"T","expiration":%s}}\n' "\$role" "\$exp"
EOF
chmod +x "$ROOT/aws-bin"

start_sso_portal "$ROOT" aws-calls.log || exit 2

cat > "$ROOT/aws/config" <<'EOF'
[sso-session ops]
sso_start_url = https://example.awsapps.com/start
sso_region = us-east-1

[profile corp-prd-ro]
sso_session = ops
sso_account_id = 111111111111
sso_role_name = CorpEngineeringReadOnly
region = us-east-1

[profile corp-prd-rw]
sso_session = ops
sso_account_id = 111111111111
sso_role_name = CorpEngineeringAccess
region = us-east-1
EOF

python3 - "$ROOT" <<'PY'
import hashlib, json, os, sys, time
root = sys.argv[1]
name = hashlib.sha1(b"ops").hexdigest() + ".json"
tok = {
    "accessToken": "sso-token",
    "expiresAt": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() + 3600)),
    "region": "us-east-1",
    "startUrl": "https://example.awsapps.com/start",
    "sessionName": "ops",
}
open(os.path.join(root, "aws", "sso", "cache", name), "w").write(json.dumps(tok))
PY

cat > "$ROOT/broker/policy.yaml" <<'EOF'
default: ask
rules:
  - match: "aws sts get-caller-identity **"
    action: allow
    creds: [AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY, AWS_SESSION_TOKEN]
  - match: "aws configure list **"
    action: allow
aws_profiles:
  corp-prd-ro: allow
  corp-prd-rw: ask
EOF

SOCK="$ROOT/run/exec.sock"
BROKER_SOCKET="$SOCK" POLICY_PATH="$ROOT/broker/policy.yaml" AUDIT_PATH="$ROOT/run/audit.jsonl" \
  QUEUE_PATH="$ROOT/run/queue.jsonl" APPROVE_SOCKET="$ROOT/run/approve.sock" \
  BROKER_ENV_FILE="$ROOT/none.env" AWS_HOME="$ROOT/aws" AWS_CONFIG_FILE="$ROOT/aws/config" \
  AWS_SSO_CACHE_DIR="$ROOT/aws/sso/cache" AWS_BIN="$ROOT/aws-bin" \
  AWS_SSO_PORTAL_URL="$PORTAL_URL" \
  setsid "${BROKER_CMD[@]}" > "$ROOT/broker.log" 2>&1 &
BROKER_PID=$!
# shellcheck disable=SC2016
setsid bash -c 'while kill -0 "$1" 2>/dev/null; do sleep 1; done; kill -KILL -- "-$2" 2>/dev/null' _ "$$" "$BROKER_PID" >/dev/null 2>&1 &

for _ in $(seq 1 60); do [ -S "$SOCK" ] && break; sleep 0.25; done
if [ ! -S "$SOCK" ]; then echo "FAIL: broker never opened its socket"; cat "$ROOT/broker.log"; exit 2; fi

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }
post() { curl -s --max-time 30 --unix-socket "$SOCK" http://localhost/exec -H 'content-type: application/json' -d "$1"; }
calls() { if [ -f "$CALLS" ]; then wc -l < "$CALLS" | tr -d ' '; else echo 0; fi; }
audit_has() { local c; c=$(grep -c -- "$1" "$ROOT/run/audit.jsonl" 2>/dev/null | head -1); echo "${c:-0}"; }

R=$(post '{"command":"aws","args":["sts","get-caller-identity"],"awsProfile":"nope"}')
case "$R" in *"Unknown AWS profile"*) ok "E1: unknown profile is refused" 1;; *) ok "E1: unknown profile is refused" 0 "$R";; esac
[ "$(calls)" = "0" ] && ok "E1b: no mint attempted for an unknown profile" 1 || ok "E1b: no mint attempted for an unknown profile" 0 "calls=$(calls)"

R=$(post '{"command":"aws","args":["sts","get-caller-identity"],"awsProfile":"corp-prd-rw"}')
case "$R" in *"requires approval"*) ok "E2: allow-tier command + write-role profile still needs approval" 1;; *) ok "E2: allow-tier command + write-role profile still needs approval" 0 "$R";; esac
[ "$(calls)" = "0" ] && ok "E2b: refused before any credential was minted" 1 || ok "E2b: refused before any credential was minted" 0 "calls=$(calls)"

R=$(post '{"command":"aws","args":["sts","get-caller-identity"],"awsProfile":"corp-prd-ro","reason":"e2e"}')
[ "$(calls)" = "1" ] && ok "E3: allow-tier profile mints exactly once" 1 || ok "E3: allow-tier profile mints exactly once" 0 "calls=$(calls)"
case "$R" in *AKIA-*) ok "E3b: the response body never carries credentials" 0 "$R";; *) ok "E3b: the response body never carries credentials" 1;; esac

[ "$(audit_has '"awsAccountId":"111111111111"')" -ge 1 ] && ok "E4: audit records the resolved account" 1 || ok "E4: audit records the resolved account" 0 "$(tail -1 "$ROOT/run/audit.jsonl")"
[ "$(audit_has '"awsRoleName":"CorpEngineeringReadOnly"')" -ge 1 ] && ok "E4b: audit records the resolved role" 1 || ok "E4b: audit records the resolved role" 0
[ "$(audit_has 'AKIA-')" = "0" ] && ok "E4c: audit never contains a credential" 1 || ok "E4c: audit never contains a credential" 0
[ "$(audit_has '"awsProfile":"corp-prd-rw"')" -ge 1 ] && ok "E4d: the refused write-role request is on the record too" 1 || ok "E4d: the refused write-role request is on the record too" 0

L=$(curl -s --max-time 10 --unix-socket "$SOCK" http://localhost/aws/profiles)
case "$L" in *'"policy":"allow"'*) case "$L" in *'"policy":"ask"'*) ok "E5: /aws/profiles reports each profile's tier" 1;; *) ok "E5: /aws/profiles reports each profile's tier" 0 "$L";; esac;; *) ok "E5: /aws/profiles reports each profile's tier" 0 "$L";; esac
case "$L" in *AKIA-*) ok "E5b: /aws/profiles leaks no credentials" 0 "$L";; *) ok "E5b: /aws/profiles leaks no credentials" 1;; esac

R=$(post '{"awsLogin":"nope"}')
case "$R" in *"Unknown sso-session"*) ok "E6: an unknown sso-session is refused" 1;; *) ok "E6: an unknown sso-session is refused" 0 "$R";; esac

R=$(post '{"awsLogin":{"$ne":null}}')
case "$R" in *"requires an sso-session name"*) ok "E6b: a non-string sso-session is refused" 1;; *) ok "E6b: a non-string sso-session is refused" 0 "$R";; esac

BEFORE=$(calls)
R=$(post '{"awsLogin":"ops"}')
case "$R" in *"broker-web is not connected"*) ok "E7: with no channel to deliver the device code, aws-login refuses" 1;; *) ok "E7: with no channel to deliver the device code, aws-login refuses" 0 "$R";; esac
if [ "$(calls)" = "$BEFORE" ]; then ok "E7b: refused before 'aws sso login' was spawned" 1; else ok "E7b: refused before 'aws sso login' was spawned" 0 "calls $BEFORE->$(calls)"; fi
if [ "$(audit_has 'aws-login ops failed')" -ge 1 ]; then ok "E7c: the refusal is on the record" 1; else ok "E7c: the refusal is on the record" 0 "$(tail -1 "$ROOT/run/audit.jsonl")"; fi

R=$(post '{"command":"aws","args":["configure","list"],"awsProfile":"corp-prd-ro"}')
case "$R" in *"requires approval"*) ok "E8: an allow rule without creds still asks when --aws would inject STS creds" 1;; *) ok "E8: an allow rule without creds still asks when --aws would inject STS creds" 0 "$R";; esac
RAN=$(grep '"action":"aws configure list"' "$ROOT/run/audit.jsonl" | grep -c '"decision":"allow"')
if [ "$RAN" = "0" ]; then ok "E8b: the command never ran with STS creds" 1; else ok "E8b: the command never ran with STS creds" 0 "allow lines=$RAN"; fi

EXPECTED=19
echo
echo "$n assertions executed (expected $EXPECTED), $failed failed"
[ "$n" = "$EXPECTED" ] || { echo "HARNESS DEFECT: assertion count mismatch"; exit 2; }
[ "$failed" = "0" ] || exit 1
