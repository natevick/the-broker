package main

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
)

func footerOf(m model) string {
	lines := strings.Split(stripANSI(m.screen()), "\n")
	return lines[len(lines)-2]
}

func TestOverlayMatchesTheApprovalsPaneWithPositionAndNoGrant(t *testing.T) {
	m, _ := overlayClient(t)
	m.w, m.h = 100, 30
	m.opened = time.Now().Add(-time.Hour)
	for i := 1; i <= 3; i++ {
		m = step(m, addMsg{RequestID: 100 + i, Context: "a/b", Argv: []string{"ls", "-l"}, ExpiresAt: time.Now().Add(155 * time.Second).UnixMilli(), TimeoutMs: 180000})
	}
	m, _ = press(m, "j")
	view := stripANSI(m.overlayView())
	for _, want := range []string{"#102", "COMMAND", "2/3", "expires in 2m", "Command", "ls -l", "✓ Approve a", "✗ Deny d", "» Always A", "j/k move · esc dismiss", "█", "💵 THE BROKER", "live", "Timeout", "Reason"} {
		if !strings.Contains(view, want) {
			t.Fatalf("overlay missing %q:\n%s", want, view)
		}
	}
	for _, banned := range []string{"Grant", "more lines"} {
		if strings.Contains(view, banned) {
			t.Fatalf("overlay shows %q:\n%s", banned, view)
		}
	}
	if h := strings.Count(view, "\n") + 1; h != m.h {
		t.Fatalf("%d rows painted in a %d row overlay", h, m.h)
	}
	m.h = 12
	if small := stripANSI(m.overlayView()); !strings.Contains(small, "✓ a") || !strings.Contains(small, "ls -l") || m.clipped(m.selected()) {
		t.Fatalf("a small overlay must fall back to the compact card:\n%s", small)
	}
	solo, _ := overlayClient(t)
	solo = step(solo, addMsg{RequestID: 7, Action: "ls"})
	if v := stripANSI(solo.overlayView()); strings.Contains(v, "j/k") || !strings.Contains(v, "1/1") {
		t.Fatalf("single request hint:\n%s", v)
	}
}

func TestQuestionMarkOpensHelpAndAnyKeyClosesItButNotInAField(t *testing.T) {
	m, sent := windowClient(t)
	m = step(m, addMsg{RequestID: 1, Argv: []string{"ls"}, Grantable: true})
	m, _ = press(m, "?")
	if !m.helpOn || !strings.Contains(stripANSI(m.screen()), "Approvals") || !strings.Contains(footerOf(m), "any key") {
		t.Fatalf("help did not open:\n%s", stripANSI(m.screen()))
	}
	m, _ = press(m, "a")
	if m.helpOn || len(decisions(sent())) != 0 {
		t.Fatalf("the key that closed help also acted: help %v lines %q", m.helpOn, sent())
	}
	m, _ = press(m, "g")
	m = typeText(m, "?")
	if m.helpOn || !strings.HasSuffix(m.editor.pattern(), "?") {
		t.Fatalf("? in a field opened help: %v %q", m.helpOn, m.editor.pattern())
	}
	_, cmd := press(m, "ctrl+c")
	if !quits(cmd) {
		t.Fatal("ctrl+c must quit from anywhere")
	}
	h, _ := windowClient(t)
	h.helpOn = true
	if _, cmd := press(h, "ctrl+c"); !quits(cmd) {
		t.Fatal("ctrl+c must quit from help")
	}
}

func TestFooterShowsHintsFlashPromptAndTrimsToTheWidth(t *testing.T) {
	m, _ := windowClient(t)
	m = step(m, addMsg{RequestID: 1, Argv: []string{"ls"}, Grantable: true, AllowAlwaysRule: "ls **"})
	m.guardUntil = time.Time{}
	if got := footerOf(m); !strings.Contains(got, "a approve · d deny · A always · g grant · space mark · * mark all · m mode") || !strings.HasSuffix(strings.TrimRight(got, " │"), "? help") {
		t.Fatalf("full hints: %q", got)
	}
	m.w = 100
	if got := footerOf(m); !strings.Contains(got, "a approve") || !strings.HasSuffix(strings.TrimRight(got, " │"), "? help") {
		t.Fatalf("100 cols: %q", got)
	}
	m.w = 70
	if got := footerOf(m); strings.Contains(got, "approve") || !strings.Contains(got, "a d A g") || !strings.HasSuffix(strings.TrimRight(got, " │"), "?") {
		t.Fatalf("under 80 columns only the keys show: %q", got)
	}
	m.w = 120
	m.setFlash(flashOK, "✓ done")
	if got := footerOf(m); !strings.Contains(got, "✓ done") || strings.Contains(got, "approve") {
		t.Fatalf("flash does not replace the hints: %q", got)
	}
	m.confirmQuit = true
	if got := footerOf(m); !strings.Contains(got, "quit? 1 pending") {
		t.Fatalf("prompt does not beat the flash: %q", got)
	}
	m.confirmQuit = false
	m.clearFlash()
	m.tab = tabGrants
	if got := footerOf(m); !strings.Contains(got, "c new · e edit · x set expiry · r revoke") {
		t.Fatalf("grants hints: %q", got)
	}
	m.tab = tabMode
	if got := footerOf(m); !strings.Contains(got, "b bypass · l lockdown · n normal") {
		t.Fatalf("mode hints: %q", got)
	}
	m.tab = tabSessions
	if got := footerOf(m); !strings.Contains(got, "enter focus · r refresh · 1–5 tabs") || strings.Contains(got, "read-only") {
		t.Fatalf("sessions hints: %q", got)
	}
}

func TestTheFilledBadgeIsOnlyOnTheActiveApprovalsTab(t *testing.T) {
	withColor(t)
	m := quietModel(t)
	m.reqs = []event{{RequestID: 1}, {RequestID: 2}, {RequestID: 3}}
	if !strings.Contains(m.tabBar(), pill("3", colBadge)) {
		t.Fatalf("approvals tab has no filled badge: %q", m.tabBar())
	}
	m.tab = tabGrants
	if strings.Contains(m.tabBar(), pill("3", colBadge)) || !strings.Contains(m.tabBar(), cBadge.Render("3")) {
		t.Fatalf("an inactive tab got the filled badge: %q", m.tabBar())
	}
}

func TestRemovedByTimeoutReadsAsExpiredNotApproved(t *testing.T) {
	if got := removedBy("timeout"); got != "expired, not approved" {
		t.Fatal(got)
	}
	if got := removedBy("web"); got != "handled on web" {
		t.Fatal(got)
	}
	m, _ := windowClient(t)
	m = step(m, addMsg{RequestID: 5, Action: "ls"})
	m = step(m, removeMsg{id: 5, by: "timeout"})
	if !strings.Contains(strings.Join(m.log, "\n"), "expired, not approved") {
		t.Fatalf("log %q", m.log)
	}
}

func TestAnEmptyQueueShowsExpiringGrantsAndTheLastFiveDecisions(t *testing.T) {
	at := time.Unix(1_700_000_000, 0)
	pinClock(t, at)
	in := func(d time.Duration) *int64 { v := at.Add(d).UnixMilli(); return &v }
	m, _ := windowClient(t)
	m.w, m.h = 100, 30
	m.setGrants([]grant{
		{ID: "a", Match: "late grant", ExpiresAt: in(5 * time.Hour)},
		{ID: "b", Match: "soon grant", ExpiresAt: in(10 * time.Minute)},
		{ID: "c", Match: "never grant"},
		{ID: "d", Match: "past grant", ExpiresAt: in(-time.Minute)},
	})
	for i := range 7 {
		m.note("decision " + string(rune('A'+i)))
	}
	view := stripANSI(m.screen())
	for _, want := range []string{"✓ nothing waiting for you", "Grants expiring soon", "soon grant", "10m left", "late grant", "Recent decisions", "decision C", "decision G"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q:\n%s", want, view)
		}
	}
	for _, banned := range []string{"never grant", "past grant", "decision A", "decision B"} {
		if strings.Contains(view, banned) {
			t.Fatalf("empty view lists %q:\n%s", banned, view)
		}
	}
	if strings.Index(view, "soon grant") > strings.Index(view, "late grant") {
		t.Fatalf("grants are not soonest first:\n%s", view)
	}
}

func TestTheBrandRunsThroughTheThemeColors(t *testing.T) {
	withColor(t)
	line := brand()
	if got := stripANSI(line); got != "💵 THE BROKER" {
		t.Fatalf("got %q", got)
	}
	sgr := func(c lipgloss.Color) string {
		return strings.TrimSuffix(strings.TrimPrefix(lipgloss.NewStyle().Foreground(c).Render("x"), "\x1b["), "mx\x1b[0m")
	}
	rest := line
	for i, stop := range brandStops {
		at := strings.Index(rest, sgr(stop))
		if at < 0 {
			t.Fatalf("theme color %d (%s) is missing or out of order: %q", i, stop, line)
		}
		rest = rest[at+1:]
	}
	background := strings.TrimSuffix(strings.TrimPrefix(base.Render("x"), "\x1b["), "mx\x1b[0m")
	if cells := strings.Count(line, "\x1b[0m"); strings.Count(line, background) != cells {
		t.Errorf("every cell needs the theme background: %q", line)
	}
}
