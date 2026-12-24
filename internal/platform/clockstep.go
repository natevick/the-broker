package platform

import "time"

const (
	StepTolerance     = time.Second
	StepSlewAllowance = 1000
)

type Reading struct {
	WallMicros int64
	RawNanos   int64
	BootMicros int64
}

func Stepped(then, now Reading) bool {
	if now.BootMicros != then.BootMicros {
		return true
	}
	wall := time.Duration(now.WallMicros-then.WallMicros) * time.Microsecond
	raw := time.Duration(now.RawNanos - then.RawNanos)
	if raw < 0 {
		return true
	}
	drift := wall - raw
	if drift < 0 {
		drift = -drift
	}
	return drift > StepTolerance+raw/StepSlewAllowance
}

type wallArrival struct {
	at   Reading
	read func() (Reading, error)
}

func newWallArrival(read func() (Reading, error)) (Arrival, error) {
	at, err := read()
	if err != nil {
		return nil, err
	}
	return &wallArrival{at: at, read: read}, nil
}

func (a *wallArrival) Covers(startMicros int64) bool {
	now, err := a.read()
	if err != nil || Stepped(a.at, now) {
		return false
	}
	return startMicros <= a.at.WallMicros
}
