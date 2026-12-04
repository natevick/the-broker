package main

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
)

func modeModel(t *testing.T, name string, expiresIn time.Duration) model {
	t.Helper()
	m, _ := windowClient(t)
	m.w, m.h = 100, 30
	m.modeName = name
	if expiresIn != 0 {
		exp := clock().Add(expiresIn).UnixMilli()
		m.modeExp = &exp
	}
	return m
}

func TestModeTabShowsALargePillForEachState(t *testing.T) {
	withColor(t)
	at := time.Date(2026, 10, 16, 19, 0, 0, 0, time.Local)
	pinClock(t, at)
	for _, tc := range []struct {
		name  string
		exp   time.Duration
		label string
		color lipgloss.Color
		blurb string
	}{
		{"normal", 0, "NORMAL", colPass, "Policy decides"},
		{"bypass", 22 * time.Minute, "BYPASS 22m", colPending, "auto-approved until 19:22"},
		{"lockdown", 0, "LOCKDOWN", colFail, "Every request is refused"},
	} {
		m := modeModel(t, tc.name, tc.exp)
		m.tab = tabMode
		view := m.screen()
		if !strings.Contains(view, bigPill(tc.label, tc.color)[:20]) {
			t.Fatalf("%s: no large pill:\n%s", tc.name, view)
		}
		plain := stripANSI(view)
		if !strings.Contains(plain, tc.label) || !strings.Contains(plain, tc.blurb) {
			t.Fatalf("%s:\n%s", tc.name, plain)
		}
		if got := lipgloss.Height(bigPill(tc.label, tc.color)); got != 3 {
			t.Fatalf("pill is %d rows", got)
		}
	}
	m := modeModel(t, "bypass", 0)
	exp := clock().Add(-time.Minute).UnixMilli()
	m.modeExp, m.tab = &exp, tabMode
	if plain := stripANSI(m.screen()); !strings.Contains(plain, "NORMAL") || !strings.Contains(plain, "bypass expired") {
		t.Fatalf("expired bypass:\n%s", plain)
	}
}

func TestModeRowsSayWhatEachModeDoes(t *testing.T) {
	m := modeModel(t, "lockdown", 0)
	m.tab = tabMode
	flat := strings.Join(strings.Fields(boxToSpace(m.screen())), " ")
	for _, want := range []string{
		"b Bypass auto-approve every ask for a duration (Enter to confirm)",
		"l Lockdown refuse every request until you set normal (immediate)",
		"n Normal back to policy (Enter to confirm)",
	} {
		if !strings.Contains(flat, want) {
			t.Fatalf("missing %q:\n%s", want, flat)
		}
	}
	m.modeName = "normal"
	if flat = strings.Join(strings.Fields(boxToSpace(m.screen())), " "); !strings.Contains(flat, "back to policy (already normal)") {
		t.Fatalf("normal row:\n%s", flat)
	}
}

func TestBypassConfirmSaysWhatBypassDoesAndWhenItEnds(t *testing.T) {
	at := time.Date(2026, 10, 16, 18, 52, 0, 0, time.Local)
	pinClock(t, at)
	m, sent := windowClient(t)
	m.w, m.h = 100, 30
	m.tab = tabMode
	m, _ = press(m, "b")
	flat := func() string { return strings.Join(strings.Fields(boxToSpace(m.screen())), " ") }
	if !strings.Contains(flat(), "Bypass for 15m: every ask is auto-approved until 19:07. "+bypassLimits) {
		t.Fatalf("default confirm:\n%s", flat())
	}
	m, _ = press(m, "right")
	if !strings.Contains(flat(), "Bypass for 1h: every ask is auto-approved until 19:52.") {
		t.Fatalf("1h chip:\n%s", flat())
	}
	for range 3 {
		m, _ = press(m, "right")
	}
	m = typeText(m, "30")
	if !strings.Contains(flat(), "Bypass for 30m: every ask is auto-approved until 19:22.") {
		t.Fatalf("a bare number is minutes:\n%s", flat())
	}
	m.modeInput.SetValue("soon")
	if !strings.Contains(flat(), "not a valid duration") {
		t.Fatalf("invalid duration:\n%s", flat())
	}
	m.modeInput.SetValue("indefinite")
	if !strings.Contains(flat(), "bypass needs a finite duration") {
		t.Fatalf("indefinite:\n%s", flat())
	}
	m.modeInput.SetValue("30")
	m, _ = press(m, "enter")
	if got := decodeLine(t, waitLines(t, sent, 1)[0]); got["mode"] != "bypass" || got["duration"] != float64(30*60*1000) {
		t.Fatalf("%#v", got)
	}
	if m.modeArm {
		t.Fatal("the prompt stayed armed after Enter")
	}
}

func TestFrameBorderTakesTheModeTintOnEveryTab(t *testing.T) {
	withColor(t)
	pinClock(t, time.Unix(1_700_000_000, 0))
	for _, tc := range []struct {
		name string
		exp  time.Duration
		want lipgloss.Color
	}{{"bypass", time.Hour, colPending}, {"lockdown", 0, colFail}, {"normal", 0, colLine}} {
		for tab := range tabCount {
			m := modeModel(t, tc.name, tc.exp)
			m.reqs, m.selID = nil, 0
			m.tab = tab
			if got := m.frameColor(); got != tc.want {
				t.Fatalf("%s tab %d: frame %s, want %s", tc.name, tab, got, tc.want)
			}
			top := strings.Split(m.screen(), "\n")[0]
			if !strings.Contains(top, base.Foreground(tc.want).Render("┌")[:24]) {
				t.Fatalf("%s tab %d: the top border is not painted %s: %q", tc.name, tab, tc.want, top)
			}
		}
	}
	m := modeModel(t, "bypass", -time.Minute)
	if _, tinted := m.modeTint(); tinted {
		t.Fatal("an expired bypass still tints the frame")
	}
}

func TestHeaderPillFollowsTheMode(t *testing.T) {
	withColor(t)
	pinClock(t, time.Unix(1_700_000_000, 0))
	for name, want := range map[string]string{
		"normal":   pill("NORMAL", colPass),
		"lockdown": pill("LOCKDOWN", colFail),
		"":         pill("…", colInk3),
	} {
		m := modeModel(t, name, 0)
		if !strings.Contains(m.headerLine(), want) {
			t.Fatalf("%q: header pill missing: %q", name, m.headerLine())
		}
	}
	m := modeModel(t, "bypass", 12*time.Minute)
	if !strings.Contains(m.headerLine(), pill("BYPASS 12m", colPending)) {
		t.Fatal("bypass pill")
	}
}

func TestPendingBorderIsOrangeAndRedIsLockdownOnly(t *testing.T) {
	pinClock(t, time.Unix(1_700_000_000, 0))
	m := modeModel(t, "normal", 0)
	m.reqs, m.selID = []event{{RequestID: 1}}, 1
	if got := m.frameColor(); got != colBadge {
		t.Fatalf("pending border %s, want the badge orange", got)
	}
	m.tab = tabGrants
	if got := m.frameColor(); got != colLine {
		t.Fatalf("pending border leaks onto another tab: %s", got)
	}
	m.tab, m.modeName = tabApprovals, "lockdown"
	if got := m.frameColor(); got != colFail {
		t.Fatalf("lockdown border %s", got)
	}
	m.modeName = "normal"
	m.conn = nil
	if got := m.frameColor(); got != colLine {
		t.Fatalf("an offline queue is not an attention border: %s", got)
	}
}
