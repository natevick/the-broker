setsid dist/go/native/the-broker > "$ROOT/broker.log" 2>&1 &
BROKER_PID=$!
kill -s TERM "$BROKER_PID"
