#!/usr/bin/env bash
# The whole suite: the steps below, then test/suite.private when it is here
# (the public copy leaves out the tests tied to the live policy, and that
# list with them). A step whose test file is missing fails the suite.
set -u
cd "$(dirname "$0")/.."
ran=0
STEPS=$(cat <<'LIST'
./test/e2e_process_groups_test.sh
BROKER_CLIENT=./client/broker-run python3 test/broker_client_test.py
bun run test/aws_gate_test.ts
bun run test/aws_login_test.ts
./test/aws_e2e_test.sh
./test/aws_login_e2e_test.sh
python3 test/sudo_wrapper_test.py
python3 test/umask_exec_test.py
python3 test/curl_wrappers_test.py
python3 test/agent_tool_update_test.py
bun run test/sudo_gate_test.ts
bun run test/isolation_test.ts
bun run test/command_shape_test.ts
bun run test/policy_creds_test.ts
bun run test/readclass_test.ts
BROKER_SITE_CONFIG=/nonexistent/site.json bun run test/site_missing_test.ts
bun run test/aws_allowlist_test.ts
bun run test/execdecision_test.ts
bun run test/approval_test.ts
bun run test/alerts_test.ts
bun run test/grants_test.ts
bun run test/grant_prefill_test.ts
bun run test/asks_test.ts
bun run test/queue_test.ts
./test/grants_e2e_test.sh
./test/queue_e2e_test.sh
./test/asks_e2e_test.sh
./test/sudo_e2e_test.sh
./test/install_isolation_test.sh
./test/install_broker_rex_test.sh
python3 test/migrate_herdr_to_rex_test.py
./test/alerts_e2e_test.sh
./test/web_alerts_e2e_test.sh
./test/publish_test.sh
LIST
)
while IFS= read -r step; do
  case "$step" in ''|'#'*) continue ;; esac
  file=$(printf '%s\n' "$step" | grep -oE '(\./)?test/[A-Za-z0-9_./-]+' | head -1)
  if [ -n "$file" ] && [ ! -e "$file" ]; then echo "FAILED: $step ($file is missing)" >&2; exit 1; fi
  echo "run   $step"
  bash -c "$step" || { echo "FAILED: $step" >&2; exit 1; }
  ran=$((ran+1))
done < <(printf '%s\n' "$STEPS"; [ ! -f test/suite.private ] || cat test/suite.private)
echo "suite: $ran steps passed"
