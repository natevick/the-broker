timeout --kill-after=2 30 env A=1 "${BROKER_CMD[@]}" > "$ROOT/x.log" 2>&1 &
BROKER_PID=$!
kill "$BROKER_PID"
