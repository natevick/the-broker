setsid npx tsx src/index.ts > "$ROOT/broker.log" 2>&1 &
SERVER=$!
kill "$SERVER"
