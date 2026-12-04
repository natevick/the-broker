package main

import (
	"strings"
	"testing"
	"time"
)

func TestStripSpinnerDropsOnlyALeadingSymbolGlyph(t *testing.T) {
	for in, want := range map[string]string{
		"✳ fixing the builder": "fixing the builder",
		"◐ waiting":            "waiting",
		"⠋ thinking":           "thinking",
		"✳":                    "✳",
		"✳fix":                 "✳fix",
		"~/dev/agent":           "~/dev/agent",
		"[WIP] x":              "[WIP] x",
		"plain title":          "plain title",
		"":                     "",
	} {
		if got := stripSpinner(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestHeadlineIsTheWorkspaceLabelThenTheTitleThenThePaneID(t *testing.T) {
	for _, tc := range []struct {
		p    paneSession
		want string
	}{
		{paneSession{Workspace: "Widget", Title: "t", PaneID: "p-1"}, "Widget"},
		{paneSession{Title: "✳ the title", PaneID: "p-1"}, "the title"},
		{paneSession{PaneID: "p-1"}, "p-1"},
		{paneSession{}, "pane"},
	} {
		if got := paneHeadline(tc.p); got != tc.want {
			t.Errorf("%+v: %q want %q", tc.p, got, tc.want)
		}
	}
}

func TestSessionsGroupByMachineWithThisHostFirst(t *testing.T) {
	rows := []paneSession{
		{Machine: "mac", PaneID: "m1"}, {PaneID: "l1"}, {Machine: "box", PaneID: "b1"}, {PaneID: "l2"}, {Machine: "mac", PaneID: "m2"},
	}
	var got []string
	for _, p := range groupSessions(rows) {
		got = append(got, p.PaneID)
	}
	if strings.Join(got, ",") != "l1,l2,m1,m2,b1" {
		t.Fatalf("order %v", got)
	}
}

func TestSessionsViewGroupsRowsAndShowsThePendingBadge(t *testing.T) {
	m := busyModel(t, 141, 40)
	m.tab = tabSessions
	view := stripANSI(m.screen())
	for _, want := range []string{"# LOCAL 2", "# MAC 1", "Widget", "Payment PCI", "the-broker", "fixing the report builder · p-3", "waiting for approval · p-9", "needs you", "2 pending", "Machine", "What skips approval"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q:\n%s", want, view)
		}
	}
	for _, spinner := range []string{"✳", "◐"} {
		if strings.Contains(view, spinner) {
			t.Fatalf("spinner %q was not stripped:\n%s", spinner, view)
		}
	}
	if strings.Index(view, "# LOCAL") > strings.Index(view, "# MAC") {
		t.Fatalf("this host must come first:\n%s", view)
	}
}

func TestPendingBadgeCountsOnlyLocalPanesWithClaimedRequests(t *testing.T) {
	m := busyModel(t, 141, 40)
	local := paneSession{PaneID: "p-9"}
	remote := paneSession{Machine: "mac", PaneID: "p-9"}
	if got := m.pendingFor(local); got != 2 {
		t.Fatalf("local pending %d", got)
	}
	if got := m.pendingFor(remote); got != 0 {
		t.Fatalf("a remote pane inherited a local claim: %d", got)
	}
}

func TestSessionSelectionSurvivesARefreshThatReorders(t *testing.T) {
	m := quietModel(t)
	m.setSessions([]paneSession{{PaneID: "a"}, {PaneID: "b"}, {Machine: "mac", PaneID: "c"}})
	m.scursor = 2
	m.setSessions([]paneSession{{Machine: "mac", PaneID: "c"}, {PaneID: "z"}, {PaneID: "a"}, {PaneID: "b"}})
	if p := m.selectedSession(); p == nil || p.PaneID != "c" || p.Machine != "mac" {
		t.Fatalf("selection moved to %+v", p)
	}
}

func TestSessionDetailListsGrantsThatSkipApproval(t *testing.T) {
	m := busyModel(t, 141, 40)
	exp := clock().Add(2 * time.Hour).UnixMilli()
	past := clock().Add(-time.Minute).UnixMilli()
	m.grants = []grant{
		{ID: "all", Match: "ls **", ExpiresAt: &exp},
		{ID: "mine", Match: "make lint", Session: grantSession{Pinned: true, PID: 5, Starttime: 1, Label: "7c41e0a2"}},
		{ID: "other", Match: "rm -rf", Session: grantSession{Pinned: true, PID: 6, Starttime: 1, Label: "ffffffff"}},
		{ID: "dead", Match: "old", ExpiresAt: &past},
	}
	var got []string
	for _, g := range m.skipsApproval(m.sessions[0]) {
		got = append(got, g.ID)
	}
	if strings.Join(got, ",") != "all,mine" {
		t.Fatalf("skips %v", got)
	}
	m.tab = tabSessions
	view := stripANSI(m.screen())
	if !strings.Contains(view, "ls **") || !strings.Contains(view, "2h left") || strings.Contains(view, "rm -rf") {
		t.Fatalf("detail:\n%s", view)
	}
}
