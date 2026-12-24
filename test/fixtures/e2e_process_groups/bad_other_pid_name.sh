setsid dist/go/native/the-broker > "$ROOT/broker.log" 2>&1 &
SERVER=$!
kill "$SERVER"
