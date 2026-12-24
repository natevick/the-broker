package requestid

import (
	"errors"
	"sync"
)

const maxSafeInteger = 1<<53 - 1

var (
	ErrSeed      = errors.New("request id seed must be a non-negative safe integer")
	ErrExhausted = errors.New("request id space exhausted")
)

type IDs struct {
	mu   sync.Mutex
	last int64
	base int64
}

func New(startMs int64) (*IDs, error) {
	if startMs < 0 || startMs > maxSafeInteger {
		return nil, ErrSeed
	}
	return &IDs{last: startMs, base: startMs}, nil
}

func (r *IDs) Next() (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last++
	if r.last > maxSafeInteger {
		return 0, ErrExhausted
	}
	return r.last, nil
}

func (r *IDs) Issued() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last - r.base
}
