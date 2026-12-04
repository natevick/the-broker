package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func manyRequests(t *testing.T, n, w, h int) (model, func() []string, *clockAt) {
	t.Helper()
	c := newClockAt(t)
	m, sent := windowClient(t)
	m.w, m.h = w, h
	for i := 1; i <= n; i++ {
		m = step(m, addMsg{RequestID: 1000 + i, Action: fmt.Sprintf("cmd-%d", i), Argv: []string{fmt.Sprintf("cmd-%d", i)}, Context: "a/b"})
	}
	c.advance(t, guardFor+time.Millisecond)
	return m, sent, c
}

func TestApprovalsListWindowsAroundTheSelection(t *testing.T) {
	m, _, _ := manyRequests(t, 14, 141, 40)
	view := stripANSI(m.screen())
	if !strings.Contains(view, "#001") || !strings.Contains(view, "▼ ") || strings.Contains(view, "▲ ") {
		t.Fatalf("top of the list:\n%s", view)
	}
	for range 6 {
		m, _ = pressNow(m, "j")
	}
	view = stripANSI(m.screen())
	if !strings.Contains(view, "#007") || !strings.Contains(view, "▲ ") || !strings.Contains(view, "▼ ") {
		t.Fatalf("middle of the list:\n%s", view)
	}
	for range 7 {
		m, _ = pressNow(m, "j")
	}
	view = stripANSI(m.screen())
	if !strings.Contains(view, "#014") || strings.Contains(view, "▼ ") || !strings.Contains(view, "▲ ") {
		t.Fatalf("bottom of the list:\n%s", view)
	}
}

func TestEveryLayoutShowsTheSelectedRowWhateverTheQueueLength(t *testing.T) {
	for _, sz := range layoutSizes {
		m, _, _ := manyRequests(t, 30, sz[0], sz[1])
		for i := 0; i < 29; i++ {
			m, _ = pressNow(m, "j")
			if want := fmt.Sprintf("#%03d", i+2); !strings.Contains(stripANSI(m.screen()), want) {
				t.Fatalf("%dx%d: selected %s is not on screen:\n%s", sz[0], sz[1], want, stripANSI(m.screen()))
			}
		}
	}
}

func TestRootRequestShowsItsResolvedArgvNeverRawJSON(t *testing.T) {
	withColor(t)
	m, _ := windowClient(t)
	m = step(m, addMsg{RequestID: 7, Action: `ROOT ["/usr/bin/systemctl","restart","agent broker"]`, Root: true})
	view := stripANSI(m.screen())
	if !strings.Contains(view, "/usr/bin/systemctl restart 'agent broker'") {
		t.Fatalf("resolved argv missing:\n%s", view)
	}
	for _, raw := range []string{`["/usr`, `ROOT [`, `","restart`} {
		if strings.Contains(view, raw) {
			t.Fatalf("raw JSON %q on screen:\n%s", raw, view)
		}
	}
	if !strings.Contains(m.screen(), rootBadge()) {
		t.Fatal("ROOT badge missing from the detail")
	}
	if got := rootArgv(`ROOT ["a","b c"]`); len(got) != 2 || got[1] != "b c" {
		t.Fatalf("rootArgv %q", got)
	}
	if rootArgv(`ROOT not json`) != nil || rootArgv(`ROOT [1,2]`) != nil {
		t.Fatal("a malformed ROOT action produced an argv")
	}
	bad := event{RequestID: 8, Action: "ROOT not json", Root: true}
	if got := commandText(&bad); got != "not json" {
		t.Fatalf("fallback %q", got)
	}
}

func TestSessionNameLookupUsesTheLocalPaneWorkspaceAndMarksItClaimed(t *testing.T) {
	m, _ := windowClient(t)
	m.sessions = []paneSession{
		{Workspace: "Widget", PaneID: "p-3"},
		{Machine: "mac", Workspace: "Remote", PaneID: "p-4"},
	}
	for _, tc := range []struct {
		name string
		s    *approvalSession
		want string
	}{
		{"local pane maps", &approvalSession{HerdrPane: "p-3"}, "Widget"},
		{"remote pane never maps", &approvalSession{HerdrPane: "p-4"}, ""},
		{"unknown pane", &approvalSession{HerdrPane: "p-9"}, ""},
		{"no pane", &approvalSession{}, ""},
		{"no session", nil, ""},
	} {
		if got := m.workspaceOf(tc.s); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	m = step(m, addMsg{RequestID: 5, Action: "ls", Session: &approvalSession{ID: "7c41e0a2", Status: "mismatch", Claims: "e91c55aa", HerdrPane: "p-3"}})
	view := stripANSI(m.screen()) + "\n" + flatPane(m)
	for _, want := range []string{"Widget (claimed)", "✗ mismatch", "7c41e0a2 ✗ ID mismatch · claims e91c55aa · pane p-3 (claimed)"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q:\n%s", want, view)
		}
	}
}

func TestTheCommandIsNeverClippedSilently(t *testing.T) {
	huge := "HEADWORD " + strings.Repeat("filler ", 120) + "TAILWORD"
	c := newClockAt(t)
	m, sent := windowClient(t)
	m.w, m.h = 80, 24
	m = step(m, addMsg{RequestID: 1, Action: huge, Argv: []string{"psql", "-c", huge}, AllowAlwaysRule: "psql **", Reason: "because"})
	if !alwaysOffered(m.selected()) {
		t.Fatal("the fixture must offer Always, or the refusal below proves nothing")
	}
	c.advance(t, guardFor+time.Millisecond)

	view := stripANSI(m.screen())
	if !strings.Contains(view, "HEADWORD") || !strings.Contains(view, "▼ more") {
		t.Fatalf("a command that does not fit must scroll behind a marker:\n%s", view)
	}
	m, _ = pressNow(m, "a")
	if len(decisions(sent())) != 0 || !strings.Contains(m.flash, "cut off") {
		t.Fatalf("approved a command that is cut off: %q flash %q", sent(), m.flash)
	}
	c.advance(t, guardFor+time.Millisecond)
	m, _ = pressNow(m, "A")
	if m.armDecision != "" || !strings.Contains(m.flash, "cut off") {
		t.Fatalf("armed Always on a command that is cut off: %q %q", m.armDecision, m.flash)
	}
	for range 40 {
		c.advance(t, time.Second)
		m, _ = pressNow(m, "pgdown")
	}
	if !strings.Contains(stripANSI(m.screen()), "TAILWORD") {
		t.Fatalf("PgDn never reached the end of the command:\n%s", stripANSI(m.screen()))
	}
	c.advance(t, guardFor+time.Millisecond)
	m, _ = pressNow(m, "d")
	if got := waitDecisions(t, sent, 1); !strings.Contains(got[0], `"decision":"deny"`) {
		t.Fatalf("deny must always work: %q", got)
	}
}

func TestApproveNeedsTheWholeCommandOnScreenAndPgUpPgDnMoveTheDetail(t *testing.T) {
	c := newClockAt(t)
	m, sent := windowClient(t)
	m.w, m.h = 100, 20
	long := strings.TrimSpace(strings.Repeat("alpha beta gamma ", 14))
	m = step(m, addMsg{RequestID: 1, Argv: []string{"run", long}, Credentials: []string{"A_TOKEN", "B_TOKEN", "C_TOKEN"}, Reason: "r1 r2 r3 r4 r5 r6 r7 r8 r9 r10 r11 r12", AllowAlwaysNote: "n"})
	c.advance(t, guardFor+time.Millisecond)
	if m.commandCut() {
		t.Fatalf("a command that fits is reported cut: viewport %d", m.vp.Height)
	}
	m, _ = pressNow(m, "pgdown")
	if m.vp.YOffset == 0 {
		t.Fatalf("PgDn did not scroll a detail taller than its pane (height %d)", m.vp.Height)
	}
	c.advance(t, guardFor+time.Millisecond)
	m, _ = pressNow(m, "a")
	if len(decisions(sent())) != 0 || !strings.Contains(m.flash, "cut off") {
		t.Fatalf("approved with the command scrolled out of view: %q %q", sent(), m.flash)
	}
	m, _ = pressNow(m, "pgup")
	if m.vp.YOffset != 0 {
		t.Fatalf("PgUp did not return to the top: %d", m.vp.YOffset)
	}
	c.advance(t, guardFor+time.Millisecond)
	m, _ = pressNow(m, "a")
	if got := waitDecisions(t, sent, 1); !strings.Contains(got[0], `"decision":"approve"`) {
		t.Fatalf("%q", got)
	}
}

func TestArmedAlwaysShowsTheRuleAndHowToConfirm(t *testing.T) {
	c := newClockAt(t)
	m, _ := windowClient(t)
	m = step(m, addMsg{RequestID: 1, Argv: []string{"make", "lint"}, Action: "make lint", AllowAlwaysRule: "make lint **"})
	c.advance(t, guardFor+time.Millisecond)
	m, _ = pressNow(m, "A")
	view := stripANSI(m.screen())
	if !strings.Contains(view, "Allow Always installs: make lint **") || !strings.Contains(view, "Enter confirm · Esc cancel") {
		t.Fatalf("armed prompt:\n%s", view)
	}
	if strings.Contains(view, "✓ Approve") {
		t.Fatalf("the buttons stayed up while the prompt is armed:\n%s", view)
	}
}

func TestButtonsAreDisabledDuringTheGuardAndWhileMarked(t *testing.T) {
	withColor(t)
	m, _ := windowClient(t)
	m = step(m, addMsg{RequestID: 1, Argv: []string{"ls"}, Grantable: true, AllowAlwaysRule: "ls **"})
	approve := func(on bool) string { return strings.Split(button("✓ Approve", "a", colPass, on), "\n")[1] }
	if !strings.Contains(m.screen(), approve(false)) {
		t.Fatal("Approve is enabled during the guard")
	}
	m.guardUntil = time.Time{}
	if !strings.Contains(m.screen(), approve(true)) {
		t.Fatal("Approve is disabled after the guard")
	}
	m, _ = pressNow(m, " ")
	if !strings.Contains(m.screen(), approve(false)) {
		t.Fatal("Approve is enabled while requests are marked")
	}
}

func markModel(t *testing.T) (model, func() []string, *clockAt) {
	t.Helper()
	m, sent, c := manyRequests(t, 4, 141, 40)
	return m, sent, c
}

func TestSpaceMarksAndStarMarksAllOrNone(t *testing.T) {
	m, _, _ := markModel(t)
	m, _ = pressNow(m, " ")
	m, _ = pressNow(m, "j")
	m, _ = pressNow(m, "j")
	m, _ = pressNow(m, " ")
	if !m.marks[1001] || !m.marks[1003] || len(m.marks) != 2 {
		t.Fatalf("marks %v", m.marks)
	}
	m, _ = pressNow(m, " ")
	if m.marks[1003] || len(m.marks) != 1 {
		t.Fatalf("space did not unmark: %v", m.marks)
	}
	m, _ = pressNow(m, "*")
	if len(m.marks) != 4 {
		t.Fatalf("* did not mark all: %v", m.marks)
	}
	m, _ = pressNow(m, "*")
	if len(m.marks) != 0 {
		t.Fatalf("* did not clear: %v", m.marks)
	}
	m, _ = pressNow(m, " ")
	m, _ = pressNow(m, "esc")
	if len(m.marks) != 0 {
		t.Fatalf("esc kept marks: %v", m.marks)
	}
}

func TestWithMarksApproveAlwaysAndGrantAreRefusedAndThereIsNoBatchApprove(t *testing.T) {
	m, sent, c := markModel(t)
	m.reqs[0].Grantable, m.reqs[0].AllowAlwaysRule = true, "cmd-1 **"
	m, _ = pressNow(m, "*")
	for _, key := range []string{"a", "A", "g"} {
		c.advance(t, guardFor+time.Millisecond)
		m, _ = pressNow(m, key)
		if m.flash != marksRefusal || m.editor != nil || m.armDecision != "" || len(sent()) != 0 || len(m.reqs) != 4 {
			t.Fatalf("%s with marks: flash %q lines %q", key, m.flash, sent())
		}
	}
	if !strings.Contains(stripANSI(m.screen()), marksRefusal) {
		t.Fatalf("refusal is not on screen:\n%s", stripANSI(m.screen()))
	}
}

func TestBatchDenyAsksThenDeniesExactlyTheMarkedRequests(t *testing.T) {
	m, sent, c := markModel(t)
	m, _ = pressNow(m, " ")
	m, _ = pressNow(m, "j")
	m, _ = pressNow(m, "j")
	m, _ = pressNow(m, " ")
	c.advance(t, guardFor+time.Millisecond)
	m, _ = pressNow(m, "d")
	if !m.confirmDenyMarked || len(sent()) != 0 || !strings.Contains(stripANSI(m.screen()), "deny 2 marked? Enter confirm · Esc cancel") {
		t.Fatalf("d did not ask: %v lines %q\n%s", m.confirmDenyMarked, sent(), stripANSI(m.screen()))
	}
	for _, key := range []string{"a", "d", "A", "g", "x", "j"} {
		m, _ = pressNow(m, key)
		if len(sent()) != 0 || !m.confirmDenyMarked {
			t.Fatalf("%s acted on the prompt", key)
		}
	}
	m, _ = pressNow(m, "enter")
	if len(sent()) != 0 {
		t.Fatal("Enter inside the confirm gap decided")
	}
	m.armedAt = time.Now().Add(-time.Second)
	m, _ = pressNow(m, "enter")
	got := waitDecisions(t, sent, 2)
	if len(got) != 2 || !strings.Contains(got[0], `"id":1001`) || !strings.Contains(got[1], `"id":1003`) || strings.Contains(strings.Join(got, ""), `"approve"`) {
		t.Fatalf("batch deny sent %q", got)
	}
	if len(m.reqs) != 2 || len(m.marks) != 0 || m.confirmDenyMarked || m.flash != "✗ denied 2 marked" {
		t.Fatalf("after the batch: reqs %d marks %v flash %q", len(m.reqs), m.marks, m.flash)
	}
}

func TestARequestArrivingWhileMarkedIsNeverSweptIntoTheBatch(t *testing.T) {
	for _, armed := range []bool{false, true} {
		m, sent, c := markModel(t)
		m, _ = pressNow(m, "*")
		c.advance(t, guardFor+time.Millisecond)
		if armed {
			m, _ = pressNow(m, "d")
		}
		m = step(m, addMsg{RequestID: 2000, Action: "late", Argv: []string{"late"}})
		if m.marks[2000] || len(m.marks) != 4 || m.selID != 1001 {
			t.Fatalf("armed=%v: the new request was marked or took the selection: marks %v sel %d", armed, m.marks, m.selID)
		}
		if !armed {
			c.advance(t, guardFor+time.Millisecond)
			m, _ = pressNow(m, "d")
		}
		m.armedAt = time.Now().Add(-time.Second)
		m, _ = pressNow(m, "enter")
		got := waitDecisions(t, sent, 4)
		if len(got) != 4 || strings.Contains(strings.Join(got, ""), `"id":2000`) {
			t.Fatalf("armed=%v: batch deny reached the late request: %q", armed, got)
		}
		if len(m.reqs) != 1 || m.reqs[0].RequestID != 2000 {
			t.Fatalf("armed=%v: late request did not survive: %v", armed, m.reqs)
		}
	}
}

func TestMarksFollowTheQueue(t *testing.T) {
	m, sent, c := markModel(t)
	m, _ = pressNow(m, "*")
	m = step(m, removeMsg{id: 1002, by: "web"})
	if m.marks[1002] || len(m.marks) != 3 {
		t.Fatalf("a removed request stayed marked: %v", m.marks)
	}
	c.advance(t, guardFor+time.Millisecond)
	m, _ = pressNow(m, "d")
	if !strings.Contains(stripANSI(m.screen()), "deny 3 marked?") {
		t.Fatalf("prompt count did not follow the queue:\n%s", stripANSI(m.screen()))
	}
	m = step(m, connMsg{conn: m.conn})
	if len(m.marks) != 0 || len(decisions(sent())) != 0 {
		t.Fatalf("marks survived a reconnect replay: %v", m.marks)
	}
}

func TestSpaceKeyIsAMarkNotAScroll(t *testing.T) {
	m, _, _ := markModel(t)
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeySpace})
	if got := next.(model); !got.marks[1001] {
		t.Fatalf("tea space key did not mark: %v", got.marks)
	}
}

func TestBatchDenyThatCannotBeSentKeepsTheMarksAndThePromptDropsWhenNothingIsLeft(t *testing.T) {
	m, sent, c := markModel(t)
	m, _ = pressNow(m, "*")
	c.advance(t, guardFor+time.Millisecond)
	m, _ = pressNow(m, "d")
	m.armedAt = time.Now().Add(-time.Second)
	m.conn = nil
	m, _ = pressNow(m, "enter")
	if len(m.marks) != 4 || len(m.reqs) != 4 || m.flash != offlineNote || len(sent()) != 0 {
		t.Fatalf("an offline batch lost its marks: marks %v reqs %d flash %q", m.marks, len(m.reqs), m.flash)
	}

	m2, _, c2 := markModel(t)
	m2, _ = pressNow(m2, " ")
	c2.advance(t, guardFor+time.Millisecond)
	m2, _ = pressNow(m2, "d")
	m2 = step(m2, removeMsg{id: 1001, by: "web"})
	if m2.confirmDenyMarked || len(m2.marks) != 0 {
		t.Fatalf("the deny prompt stayed up for a request that is gone: %v %v", m2.confirmDenyMarked, m2.marks)
	}
}

func TestTwoVerifiedSessionsClaimingOnePaneNeverLookTheSame(t *testing.T) {
	m, _ := windowClient(t)
	m.w, m.h = 141, 30
	m.sessions = []paneSession{{Workspace: "Widget", PaneID: "p-3"}}
	push := func(id int, session string) {
		m = step(m, addMsg{RequestID: id, Argv: []string{"git", "push"}, Context: "globex/admin", Session: &approvalSession{ID: session, Status: "verified", HerdrPane: "p-3"}})
	}
	push(1, "7c41e0a2")
	push(2, "e91c55aa")
	rows := map[string]string{}
	for _, r := range m.reqs {
		rows[r.Session.ID] = stripANSI(m.rowContext(&r, false))
	}
	if rows["7c41e0a2"] == rows["e91c55aa"] {
		t.Fatalf("two different verified sessions render the same list row: %q", rows)
	}
	for id, row := range rows {
		if !strings.Contains(row, "Widget (claimed) · "+id+" ✓") {
			t.Fatalf("the check mark is not beside the id it verifies: %q", row)
		}
	}
	for _, r := range m.reqs {
		if got := sessionValue(r.Session); !strings.Contains(got, r.Session.ID+" ✓ verified") || !strings.HasSuffix(got, "pane p-3 (claimed)") {
			t.Fatalf("detail row %q", got)
		}
	}
}
