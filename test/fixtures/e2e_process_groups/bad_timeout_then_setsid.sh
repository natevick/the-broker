timeout --kill-after=2 30 env A=1 setsid npx tsx src/index.ts > "$ROOT/x.log" 2>&1
