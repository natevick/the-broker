package platform

import (
	"errors"
	"testing"
	"time"
)

const (
	sec   = int64(time.Second)
	micro = int64(time.Second / time.Microsecond)
)

func reading(wallSec, rawSec, bootSec int64) Reading {
	return Reading{WallMicros: wallSec * micro, RawNanos: rawSec * sec, BootMicros: bootSec * micro}
}

func TestStepped(t *testing.T) {
	base := reading(1000, 500, 100)
	cases := []struct {
		name string
		now  Reading
		want bool
	}{
		{"same instant", base, false},
		{"both clocks advance together", reading(1010, 510, 100), false},
		{"wall jumps back an hour", reading(1010-3600, 510, 100), true},
		{"wall jumps forward an hour", reading(1010+3600, 510, 100), true},
		{"wall jumps back five seconds", reading(1005, 510, 100), true},
		{"boot time moved with the wall", reading(1010, 510, 101), true},
		{"monotonic clock ran backwards", reading(1010, 490, 100), true},
	}
	for _, c := range cases {
		if got := Stepped(base, c.now); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSteppedToleratesSlewButNotAStepOverALongWindow(t *testing.T) {
	base := reading(0, 0, 100)
	hour := int64(3600)
	slewed := Reading{WallMicros: hour*micro + 500*1000, RawNanos: hour * sec, BootMicros: base.BootMicros}
	if Stepped(base, slewed) {
		t.Error("half a second of slew over an hour is not a step")
	}
	stepped := Reading{WallMicros: hour*micro - 5*micro, RawNanos: hour * sec, BootMicros: base.BootMicros}
	if !Stepped(base, stepped) {
		t.Error("a five second step over an hour is a step")
	}
}

type fakeClock struct {
	now Reading
	err error
}

func (f *fakeClock) read() (Reading, error) { return f.now, f.err }

func TestWallArrivalCovers(t *testing.T) {
	clock := &fakeClock{now: reading(1000, 500, 100)}
	arrival, err := newWallArrival(clock.read)
	if err != nil {
		t.Fatal(err)
	}
	if !arrival.Covers(999*micro) || !arrival.Covers(1000*micro) {
		t.Error("a process that started before arrival is covered")
	}
	if arrival.Covers(1000*micro + 1) {
		t.Error("a process that started after arrival is not covered")
	}
	clock.now = reading(1002, 502, 100)
	if !arrival.Covers(999 * micro) {
		t.Error("time passing is not a step")
	}
}

func TestWallArrivalFailsClosedOnAClockStep(t *testing.T) {
	clock := &fakeClock{now: reading(1000, 500, 100)}
	arrival, err := newWallArrival(clock.read)
	if err != nil {
		t.Fatal(err)
	}
	clock.now = reading(1002-3600, 502, 100)
	lateStart := (1000 - 3600 + 1) * micro
	if arrival.Covers(lateStart) {
		t.Error("a process forked after the wall clock was set back admitted as earlier than the request")
	}
	if arrival.Covers(0) {
		t.Error("after a step nothing is covered, not even an old process")
	}
}

func TestWallArrivalFailsClosedWhenTheClockIsUnreadable(t *testing.T) {
	clock := &fakeClock{now: reading(1000, 500, 100)}
	arrival, err := newWallArrival(clock.read)
	if err != nil {
		t.Fatal(err)
	}
	clock.err = errors.New("unreadable")
	if arrival.Covers(0) {
		t.Error("an unreadable clock must not admit")
	}
	if _, err := newWallArrival(clock.read); err == nil {
		t.Error("arrival without a reading must fail")
	}
}
