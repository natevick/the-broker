package main

import (
	"strings"
	"testing"
	"time"
)

func TestSelectionStaysOnItsRequestWhenAnotherIsDecidedElsewhere(t *testing.T) {
	m := quietModel(t)
	m = step(m, addMsg{RequestID: 1, Action: "psql"})
	m = step(m, addMsg{RequestID: 2, Action: "aws s3 ls"})
	m = step(m, addMsg{RequestID: 3, Action: "systemctl restart", Root: true})
	m, _ = press(m, "j")
	if m.selID != 2 {
		t.Fatalf("selID %d", m.selID)
	}
	m = step(m, removeMsg{id: 1, by: "web"})
	if m.selID != 2 || m.selected() == nil || m.selected().Action != "aws s3 ls" {
		t.Fatalf("selection moved to %d", m.selID)
	}
	m = step(m, addMsg{RequestID: 4, Action: "ls"})
	if m.selID != 2 {
		t.Fatalf("an add moved the selection to %d", m.selID)
	}
}

func TestSelectionMovesToNextByPositionAndRootIsGuarded(t *testing.T) {
	m, sent := windowClient(t)
	m = step(m, addMsg{RequestID: 1, Action: "psql"})
	m = step(m, addMsg{RequestID: 2, Action: "aws s3 ls"})
	m = step(m, addMsg{RequestID: 3, Action: "systemctl restart", Root: true})
	m, _ = press(m, "j")
	m = step(m, removeMsg{id: 2, by: "web"})
	if m.selID != 3 || !m.selected().Root {
		t.Fatalf("selID %d", m.selID)
	}
	m, _ = pressNow(m, "a")
	if len(m.reqs) != 2 || len(sent()) != 0 {
		t.Fatalf("a acted on the ROOT request right after it was selected: reqs %d lines %q", len(m.reqs), sent())
	}
	pinClock(t, clock().Add(guardFor+time.Millisecond))
	m, _ = pressNow(m, "d")
	got := waitLines(t, sent, 1)
	if !strings.Contains(got[0], `"id":3`) || !strings.Contains(got[0], `"decision":"deny"`) {
		t.Fatalf("%q", got)
	}
}

func TestSelectionFallsBackToPreviousWhenLastIsRemoved(t *testing.T) {
	m := quietModel(t)
	m = step(m, addMsg{RequestID: 1})
	m = step(m, addMsg{RequestID: 2})
	m, _ = press(m, "j")
	m = step(m, removeMsg{id: 2, by: "web"})
	if m.selID != 1 {
		t.Fatalf("selID %d", m.selID)
	}
	m = step(m, removeMsg{id: 1, by: "web"})
	if m.selID != 0 || m.selected() != nil {
		t.Fatalf("selID %d", m.selID)
	}
}

func TestFirstRequestIsSelectedUnderGuard(t *testing.T) {
	m := quietModel(t)
	m = step(m, addMsg{RequestID: 5})
	if m.selID != 5 || !clock().Before(m.guardUntil) {
		t.Fatalf("selID %d guardUntil %v", m.selID, m.guardUntil)
	}
}

func TestDoubleKeyDecidesExactlyOneRequest(t *testing.T) {
	m, sent := windowClient(t)
	m = step(m, addMsg{RequestID: 1, Action: "psql"})
	m = step(m, addMsg{RequestID: 2, Action: "systemctl", Root: true})
	m, _ = press(m, "a")
	m, _ = pressNow(m, "a")
	lines := waitLines(t, sent, 1)
	if len(lines) != 1 || len(m.reqs) != 1 || m.reqs[0].RequestID != 2 {
		t.Fatalf("lines %q reqs %v", lines, m.reqs)
	}
	if !strings.Contains(m.flash, "✓ approved #1 psql") {
		t.Fatalf("flash %q", m.flash)
	}
}

func TestKeyRepeatIsBlockedAndRestartsTheGuard(t *testing.T) {
	at := time.Unix(1_700_000_000, 0)
	pinClock(t, at)
	m := quietModel(t)
	if m.blocked("a") {
		t.Fatal("first press blocked")
	}
	pinClock(t, at.Add(100*time.Millisecond))
	if !m.blocked("a") {
		t.Fatal("repeat within 150ms was not blocked")
	}
	pinClock(t, at.Add(500*time.Millisecond))
	if !m.blocked("d") {
		t.Fatal("guard did not outlast the repeat")
	}
	pinClock(t, at.Add(700*time.Millisecond))
	if m.blocked("d") {
		t.Fatal("guard never lifted")
	}
}

func TestWindowOpensGuarded(t *testing.T) {
	m := newApp("/nonexistent", false, nil)
	if !m.blocked("a") {
		t.Fatal("keys act the instant the window opens")
	}
}

func TestQuitAsksWhileRequestsArePending(t *testing.T) {
	m := quietModel(t)
	m, cmd := press(m, "q")
	if !m.quitting || !quits(cmd) {
		t.Fatal("q with nothing pending should quit")
	}

	m = quietModel(t)
	m = step(m, addMsg{RequestID: 1})
	m = step(m, addMsg{RequestID: 2})
	m, cmd = press(m, "q")
	if m.quitting || cmd != nil || !m.confirmQuit || !strings.Contains(m.View(), "quit? 2 pending") {
		t.Fatalf("q did not ask: quitting %v prompt %v", m.quitting, m.confirmQuit)
	}
	for _, k := range []string{"q", "y", "a", "d", "x"} {
		m, cmd = press(m, k)
		if m.quitting || quits(cmd) || !m.confirmQuit || len(m.reqs) != 2 {
			t.Fatalf("%s acted on the quit prompt", k)
		}
	}
	m, _ = press(m, "esc")
	if m.confirmQuit || m.quitting {
		t.Fatal("esc did not cancel")
	}
	m, _ = press(m, "q")
	_, cmd = press(m, "enter")
	if !quits(cmd) {
		t.Fatal("enter did not quit")
	}

	m = quietModel(t)
	m = step(m, addMsg{RequestID: 1})
	m, _ = press(m, "q")
	_, cmd = press(m, "ctrl+c")
	if !quits(cmd) {
		t.Fatal("ctrl+c must quit even with a prompt open")
	}
}

func TestMJumpsToModeAndTypesIntoFields(t *testing.T) {
	m := quietModel(t)
	m, _ = press(m, "m")
	if m.tab != tabMode {
		t.Fatalf("tab %d", m.tab)
	}
	m, _ = press(m, "b")
	m, _ = press(m, "m")
	if m.tab != tabMode || m.modeInput.Value() != "15mm" {
		t.Fatalf("m was not typed into the bypass input: tab %d %q", m.tab, m.modeInput.Value())
	}
}

func TestShortIDIsTheShortestUniqueSuffixOfThreeOrMoreDigits(t *testing.T) {
	pending := func(ids ...int) []event {
		var evs []event
		for _, id := range ids {
			evs = append(evs, event{RequestID: id})
		}
		return evs
	}
	cases := []struct {
		name string
		id   int
		reqs []event
		want string
	}{
		{"alone keeps three digits", 1792373177432, pending(1792373177432), "#432"},
		{"neighbours differ in the last digits", 1792373177432, pending(1792373177432, 1792373177433), "#432"},
		{"shared last three digits extend the suffix", 1792373175432, pending(1792373175432, 1792373177432), "#5432"},
		{"shared last four digits", 1792373175432, pending(1792373175432, 1792373165432), "#75432"},
		{"short ids stay whole", 7, pending(7, 8), "#7"},
		{"two digits stay whole", 41, pending(41), "#41"},
		{"exactly three digits", 432, pending(432, 433), "#432"},
		{"suffix of a shorter pending id", 5432, pending(5432, 432), "#5432"},
		{"not pending at all", 1792373177432, nil, "#432"},
	}
	for _, tc := range cases {
		if got := shortID(tc.id, tc.reqs); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}

func TestShortIDsAppearEverywhereAndFullIDOnlyInCardHeader(t *testing.T) {
	m, _ := windowClient(t)
	m = step(m, addMsg{RequestID: 1792373177432, Action: "psql", Context: "a/b"})
	m = step(m, addMsg{RequestID: 1792373177433, Action: "ls", Context: "a/b"})
	view := m.View()
	if !strings.Contains(view, "#432") || !strings.Contains(view, "#433") {
		t.Fatalf("rows:\n%s", view)
	}
	if strings.Count(view, "1792373177432") != 1 || strings.Contains(view, "1792373177433") {
		t.Fatalf("full id must appear once, for the selected card header only:\n%s", view)
	}
	m, _ = press(m, "a")
	if !strings.Contains(m.flash, "✓ approved #432 psql") || strings.Contains(m.flash, "1792373177432") {
		t.Fatalf("flash %q", m.flash)
	}

	o, _ := overlayClient(t)
	o = step(o, addMsg{RequestID: 1792373177432, Action: "psql", Context: "a/b"})
	if !strings.Contains(o.overlayView(), "#432  COMMAND  #1792373177432") {
		t.Fatalf("overlay:\n%s", o.overlayView())
	}
}

func TestGrantEditorRefusesRootAndNonGrantableRequests(t *testing.T) {
	cases := map[string]struct {
		ev   event
		want string
	}{
		"root":          {event{RequestID: 7, Action: "systemctl restart x", Root: true, Grantable: true}, "Grant is not available for root requests"},
		"not grantable": {event{RequestID: 7, Argv: []string{"ls"}}, "This request can't be turned into a grant"},
	}
	for name, tc := range cases {
		m, sent := windowClient(t)
		m = step(m, addMsg(tc.ev))
		m, _ = press(m, "g")
		if m.editor != nil || m.flash != tc.want || len(sent()) != 0 {
			t.Fatalf("%s: editor %v flash %q", name, m.editor != nil, m.flash)
		}
	}
	m, _ := windowClient(t)
	m = step(m, addMsg{RequestID: 7, Argv: []string{"ls"}, Grantable: true})
	m, _ = press(m, "g")
	if m.editor == nil {
		t.Fatal("a grantable request must open the editor")
	}
}

func TestRootRequestIsTaggedAndAlwaysAndGrantAreDisabled(t *testing.T) {
	withColor(t)
	m, sent := windowClient(t)
	m = step(m, addMsg{RequestID: 7, Action: `ROOT ["/usr/bin/systemctl","restart","x"]`, Root: true, Grantable: true, AllowAlwaysNote: "a root command is not allowlisted"})
	m = step(m, addMsg{RequestID: 8, Action: "ls", Grantable: true, AllowAlwaysRule: "ls **"})
	m = unguarded(m)
	view := m.View()
	rowTag := cRed.Bold(true).Render("ROOT ")
	if !strings.Contains(view, rowTag) || !strings.Contains(view, rootBadge()) {
		t.Fatalf("root tag missing from the list or the card:\n%s", view)
	}
	for _, line := range strings.Split(view, "\n") {
		if strings.Contains(line, "#7 ") && strings.Count(stripANSI(line), "ROOT") != 1 {
			t.Fatalf("the list row repeats ROOT: %q", stripANSI(line))
		}
	}
	if !strings.Contains(view, cDim.Render("A")+cDim.Render(" always")) || !strings.Contains(view, cDim.Render("g")+cDim.Render(" grant")) {
		t.Fatalf("A and g are not dimmed for root:\n%s", view)
	}
	m, _ = press(m, "A")
	m, _ = press(m, "g")
	if m.armDecision != "" || m.editor != nil || len(sent()) != 0 {
		t.Fatal("A or g acted on a root request")
	}
	m, _ = press(m, "j")
	view = m.View()
	if strings.Count(view, rootBadge()) != 0 || !strings.Contains(view, cYellow.Render("A")+cDim.Render(" always")) {
		t.Fatalf("a normal request inherited the root styling or lost its hints:\n%s", view)
	}
}

func unguarded(m model) model {
	m.guardUntil, m.lastKey = time.Time{}, ""
	return m
}
