setsid npx tsx src/index.ts > "$ROOT/broker.log" 2>&1 &
BROKER_PID=$!
trap 'kill "$BROKER_PID"' EXIT
