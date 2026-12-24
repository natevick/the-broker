trap 'killgrp "${BROKER_PID:-}" "${PANE_PID:-}"; rm -rf "$ROOT"' EXIT
A=1 B="two words" \
  setsid dist/go/native/the-broker > "$ROOT/broker.log" 2>&1 &
BROKER_PID=$!
kill -0 "$BROKER_PID" 2>/dev/null
setsid "$PWD/dist/go/native/the-broker" &
SECOND_PID=$!
killgrp "$SECOND_PID"
timeout --kill-after=2 30 env A=1 dist/go/native/the-broker > "$ROOT/x.log" 2>&1
cat <<EOT
dist/go/native/the-broker &
kill $BROKER_PID
EOT
# kill $BROKER_PID and dist/go/native/the-broker &
kill "$PANE_PID" 2>/dev/null
A=1 B="two words" \
  setsid "${BROKER_CMD[@]}" > "$ROOT/broker.log" 2>&1 &
BROKER_PID=$!
killgrp "$BROKER_PID"
timeout --kill-after=2 30 env A=1 B="two words" "${BROKER_CMD[@]}" > "$ROOT/x.log" 2>&1
setsid go run ./cmd/the-broker &
THIRD_PID=$!
killgrp "$THIRD_PID"
go build -o dist/go/native/the-broker ./cmd/the-broker
cp dist/go/native/the-broker "$ROOT/the-broker"
