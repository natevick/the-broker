package main

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestReserveAdmitsExactlyTheLimitUnderConcurrency(t *testing.T) {
	l := newLimiter(20, time.Minute, time.Now)
	var admitted atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if l.Reserve("node") {
				admitted.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := admitted.Load(); got != 20 {
		t.Fatalf("%d concurrent reservations admitted, want 20", got)
	}
	if !l.Reserve("other") {
		t.Fatal("one key's reservations blocked another key")
	}
}

func TestReserveFreesSlotsAsTheWindowPasses(t *testing.T) {
	clock := newFakeClock()
	l := newLimiter(2, time.Minute, clock.Now)
	if !l.Reserve("k") || !l.Reserve("k") || l.Reserve("k") {
		t.Fatal("limit of 2 not enforced")
	}
	clock.Advance(time.Minute + time.Second)
	if !l.Reserve("k") {
		t.Fatal("a slot did not free up after the window")
	}
}
