package requestid

import (
	"errors"
	"math"
	"sync"
	"testing"
)

func TestIDsWithinOneRunAreStrictlyIncreasingAndIssuedCountsThem(t *testing.T) {
	r, err := New(1_792_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	var prev int64
	for i := 0; i < 3; i++ {
		id, err := r.Next()
		if err != nil || id <= prev {
			t.Fatalf("id %d after %d (%v)", id, prev, err)
		}
		prev = id
	}
	if r.Issued() != 3 {
		t.Fatalf("issued %d, want 3", r.Issued())
	}
}

func TestARestartedBrokerNeverReusesAnEarlierID(t *testing.T) {
	first, _ := New(1_792_000_000_000)
	var last int64
	for i := 0; i < 3; i++ {
		last, _ = first.Next()
	}
	second, _ := New(1_792_000_060_000)
	if id, _ := second.Next(); id <= last {
		t.Fatalf("restart reused %d <= %d", id, last)
	}
}

func TestRunningOutOfSafeIntegersIsAnErrorNotARepeat(t *testing.T) {
	r, _ := New(math.MaxInt64 - 1)
	if r != nil {
		t.Fatal("seeds above 2^53-1 must be refused")
	}
	r, err := New(1<<53 - 2)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := r.Next(); err != nil || id != 1<<53-1 {
		t.Fatalf("last safe id: %d %v", id, err)
	}
	if _, err := r.Next(); !errors.Is(err, ErrExhausted) {
		t.Fatalf("want ErrExhausted, got %v", err)
	}
}

func TestABadSeedIsRefused(t *testing.T) {
	for _, seed := range []int64{-1, 1 << 53, math.MinInt64} {
		if _, err := New(seed); !errors.Is(err, ErrSeed) {
			t.Fatalf("seed %d: %v", seed, err)
		}
	}
}

func TestConcurrentCallersNeverShareAnID(t *testing.T) {
	r, _ := New(0)
	var mu sync.Mutex
	seen := map[int64]bool{}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				id, _ := r.Next()
				mu.Lock()
				if seen[id] {
					t.Errorf("duplicate id %d", id)
				}
				seen[id] = true
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if r.Issued() != 1600 {
		t.Fatalf("issued %d", r.Issued())
	}
}
