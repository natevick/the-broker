package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestGrantUseFoldsIntoTheCommandItAllowed(t *testing.T) {
	at := time.Unix(1_700_000_000, 0)
	lines := busyActivity(at)
	views := foldActivity(lines, nil, "all")
	if len(views) != len(lines)-1 {
		t.Fatalf("%d entries for %d lines", len(views), len(lines))
	}
	for _, v := range views {
		if v.Kind == "grant-use" {
			t.Fatalf("grant-use was not folded: %+v", v)
		}
	}
	alone := []string{lines[2]}
	if got := foldActivity(alone, nil, "all"); len(got) != 1 || got[0].Kind != "grant-use" {
		t.Fatalf("a grant-use with no following line must stay: %+v", got)
	}
	other := []string{lines[2], lines[1]}
	if got := foldActivity(other, nil, "all"); len(got) != 2 {
		t.Fatalf("a grant-use followed by another request was folded: %d", len(got))
	}
	zero := []string{
		activityLineT(t, map[string]any{"action": "grant use: x", "decision": "grant-use", "grantId": "g", "decisionReason": "g expires never uses 1 · all sessions", "requestId": 0}),
		activityLineT(t, map[string]any{"action": "ls", "decision": "allow", "decisionReason": "Allowed by policy rule", "requestId": 0}),
	}
	if got := foldActivity(zero, nil, "all"); len(got) != 2 {
		t.Fatalf("request id 0 matched everything: %d", len(got))
	}
}

func activityLineT(t *testing.T, v map[string]any) string {
	t.Helper()
	return activityLine(t, v)
}

func TestModeEntriesAreHumanized(t *testing.T) {
	for _, tc := range []struct {
		mode, reason string
		cmd, dec     string
		tone         string
	}{
		{"bypass", "bypass for 900000", "mode → bypass", "bypass for 15m", "flake"},
		{"bypass", "bypass for 15m", "mode → bypass", "bypass for 15m", "flake"},
		{"bypass", "bypass for until-midnight", "mode → bypass", "bypass for until midnight", "flake"},
		{"bypass", "bypass for 5400000", "mode → bypass", "bypass for 1h30m", "flake"},
		{"normal", "normal", "mode → normal", "back to policy", "pass"},
		{"lockdown", "lockdown", "mode → lockdown", "every request refused", "fail"},
	} {
		v := presentActivity(activityLine(t, map[string]any{"action": "mode " + tc.mode, "decision": "mode", "decisionReason": tc.reason, "mode": tc.mode}), nil)
		if v.Command != tc.cmd || v.Decision != tc.dec || v.Tone != tc.tone || v.Glyph != "⚑" || v.Kind != "mode" {
			t.Errorf("%s/%s: %+v", tc.mode, tc.reason, v)
		}
	}
}

func TestPolicyDecisionsDropTheSessionPhraseButHumanOnesKeepIt(t *testing.T) {
	session := map[string]any{"id": "abcd1234", "status": "unverified"}
	policy := presentActivity(activityLine(t, map[string]any{"action": "ls", "decision": "allow", "decisionReason": "Allowed by policy rule", "session": session}), nil)
	if strings.Contains(policy.Decision, "session") {
		t.Fatalf("policy line still names a session: %q", policy.Decision)
	}
	for _, reason := range []string{"Bypass mode active", "Proxy in lockdown mode"} {
		v := presentActivity(activityLine(t, map[string]any{"action": "ls", "decision": "allow", "decisionReason": reason, "session": session}), nil)
		if strings.Contains(v.Decision, "session") {
			t.Fatalf("%q still names a session: %q", reason, v.Decision)
		}
	}
	human := presentActivity(activityLine(t, map[string]any{"action": "ls", "decision": "allow", "decisionReason": "Approved by the operator", "session": session}), nil)
	if !strings.Contains(human.Decision, "session abcd1234 unverified") {
		t.Fatalf("a human decision lost its session: %q", human.Decision)
	}
}

func TestActivityRowsAreTwoLinesWithRightAlignedColumnsAndLocalTime(t *testing.T) {
	at := time.Date(2026, 10, 16, 14, 7, 0, 0, time.UTC)
	ts := at.Format(time.RFC3339Nano)
	v := presentActivity(activityLine(t, map[string]any{
		"timestamp": ts, "action": "make lint", "decision": "allow", "decisionReason": "Allowed by policy rule",
		"result": map[string]any{"exitCode": 2, "durationMs": 61000},
	}), nil)
	if want := at.Local().Format("15:04"); v.Time != want || v.Exit != "exit 2" || v.Dur != "1m1s" {
		t.Fatalf("%+v want time %s", v, want)
	}
	for _, w := range []int{60, 100, 190} {
		rows := activityRow(v, true, w)
		if len(rows) != 2 {
			t.Fatalf("%d lines", len(rows))
		}
		first := stripANSI(rows[0])
		if len([]rune(first)) != w || !strings.HasSuffix(first, "exit 2 · 1m1s    "+v.Time) || !strings.Contains(first, "make lint") {
			t.Fatalf("width %d: %q", w, first)
		}
	}
	bare := presentActivity(activityLine(t, map[string]any{"timestamp": ts, "action": "ls", "decision": "deny", "decisionReason": "Denied by policy rule"}), nil)
	if first := stripANSI(activityRow(bare, false, 80)[0]); !strings.HasSuffix(first, "             "+bare.Time) {
		t.Fatalf("no-result row %q", first)
	}
	if raw := activityRow(activityView{Raw: "not json"}, false, 40); len(raw) != 2 || !strings.Contains(raw[0], "not json") {
		t.Fatalf("raw row %v", raw)
	}
	if got := auditClock([]byte(`"yesterday"`)); got != "" {
		t.Fatalf("unparseable timestamp %q", got)
	}
}

func TestActivityWindowsByEntryAndFollowsTheTail(t *testing.T) {
	m, _ := windowClient(t)
	m.w, m.h = 100, 24
	m.tab = tabActivity
	for i := range 60 {
		m.activity = append(m.activity, activityLine(t, map[string]any{"action": fmt.Sprintf("cmd-%02d", i), "decision": "allow", "decisionReason": "Allowed by policy rule"}))
	}
	view := stripANSI(m.screen())
	if !strings.Contains(view, "cmd-59") || strings.Contains(view, "cmd-00") || !strings.Contains(view, "▲ ") {
		t.Fatalf("tail view:\n%s", view)
	}
	m, _ = press(m, "home")
	if view = stripANSI(m.screen()); !strings.Contains(view, "cmd-00") || strings.Contains(view, "cmd-59") || !strings.Contains(view, "▼ ") {
		t.Fatalf("home view:\n%s", view)
	}
	for range 5 {
		m, _ = press(m, "j")
	}
	if m.acursor != 5 || !m.apinned {
		t.Fatalf("cursor %d pinned %v", m.acursor, m.apinned)
	}
	m, _ = press(m, "end")
	m = step(m, activityLineMsg{line: activityLine(t, map[string]any{"action": "newest", "decision": "allow", "decisionReason": "Allowed by policy rule"})})
	if view = stripANSI(m.screen()); !strings.Contains(view, "newest") || m.apinned {
		t.Fatalf("a new line did not follow the tail:\n%s", view)
	}
}

func TestActivityFilterCyclesAndOnlyKeepsItsKind(t *testing.T) {
	at := time.Unix(1_700_000_000, 0)
	m, _ := windowClient(t)
	m.tab = tabActivity
	m.activity = busyActivity(at)
	counts := map[string]int{"all": 5, "approved": 3, "denied": 1, "grant": 1, "mode": 1}
	for _, name := range activityFilters {
		if m.activityFilter() != name {
			t.Fatalf("filter %s, want %s", m.activityFilter(), name)
		}
		if got := len(m.activityEntries()); got != counts[name] {
			t.Errorf("%s keeps %d, want %d", name, got, counts[name])
		}
		if !strings.Contains(stripANSI(m.screen()), "f filter: "+name) {
			t.Errorf("footer does not show the %s filter", name)
		}
		m, _ = press(m, "f")
	}
	if m.activityFilter() != "all" {
		t.Fatal("f did not wrap")
	}
	m.afilter = 2
	m.activity = []string{busyActivity(at)[0]}
	if view := stripANSI(m.screen()); !strings.Contains(view, "nothing matches the denied filter") {
		t.Fatalf("empty filter:\n%s", view)
	}
}
