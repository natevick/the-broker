package main

import (
	"strings"
	"testing"
	"time"
)

func decisions(lines []string) []string {
	var out []string
	for _, l := range lines {
		if strings.Contains(l, `"decision"`) {
			out = append(out, l)
		}
	}
	return out
}

func waitDecisions(t *testing.T, sent func() []string, n int) []string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got := decisions(sent()); len(got) >= n {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("want %d decisions, got %q", n, sent())
	return nil
}

type clockAt struct{ now time.Time }

func newClockAt(t *testing.T) *clockAt {
	c := &clockAt{now: time.Unix(1_700_000_000, 0)}
	pinClock(t, c.now)
	return c
}

func (c *clockAt) advance(t *testing.T, d time.Duration) {
	t.Helper()
	c.now = c.now.Add(d)
	pinClock(t, c.now)
}

func twoRequests(t *testing.T) (model, func() []string, *clockAt) {
	t.Helper()
	c := newClockAt(t)
	m, sent := windowClient(t)
	m = step(m, addMsg{RequestID: 1, Action: "ls", Argv: []string{"ls"}, Grantable: true, AllowAlwaysRule: "ls **"})
	m = step(m, addMsg{RequestID: 2, Action: `ROOT ["/usr/bin/systemctl"]`, Root: true})
	c.advance(t, time.Second)
	return m, sent, c
}

func assertBlockedThenAllowed(t *testing.T, m model, sent func() []string, c *clockAt) {
	t.Helper()
	if m.selID != 2 || len(m.reqs) != 1 {
		t.Fatalf("setup: selID %d reqs %d", m.selID, len(m.reqs))
	}
	m, _ = pressNow(m, "a")
	time.Sleep(30 * time.Millisecond)
	if got := decisions(sent()); len(got) != 0 || len(m.reqs) != 1 {
		t.Fatalf("a approved a request that was on screen for 0ms: %q", got)
	}
	c.advance(t, guardFor+time.Millisecond)
	m, _ = pressNow(m, "d")
	got := waitDecisions(t, sent, 1)
	if len(got) != 1 || len(m.reqs) != 0 {
		t.Fatalf("the guard never lifted: %q", got)
	}
}

func TestGuardRestartsWhenApprovalsReappearsAfterTheSelectedRequestWasDecidedElsewhere(t *testing.T) {
	m, sent, c := twoRequests(t)
	m, _ = pressNow(m, "3")
	m = step(m, removeMsg{id: 1, by: "web"})
	c.advance(t, 10*time.Second)
	m, _ = pressNow(m, "1")
	assertBlockedThenAllowed(t, m, sent, c)
}

func TestGuardRestartsWhenTheEditorClosesAfterItsRequestWasDecidedElsewhere(t *testing.T) {
	m, sent, c := twoRequests(t)
	m, _ = pressNow(m, "g")
	if m.editor == nil {
		t.Fatal("editor did not open")
	}
	m = step(m, removeMsg{id: 1, by: "web"})
	c.advance(t, 10*time.Second)
	m, _ = pressNow(m, "esc")
	assertBlockedThenAllowed(t, m, sent, c)
}

func TestGuardRestartsAfterEveryWayOfLeavingAndReturning(t *testing.T) {
	cases := []struct{ name, leave, back string }{
		{"digit out, digit back", "3", "1"},
		{"m out, tab back", "m", "tab"},
		{"tab out, shift+tab back", "tab", "shift+tab"},
		{"digit out, shift+tab back", "2", "shift+tab"},
		{"help out, esc back", "?", "esc"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, sent, c := twoRequests(t)
			m, _ = pressNow(m, tc.leave)
			m = step(m, removeMsg{id: 1, by: "web"})
			c.advance(t, 10*time.Second)
			m, _ = pressNow(m, tc.back)
			if m.tab != tabApprovals {
				t.Fatalf("tab %d", m.tab)
			}
			assertBlockedThenAllowed(t, m, sent, c)
		})
	}
}

func TestGuardRestartsAfterAReconnectReplayWhileOnAnotherTab(t *testing.T) {
	c := newClockAt(t)
	m, sent := windowClient(t)
	m = step(m, addMsg{RequestID: 1, Action: "ls"})
	c.advance(t, time.Second)
	m, _ = pressNow(m, "3")
	m = step(m, connMsg{conn: m.conn})
	m = step(m, addMsg{RequestID: 2, Action: `ROOT ["/usr/bin/systemctl"]`, Root: true})
	c.advance(t, 10*time.Second)
	m, _ = pressNow(m, "1")
	assertBlockedThenAllowed(t, m, sent, c)
}

func TestGuardRestartsWhenTheListChangedWhileHiddenEvenIfTheSelectionDidNot(t *testing.T) {
	c := newClockAt(t)
	m, sent := windowClient(t)
	m = step(m, addMsg{RequestID: 1, Action: "ls"})
	c.advance(t, time.Second)
	m, _ = pressNow(m, "3")
	m = step(m, addMsg{RequestID: 2, Action: "pwd"})
	c.advance(t, 10*time.Second)
	m, _ = pressNow(m, "1")
	m, _ = pressNow(m, "a")
	time.Sleep(30 * time.Millisecond)
	if len(decisions(sent())) != 0 || m.selID != 1 {
		t.Fatalf("a acted on a list the user has not seen: %q", sent())
	}
}

func TestGuardDoesNotRestartWhenNothingChangedWhileHidden(t *testing.T) {
	c := newClockAt(t)
	m, sent := windowClient(t)
	m = step(m, addMsg{RequestID: 1, Action: "ls"})
	c.advance(t, time.Second)
	m, _ = pressNow(m, "3")
	c.advance(t, 10*time.Second)
	m, _ = pressNow(m, "1")
	m, _ = pressNow(m, "a")
	if got := waitDecisions(t, sent, 1); len(got) != 1 || len(m.reqs) != 0 {
		t.Fatalf("an unchanged list was guarded on return: %q", got)
	}
}

func TestMovingTheSelectionWithJKDoesNotGuard(t *testing.T) {
	m, sent, _ := twoRequests(t)
	m, _ = pressNow(m, "j")
	m, _ = pressNow(m, "a")
	if got := waitDecisions(t, sent, 1); len(got) != 1 || len(m.reqs) != 1 {
		t.Fatalf("j guarded: %q", got)
	}
}

func TestGuardAfterTheSelectedRequestExpires(t *testing.T) {
	c := newClockAt(t)
	m, sent := windowClient(t)
	m = step(m, addMsg{RequestID: 1, Action: "ls", ExpiresAt: c.now.Add(30 * time.Second).UnixMilli()})
	m = step(m, addMsg{RequestID: 2, Action: `ROOT ["/usr/bin/systemctl"]`, Root: true})
	c.advance(t, 31*time.Second)
	m = step(m, tickMsg(c.now))
	if m.selID != 2 || len(m.reqs) != 1 {
		t.Fatalf("expiry did not move the selection: selID %d reqs %d", m.selID, len(m.reqs))
	}
	m, _ = pressNow(m, "a")
	time.Sleep(30 * time.Millisecond)
	if len(decisions(sent())) != 0 || len(m.reqs) != 1 {
		t.Fatalf("a approved ROOT right after the selected request expired: %q", sent())
	}
}
