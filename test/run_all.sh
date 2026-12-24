#!/usr/bin/env bash
# The whole suite: the steps below, then test/suite.private when it is here
# (the public copy leaves out the tests tied to the live policy, and that
# list with them). A step whose test file is missing fails the suite. A step
# that starts with LINUX_ONLY=1 runs on Linux only.
set -u
cd "$(dirname "$0")/.."
ran=0
STEPS=$(cat <<'LIST'
./test/e2e_process_groups_test.sh
BROKER_CLIENT=./client/broker-run python3 test/broker_client_test.py
./test/aws_e2e_test.sh
./test/aws_login_e2e_test.sh
python3 test/sudo_wrapper_test.py
python3 test/umask_exec_test.py
python3 test/curl_wrappers_test.py
python3 test/agent_tool_update_test.py
./test/grants_e2e_test.sh
./test/queue_e2e_test.sh
./test/client_approval_e2e_test.sh
./test/asks_e2e_test.sh
./test/sudo_e2e_test.sh
./test/install_isolation_test.sh
./test/install_broker_rex_test.sh
python3 test/migrate_herdr_to_rex_test.py
./test/alerts_e2e_test.sh
./test/web_alerts_e2e_test.sh
./test/publish_test.sh
./test/rex_claim_e2e_test.sh
python3 test/api_wrappers_test.py
./test/write_e2e_test.sh
./test/policy_write_e2e_test.sh
./test/routes_e2e_test.sh
./test/deploy_artifacts_test.sh
./test/diff/run.sh
./test/cases_table_test.sh
./test/go_status_e2e_test.sh
./test/exec_env_e2e_test.sh
./test/aws_go_e2e_test.sh
./test/gcp_go_e2e_test.sh
./test/client_gcp_unsupported_e2e_test.sh
./test/clients_gcp_e2e_test.sh
./test/platform_peer_e2e_test.sh
./test/session_peer_e2e_test.sh
./test/web_peercred_test.sh
./test/installer_platform_test.sh
./test/broker_rex_bridge_test.sh
./test/broker_gcloud_update_test.sh
./test/policy_check_test.sh
./test/install_daemon_test.sh
./test/macos_layout_e2e_test.sh
LIST
)
while IFS= read -r step; do
  case "$step" in ''|'#'*) continue ;; 'LINUX_ONLY=1 '*) [ "$(uname -s)" = Linux ] || continue ;; esac
  file=$(printf '%s\n' "$step" | grep -oE '(\./)?test/[A-Za-z0-9_./-]+' | head -1)
  if [ -n "$file" ] && [ ! -e "$file" ]; then echo "FAILED: $step ($file is missing)" >&2; exit 1; fi
  echo "run   $step"
  bash -c "$step" || { echo "FAILED: $step" >&2; exit 1; }
  ran=$((ran+1))
done < <(printf '%s\n' "$STEPS"; [ ! -f test/suite.private ] || cat test/suite.private)
echo "suite: $ran steps passed"
