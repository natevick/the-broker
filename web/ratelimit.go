package main

import (
	"sync"
	"time"
)

type limiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	clock  func() time.Time
	fails  map[string][]time.Time
}

func newLimiter(max int, window time.Duration, clock func() time.Time) *limiter {
	return &limiter{max: max, window: window, clock: clock, fails: map[string][]time.Time{}}
}

func (l *limiter) recent(key string) []time.Time {
	cutoff := l.clock().Add(-l.window)
	kept := l.fails[key][:0]
	for _, t := range l.fails[key] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(l.fails, key)
		return nil
	}
	l.fails[key] = kept
	return kept
}

func (l *limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.recent(key)) < l.max
}

func (l *limiter) Reserve(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	recent := l.recent(key)
	if len(recent) >= l.max {
		return false
	}
	l.fails[key] = append(recent, l.clock())
	return true
}

func (l *limiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fails[key] = append(l.recent(key), l.clock())
}

func (l *limiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.fails, key)
}
