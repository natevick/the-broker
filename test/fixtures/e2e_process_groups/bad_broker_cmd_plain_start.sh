"${BROKER_CMD[@]}" > "$ROOT/broker.log" 2>&1 &
kill "$PANE_PID" 2>/dev/null
