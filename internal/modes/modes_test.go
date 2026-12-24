package modes

import (
	"bytes"
	"testing"
)

func newManager(now *int64) (*Manager, *bytes.Buffer) {
	var log bytes.Buffer
	m := New()
	m.Clock = func() int64 { return *now }
	m.Log = &log
	return m, &log
}

func TestABypassReturnsToNormalOnceItsExpiryHasPassed(t *testing.T) {
	now := int64(1_000_000)
	m, _ := newManager(&now)
	m.Bypass(1000)
	if m.Current() != Bypass {
		t.Fatal("bypass not entered")
	}
	now += 1000
	if m.Current() != Bypass {
		t.Fatal("bypass must last through its expiry instant")
	}
	now++
	if m.Current() != Normal {
		t.Fatal("expired bypass must read as normal")
	}
	if s := m.Status(); s.Mode != Normal || s.ExpiresAt != nil {
		t.Fatalf("status after expiry: %+v", s)
	}
}

func TestStatusReportsTheBypassExpiry(t *testing.T) {
	now := int64(5000)
	m, _ := newManager(&now)
	m.Bypass(250)
	s := m.Status()
	if s.Mode != Bypass || s.ExpiresAt == nil || *s.ExpiresAt != 5250 {
		t.Fatalf("status: %+v", s)
	}
}

func TestLockdownIsStickyUntilRevertedAndRunsEachHookEveryTime(t *testing.T) {
	now := int64(0)
	m, _ := newManager(&now)
	calls := 0
	m.OnEnterLockdown(func() { calls++ })
	m.Lockdown()
	now += 10_000_000
	if m.Current() != Lockdown || calls != 1 {
		t.Fatalf("mode %s hooks %d", m.Current(), calls)
	}
	m.Revert()
	if m.Current() != Normal {
		t.Fatal("revert must return to normal")
	}
}

func TestAHookThatPanicsDoesNotStopLockdownOrTheNextHook(t *testing.T) {
	now := int64(0)
	m, log := newManager(&now)
	later := false
	m.OnEnterLockdown(func() { panic("boom") })
	m.OnEnterLockdown(func() { later = true })
	m.Lockdown()
	if m.Current() != Lockdown || !later {
		t.Fatalf("lockdown %s, later hook ran %v", m.Current(), later)
	}
	if log.Len() == 0 {
		t.Fatal("a failed hook must be logged")
	}
}

func TestAHookMayReadTheModeWithoutDeadlocking(t *testing.T) {
	now := int64(0)
	m, _ := newManager(&now)
	var seen Mode
	m.OnEnterLockdown(func() { seen = m.Current() })
	m.Lockdown()
	if seen != Lockdown {
		t.Fatalf("hook saw %s", seen)
	}
}
