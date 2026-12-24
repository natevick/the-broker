timeout --kill-after=2 30 env A=1 setsid dist/go/native/the-broker > "$ROOT/x.log" 2>&1
