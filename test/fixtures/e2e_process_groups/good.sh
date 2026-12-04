trap 'killgrp "${BROKER_PID:-}" "${PANE_PID:-}"; rm -rf "$ROOT"' EXIT
A=1 B="two words" \
  setsid npx tsx src/index.ts > "$ROOT/broker.log" 2>&1 &
BROKER_PID=$!
kill -0 "$BROKER_PID" 2>/dev/null
setsid node_modules/.bin/tsx src/index.ts &
SECOND_PID=$!
killgrp "$SECOND_PID"
timeout --kill-after=2 30 env A=1 npx tsx src/index.ts > "$ROOT/x.log" 2>&1
cat <<EOT
npx tsx src/index.ts &
kill $BROKER_PID
EOT
# kill $BROKER_PID and npx tsx src/index.ts &
kill "$PANE_PID" 2>/dev/null
