package main

import (
	"fmt"
	"log/syslog"
	"time"
)

// takeLog receives one line per switch and return. It never blocks the screen and
// never carries a command: request numbers and reasons only.
var takeLog = func(string) {}

func (t takeover) log(format string, args ...any) {
	takeLog(fmt.Sprintf("request %d: ", t.id) + fmt.Sprintf(format, args...))
}

func ago(at time.Time) time.Duration { return time.Since(at).Round(time.Second) }

// startTakeLog sends the lines to the journal (journalctl -t broker-approve).
func startTakeLog() {
	lines := make(chan string, 64)
	go func() {
		w, err := syslog.New(syslog.LOG_INFO|syslog.LOG_USER, "broker-approve")
		if err != nil {
			return
		}
		for line := range lines {
			_ = w.Info(line)
		}
	}()
	takeLog = func(s string) {
		select {
		case lines <- s:
		default:
		}
	}
}
