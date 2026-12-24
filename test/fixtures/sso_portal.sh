start_sso_portal() {
  local root=$1 calls=$2 script=$PWD/test/fixtures/fake_sso_portal.py
  cd "$root" || return 1
  setsid python3 -I "$script" portal.port "$calls" > portal.log 2>&1 &
  PORTAL_PID=$!
  cd - > /dev/null || return 1
  for _ in $(seq 1 40); do [ -s "$root/portal.port" ] && break; sleep 0.1; done
  if [ ! -s "$root/portal.port" ]; then echo "FAIL: the fake SSO portal never started"; cat "$root/portal.log"; return 1; fi
  PORTAL_URL="http://127.0.0.1:$(cat "$root/portal.port")/federation/credentials"
}
