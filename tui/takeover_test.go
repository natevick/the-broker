package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

const fakeApps = `case "$1 $2" in "agent focus") echo '{"result":{"apps":["client:a"]}}';; esac`

// rexClient is the main screen inside rex with an app that switches when asked.
func rexClient(t *testing.T) (model, string, func() []string) {
	t.Helper()
	c, sent := overlayClient(t)
	reader = nil
	t.Cleanup(func() { reader = nil })
	log := fakeRex(t, fakeApps)
	m := newModel()
	m.conn = c.conn
	t.Cleanup(m.herdr.close)
	return m, log, sent
}

// run applies a message and every message its command produces, as bubbletea
// would, except timers.
func run(t *testing.T, m model, msg tea.Msg) model {
	t.Helper()
	next, cmd := m.Update(msg)
	m = next.(model)
	msgs, n := runBatch(cmd)
	for range n {
		select {
		case got := <-msgs:
			switch got.(type) {
			case shownMsg:
				m = step(m, got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a command never finished")
		}
	}
	return m
}

func focusCalls(t *testing.T, log string) (out []string) {
	t.Helper()
	time.Sleep(150 * time.Millisecond)
	for _, line := range calls(t, log, 1) {
		if strings.HasPrefix(line, "agent ") {
			out = append(out, line)
		}
	}
	return
}

// arrive is a request taking the screen of a user who was elsewhere.
func arrive(t *testing.T, m model, ids ...int) model {
	t.Helper()
	for _, id := range ids {
		m = run(t, m, addMsg{RequestID: id, Context: "a/b", Argv: []string{"ls"}, AllowAlwaysRule: "ls **"})
	}
	m = step(m, tea.FocusMsg{})
	return settled(m)
}

func settled(m model) model {
	m.opened = time.Now().Add(-5 * time.Second)
	m.guardUntil, m.lastKey, m.keyAt = time.Time{}, "", time.Time{}
	return m
}

func TestARequestTakesTheScreenAndADecisionGivesItBack(t *testing.T) {
	m, log, sent := rexClient(t)
	m = arrive(t, m, 7)
	if !m.take.active || m.take.wasHere || m.take.showing {
		t.Fatalf("%+v", m.take)
	}
	m, cmd := press(m, "a")
	runBatch(cmd)
	got := focusCalls(t, log)
	if len(got) != 2 || !strings.HasPrefix(got[0], "agent focus block:") || !strings.HasSuffix(got[0], " --platform macos") || got[1] != "agent back --client client:a" {
		t.Fatalf("calls %q", got)
	}
	if lines := sent(); len(lines) != 1 || !strings.Contains(lines[0], "approve") || m.take.active {
		t.Fatalf("sent %q take %+v", lines, m.take)
	}
}

func TestTheScreenIsGivenBackOnlyOnceTheQueueIsEmpty(t *testing.T) {
	m, log, sent := rexClient(t)
	m = arrive(t, m, 7, 8)
	m, cmd := press(m, "a")
	runBatch(cmd)
	if got := focusCalls(t, log); len(got) != 1 || !m.take.active {
		t.Fatalf("gave up with a request waiting: %q", got)
	}
	m, cmd = press(settled(m), "a")
	runBatch(cmd)
	if got := focusCalls(t, log); len(got) != 2 || len(sent()) != 2 {
		t.Fatalf("calls %q", got)
	}
}

// rex's server reports focus for a pane no app is showing, and reports nothing
// when the pane already was the session's focused one.
func TestAReportIsNeitherNeededNorEnoughToGoBack(t *testing.T) {
	for _, report := range []bool{true, false} {
		m, log, _ := rexClient(t)
		m = run(t, m, add(7, "a/b", "p"))
		if report {
			m = step(m, tea.FocusMsg{})
		}
		n := run(t, settled(m), removeMsg{id: 7, by: "timeout"})
		if got := focusCalls(t, log); len(got) != 1 || n.take.active {
			t.Fatalf("report %v: moved a user with no key here: %q", report, got)
		}
	}
	m, log, _ := rexClient(t)
	m = run(t, m, add(7, "a/b", "p"))
	_, cmd := press(settled(m), "a")
	runBatch(cmd)
	if got := focusCalls(t, log); len(got) != 2 {
		t.Fatalf("no report, key: %q", got)
	}
}

func TestAnOldKeyDoesNotSendBack(t *testing.T) {
	m, log, _ := rexClient(t)
	m = arrive(t, m, 7, 8)
	m, cmd := press(m, "a")
	runBatch(cmd)
	m.take.actedAt = time.Now().Add(-actFor - time.Second)
	m = run(t, m, removeMsg{id: 8, by: "timeout"})
	if got := focusCalls(t, log); len(got) != 1 || m.take.active {
		t.Fatalf("calls %q", got)
	}
}

func TestTheSecondRoundTripWorksWithNoReportAtAll(t *testing.T) {
	m, log, _ := rexClient(t)
	for id := 7; id < 10; id++ {
		m = run(t, m, add(id, "a/b", "p"))
		var cmd tea.Cmd
		m, cmd = press(settled(m), "a")
		runBatch(cmd)
	}
	if got := focusCalls(t, log); len(got) != 6 {
		t.Fatalf("calls %q", got)
	}
}

func TestAUserIdleInTheTUIForUnderAMinuteIsNotSentAway(t *testing.T) {
	m, log, _ := rexClient(t)
	m, _ = press(settled(m), "2")
	m.lastInput = time.Now().Add(-30 * time.Second)
	m = run(t, m, add(7, "a/b", "p"))
	_, cmd := press(settled(m), "a")
	runBatch(cmd)
	if got := focusCalls(t, log); len(got) != 1 {
		t.Fatalf("calls %q", got)
	}
}

func TestAFocusReportFromLongAgoDoesNotKeepTheUserInTheTUI(t *testing.T) {
	m, log, _ := rexClient(t)
	m = step(m, tea.FocusMsg{})
	m.lastInput = time.Now().Add(-hereFor - time.Second)
	m = run(t, m, add(7, "a/b", "p"))
	_, cmd := press(settled(m), "a")
	runBatch(cmd)
	if got := focusCalls(t, log); len(got) != 2 {
		t.Fatalf("calls %q", got)
	}
}

func TestAShowThatFailsKeepsTheAppsToGoBackIn(t *testing.T) {
	m, log, _ := rexClient(t)
	m = step(arrive(t, m, 7), shownMsg{err: errors.New("x")})
	_, cmd := press(settled(m), "a")
	runBatch(cmd)
	if got := focusCalls(t, log); len(got) != 2 {
		t.Fatalf("calls %q", got)
	}
}

func TestALaterRequestShowsThePaneAgainButKeepsTheSelection(t *testing.T) {
	m, log, _ := rexClient(t)
	m = arrive(t, m, 7, 8)
	m.selID = 8
	m.take.actedAt = time.Now().Add(-readFor - time.Second)
	m.take.shownAt, m.lastInput = m.take.actedAt, m.take.actedAt
	m = run(t, m, add(9, "a/b", "p"))
	if got := focusCalls(t, log); len(got) != 2 || m.selID != 8 || !m.quiet() || len(m.take.apps) != 1 {
		t.Fatalf("calls %q sel %d", got, m.selID)
	}
}

func TestAUserAlreadyInTheTUIIsNotMoved(t *testing.T) {
	m, log, sent := rexClient(t)
	m = step(m, tea.FocusMsg{})
	m, _ = press(settled(m), "2")
	m = run(t, m, add(7, "a/b", "p"))
	if m.take.active {
		t.Fatal("took the screen from someone using it")
	}
	m, _ = press(settled(m), "a")
	if len(sent()) != 0 {
		t.Fatal("left on another tab, so a decides nothing")
	}
	time.Sleep(100 * time.Millisecond)
	for _, c := range calls(t, log, 1) {
		if strings.HasPrefix(c, "agent ") {
			t.Fatalf("called %q", c)
		}
	}
}

func TestAStaleFocusStillSwitchesButNeverSendsAway(t *testing.T) {
	m, log, _ := rexClient(t)
	m = step(m, tea.FocusMsg{})
	m.lastInput = time.Now().Add(-time.Minute)
	m = run(t, m, add(7, "a/b", "p"))
	if got := focusCalls(t, log); len(got) != 1 {
		t.Fatalf("not switched: %q", got)
	}
	m = run(t, m, removeMsg{id: 7, by: "timeout"})
	m = run(t, m, flashMsg{})
	if got := focusCalls(t, log); len(got) != 1 || m.take.active {
		t.Fatalf("moved a user no focus-in says was moved: %q", got)
	}
}

func TestLeavingTheTUIEndsTheTakeover(t *testing.T) {
	m, log, _ := rexClient(t)
	m = arrive(t, m, 7)
	m = step(m, tea.BlurMsg{})
	m = step(m, tea.FocusMsg{})
	if !m.take.active || !m.take.leftAt.IsZero() {
		t.Fatal("a flicker ended it")
	}
	m = step(m, tea.BlurMsg{})
	m.take.leftAt = time.Now().Add(-time.Second)
	m = run(t, m, flashMsg{})
	m = run(t, m, removeMsg{id: 7, by: "web"})
	if got := focusCalls(t, log); len(got) != 1 || m.take.active {
		t.Fatalf("moved a user who had left: %q", got)
	}
	m = run(t, m, add(9, "a/b", "p"))
	if got := focusCalls(t, log); len(got) != 2 || !m.take.active {
		t.Fatalf("a later request must switch again: %q", got)
	}
}

func TestEscGoesBackWithoutDeciding(t *testing.T) {
	m, log, sent := rexClient(t)
	m = arrive(t, m, 7)
	m, cmd := press(m, "esc")
	runBatch(cmd)
	if got := focusCalls(t, log); len(got) != 2 || len(sent()) != 0 || len(m.reqs) != 1 {
		t.Fatalf("calls %q", got)
	}
}

func TestTextTypedIntoATakeoverNeverDecides(t *testing.T) {
	for _, text := range []string{"add a test", "deny all", "Always", "a", "q", "git g", "2ma", "* d"} {
		m, _, sent := rexClient(t)
		m = arrive(t, m, 7)
		var holds []tea.Cmd
		for _, c := range strings.Split(text+" ", "") {
			m.guardUntil, m.lastKey = time.Time{}, ""
			var cmd tea.Cmd
			if m, cmd = pressNow(m, c); m.holdKey != "" {
				holds = append(holds, cmd)
			}
		}
		m, _ = pressNow(m, "enter")
		for _, hold := range holds {
			next, _ := m.Update(hold())
			m = next.(model)
		}
		if len(sent()) != 0 || len(m.reqs) != 1 || m.tab != tabApprovals || m.editor != nil || m.quitting || m.prompting() || len(m.marks) > 0 {
			t.Fatalf("%q acted: %q tab %d", text, sent(), m.tab)
		}
	}
}

func TestAPasteOrCtrlCIntoATakeoverDoesNothing(t *testing.T) {
	m, _, sent := rexClient(t)
	m = arrive(t, m, 7)
	for _, msg := range []tea.KeyMsg{{Type: tea.KeyRunes, Runes: []rune("a"), Paste: true}, {Type: tea.KeyRunes, Runes: []rune("aa")}} {
		next, cmd := settled(m).Update(msg)
		if got := next.(model); got.holdKey != "" || cmd != nil || len(sent()) != 0 {
			t.Fatalf("%q was held", msg)
		}
	}
	m.opened = time.Now()
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if next.(model).quitting {
		t.Fatal("a ctrl+c meant for another pane quit the TUI")
	}
}

func TestTheGuardRestartsWhenTheSwitchLandsAndAfterEachDecision(t *testing.T) {
	for name, msg := range map[string]tea.Msg{"shown": shownMsg{apps: []string{"client:a"}}, "focus": tea.FocusMsg{}, "failed": shownMsg{err: errors.New("x")}} {
		m, _, _ := rexClient(t)
		m = step(arrive(t, m, 7), msg)
		if !m.quiet() || !m.guarded() {
			t.Fatalf("%s: keys count at once", name)
		}
	}
	m, _, sent := rexClient(t)
	m, _ = press(arrive(t, m, 7, 8), "d")
	if len(sent()) != 1 || !m.quiet() {
		t.Fatal("the next request can be decided by the same burst of keys")
	}
}

func TestAlwaysStaysTwoDeliberateKeys(t *testing.T) {
	m, _, sent := rexClient(t)
	m, _ = press(arrive(t, m, 7), "A")
	if m.armDecision != "always" || len(sent()) != 0 {
		t.Fatal("not armed")
	}
	m.armedAt = time.Now().Add(-time.Second)
	m, _ = press(m, "enter")
	if lines := sent(); len(lines) != 1 || !strings.Contains(lines[0], "always") {
		t.Fatalf("sent %q", lines)
	}
}

func TestATakeoverShowsTheNewRequestAndKeepsAnOpenEditor(t *testing.T) {
	m, _, _ := rexClient(t)
	m.tab, m.helpOn, m.confirmQuit = tabMode, true, true
	m.reqs, m.selID = []event{{RequestID: 3}}, 3
	m = arrive(t, m, 7)
	if m.tab != tabApprovals || m.helpOn || m.prompting() || m.selID != 7 {
		t.Fatalf("tab %d help %v sel %d", m.tab, m.helpOn, m.selID)
	}
	e, _, _ := rexClient(t)
	e.tab = tabGrants
	e.openCreate()
	if e = arrive(t, e, 7); e.editor == nil || e.tab != tabGrants {
		t.Fatal("threw away a half-written grant")
	}
}

func TestAReconnectDoesNotCountAsAnEmptyQueue(t *testing.T) {
	m, log, _ := rexClient(t)
	m = arrive(t, m, 7)
	m = step(m, connMsg{m.conn})
	if got := focusCalls(t, log); len(got) != 1 || !m.take.active {
		t.Fatalf("calls %q", got)
	}
}

func TestInsideRexNoOverlayOpensAndHerdrStillGetsOne(t *testing.T) {
	m, log, _ := rexClient(t)
	m = arrive(t, m, 7)
	if m.overlayUp || slices.ContainsFunc(calls(t, log, 1), func(c string) bool { return strings.HasPrefix(c, "plugin") }) {
		t.Fatal("opened an overlay in rex")
	}
	fakeOverlayHerdr(t)
	if m = step(newModel(), add(7, "a/b", "p")); !m.overlayUp || m.take.active {
		t.Fatal("herdr must keep its popup")
	}
}

// burst types keys with no pause, then lets any hold still standing fire.
func burst(t *testing.T, m model, keys ...string) model {
	t.Helper()
	var holds []tea.Cmd
	for _, k := range keys {
		seq := m.holdSeq
		next, cmd := m.Update(burstKey(k))
		m = next.(model)
		if m.holdSeq != seq && cmd != nil {
			holds = append(holds, cmd)
		}
	}
	for _, c := range holds {
		if msg, ok := c().(holdMsg); ok {
			m = step(m, msg)
		}
	}
	return m
}

func burstKey(k string) tea.KeyMsg {
	switch k {
	case "ctrl+c":
		return tea.KeyMsg{Type: tea.KeyCtrlC}
	case "ctrl+s":
		return tea.KeyMsg{Type: tea.KeyCtrlS}
	case " ":
		return tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}
	}
	return keyMsg(k)
}

func sentNow(sent func() []string) []string { time.Sleep(40 * time.Millisecond); return sent() }

func TestTextAfterEscNeverDecides(t *testing.T) {
	for _, k := range []string{"a", "d"} {
		m, _, sent := rexClient(t)
		m = arrive(t, m, 7)
		m = burst(t, m, "esc", k, "x", "y")
		if l := sentNow(sent); len(l) != 0 {
			t.Errorf("Esc %q burst decided at once: %q", k, l)
		}
	}
}

func TestEscWithNoFocusReportKeepsTheGuard(t *testing.T) {
	m, log, sent := rexClient(t)
	m = run(t, m, addMsg{RequestID: 7, Context: "a/b", Argv: []string{"ls"}, Root: true})
	m = settled(m)
	m = burst(t, m, "esc", "a", "x")
	if l := sentNow(sent); len(l) != 0 {
		t.Errorf("sent %q; calls %q", l, focusCalls(t, log))
	}
}

func TestTextTypedAsTheQueueEmptiesDoesNothing(t *testing.T) {
	m, _, _ := rexClient(t)
	m = arrive(t, m, 7)
	m = burst(t, m, "g", "i", "t")
	m = run(t, m, removeMsg{id: 7, by: "web"})
	m = burst(t, m, " ", "q")
	if m.quitting {
		t.Error("typing straddling the give-back quit the TUI")
	}
	m, _, sent := rexClient(t)
	m = arrive(t, m, 7)
	m = run(t, m, removeMsg{id: 7, by: "web"})
	m = burst(t, m, "r", "m", " ", "l", "o", "g")
	if l := sentNow(sent); len(l) != 0 {
		t.Errorf("'rm log' straddling the give-back sent %q", l)
	}
	m, _, sent = rexClient(t)
	m = arrive(t, m, 7)
	m = run(t, m, removeMsg{id: 7, by: "web"})
	m = burst(t, m, "m", "v", " ", "a", " ", "b", "enter")
	if l := sentNow(sent); len(l) != 0 {
		t.Errorf("'mv a b<Enter>' straddling the give-back sent %q", l)
	}
}

func TestTextAfterComingBackNeverDecides(t *testing.T) {
	m, _, sent := rexClient(t)
	m = arrive(t, m, 7)
	m = step(m, tea.BlurMsg{})
	m.take.leftAt = time.Now().Add(-800 * time.Millisecond)
	m = step(m, tickMsg(time.Now()))
	m = step(m, tea.FocusMsg{})
	m = burst(t, m, "a", "d", "d")
	if l := sentNow(sent); len(l) != 0 {
		t.Errorf("typed text after focus came back decided: %q", l)
	}
}

func TestADecisionKeyRightAfterAMoveIsIgnored(t *testing.T) {
	for _, seq := range [][]string{{"j", "j", "a"}, {"k", "d"}, {"down", "down", "a"}, {"j", "A"}} {
		m, _, sent := rexClient(t)
		m = arrive(t, m, 7)
		m = burst(t, m, seq...)
		if l := sentNow(sent); len(l) != 0 || m.armDecision != "" {
			t.Errorf("%v acted: %q arm %q", seq, l, m.armDecision)
		}
	}
}

func TestABurstAfterOneAcceptedKeyDoesNothing(t *testing.T) {
	m, _, sent := rexClient(t)
	m = arrive(t, m, 7)
	m = burst(t, m, "m")
	m = burst(t, m, "v", " ", "a", " ", "b", "enter")
	if l := sentNow(sent); len(l) != 0 {
		t.Errorf("m, pause, 'v a b<Enter>' sent %q", l)
	}
	m, _, sent = rexClient(t)
	m = arrive(t, m, 7)
	m = burst(t, m, "m")
	m = burst(t, m, "v", " ", "l", "o", "g")
	if l := sentNow(sent); len(l) != 0 {
		t.Errorf("m, pause, 'v log' sent %q", l)
	}
}

func TestABurstNeitherSubmitsNorClosesAnEditor(t *testing.T) {
	m, _, _ := rexClient(t)
	m.tab = tabGrants
	m.openCreate()
	m = arrive(t, m, 7)
	m = burst(t, m, "esc", ":", "w", "q", "enter")
	if m.quitting {
		t.Error("<Esc>:wq<Enter> quit the TUI")
	}
	m, _, sent := rexClient(t)
	m.tab = tabGrants
	m.openCreate()
	for !m.editor.onSubmit() {
		m.editor.inputs[m.editor.fields[m.editor.focus]].SetValue("15m")
		m.editor.focusNext(1)
	}
	m = arrive(t, m, 7)
	m = burst(t, m, "l", "s", "enter")
	if l := sentNow(sent); len(l) != 0 {
		t.Errorf("'ls<Enter>' submitted the editor: %q", l)
	}
}

func TestARequestRightAfterLeavingStillSwitches(t *testing.T) {
	m, log, _ := rexClient(t)
	m = arrive(t, m, 7)
	m = step(m, tea.BlurMsg{})
	m = run(t, m, add(8, "a/b", "p"))
	m.take.leftAt = time.Now().Add(-time.Second)
	m = run(t, m, tickMsg(time.Now()))
	if got := focusCalls(t, log); len(got) != 2 {
		t.Errorf("request 8 never shown: %q active %v", got, m.take.active)
	}
}

func TestAnotherSwitchSelectsItsOwnRequest(t *testing.T) {
	m, log, _ := rexClient(t)
	lines := captureTakeLog(t)
	m = run(t, m, add(7, "a/b", "p")) // no focus report
	m.tab = tabMode                   // or wherever the user went
	m.take.shownAt = time.Now().Add(-10 * time.Minute)
	m = run(t, m, add(8, "a/b", "p"))
	if m.selID != 8 || m.tab != tabApprovals {
		t.Errorf("re-shown with sel %d tab %d: %q", m.selID, m.tab, focusCalls(t, log))
	}
	if got := lines(); len(got) != 2 || got[1] != "request 8: switched 1 app" {
		t.Errorf("log %q", got)
	}
}

func TestAUserWhoWasHereIsNotSentAwayByAFlicker(t *testing.T) {
	m, log, _ := rexClient(t)
	m = step(m, tea.FocusMsg{})
	m.lastInput = time.Now().Add(-15 * time.Second)
	m = run(t, m, add(7, "a/b", "p"))
	m = step(m, tea.BlurMsg{})
	m = step(m, tea.FocusMsg{})
	m = run(t, m, removeMsg{id: 7, by: "web"})
	if got := focusCalls(t, log); len(got) != 1 {
		t.Errorf("user who was here all along was sent away: %q", got)
	}
}

func TestAReconnectDoesNotSwitchAgainForTheSameRequest(t *testing.T) {
	m, log, _ := rexClient(t)
	m = arrive(t, m, 7)
	m, cmd := press(m, "esc")
	runBatch(cmd)
	before := len(focusCalls(t, log))
	m = step(m, connMsg{m.conn})
	reader = nil
	m = run(t, m, add(7, "a/b", "p"))
	if got := focusCalls(t, log); len(got) != before {
		t.Errorf("same request took the screen again after a reconnect: %q", got)
	}
}

func TestTextWithNoFocusReportDoesNotQuit(t *testing.T) {
	m, _, _ := rexClient(t)
	m = run(t, m, add(7, "a/b", "p"))
	m = run(t, m, removeMsg{id: 7, by: "web"})
	m = step(m, tickMsg(time.Now()))
	m = burst(t, m, "q", "u", "i", "t")
	if m.quitting {
		t.Error("text typed for another pane quit the TUI")
	}
}

func TestALoneCtrlCAsksFirst(t *testing.T) {
	m, _, _ := rexClient(t)
	m = arrive(t, m, 7)
	m = burst(t, m, "ctrl+c")
	if m.quitting {
		t.Error("ctrl+c meant for another pane quit the TUI with a request pending, no confirm")
	}
}

func TestEscWhileTheSwitchIsStillRunningGoesBackOnceItLands(t *testing.T) {
	m, log, sent := rexClient(t)
	next, _ := m.Update(addMsg{RequestID: 7, Context: "a/b", Argv: []string{"ls"}})
	m = settled(step(next.(model), tea.FocusMsg{}))
	m, _ = press(m, "esc")
	if !m.take.wantBack {
		t.Fatal("esc was lost")
	}
	m = run(t, m, shownMsg{apps: []string{"client:a"}})
	got := calls(t, log, 2)
	if !slices.Contains(got, "agent back --client client:a") || len(sentNow(sent)) != 0 {
		t.Fatalf("calls %q", got)
	}
}

func TestAFailedBackKeepsTheGuard(t *testing.T) {
	m, _, sent := rexClient(t)
	fakeRex(t, `case "$1 $2" in "agent focus") echo '{"result":{"apps":["client:a"]}}';; "agent back") exit 1;; esac`)
	m.herdr = newHerdr()
	m, cmd := press(arrive(t, m, 7, 8), "esc")
	runBatch(cmd)
	m = burst(t, settled(m), "d", "d")
	if l := sentNow(sent); len(l) != 0 {
		t.Fatalf("sent %q", l)
	}
}

func TestTypedTextIsNotAttendance(t *testing.T) {
	m, log, _ := rexClient(t)
	m = step(m, tea.FocusMsg{})
	m = run(t, m, add(7, "a/b", "p"))
	m = burst(t, settled(m), "g", "i", "t")
	m = run(t, m, removeMsg{id: 7, by: "timeout"})
	m.take = takeover{}
	run(t, m, add(8, "a/b", "p"))
	if got := focusCalls(t, log); len(got) != 2 {
		t.Fatalf("calls %q", got)
	}
}

func TestComingBackAfterTheGraceDoesNotCountAsStaying(t *testing.T) {
	m, _, _ := rexClient(t)
	m = step(arrive(t, m, 7), tea.BlurMsg{})
	m.take.leftAt = time.Now().Add(-1400 * time.Millisecond)
	if m = step(m, tea.FocusMsg{}); m.take.active {
		t.Fatal("1.4s away counted as never leaving")
	}
}

func TestFocusReportsMergedWithOtherInputAreRestored(t *testing.T) {
	if _, ok := focusReport(unknownCSI('I')).(tea.FocusMsg); !ok {
		t.Fatal("focus-in lost")
	}
	if _, ok := focusReport(unknownCSI('O')).(tea.BlurMsg); !ok {
		t.Fatal("focus-out lost")
	}
	if _, ok := focusReport(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?CSI[73]?")}).(tea.KeyMsg); !ok {
		t.Fatal("typed text must stay a key")
	}
}

type unknownCSI byte

func (u unknownCSI) String() string { return fmt.Sprintf("?CSI[%d]?", byte(u)) }

func TestTheEditorTakesFastTyping(t *testing.T) {
	m, _, _ := rexClient(t)
	m.tab = tabGrants
	m.openCreate()
	m = settled(m)
	f := m.editor.fields[m.editor.focus]
	before := m.editor.inputs[f].Value()
	for _, r := range []string{"ab", "c", "d"} {
		m = step(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(r)})
	}
	if got := m.editor.inputs[f].Value(); got == before || !strings.Contains(got, "abcd") {
		t.Fatalf("field %q", got)
	}
}

func TestAnyKeyInTheQuietSecondOrDuringAHoldIsDropped(t *testing.T) {
	m, _, sent := rexClient(t)
	m = arrive(t, m, 7)
	m.opened, m.keyAt = time.Now().Add(-900*time.Millisecond), time.Time{}
	before := m.opened
	if m, _ = pressNow(m, "a"); m.holdKey != "" || !m.opened.After(before) {
		t.Fatal("a key in the quiet second was held")
	}
	m, hold := pressNow(settled(m), "a")
	if m.holdKey != "a" {
		t.Fatal("not held")
	}
	m, _ = pressNow(m, "b")
	if m = step(m, hold()); len(sentNow(sent)) != 0 {
		t.Fatal("a held key survived another key")
	}
	m, hold = pressNow(settled(m), "a")
	m = step(step(m, tea.BlurMsg{}), hold())
	if len(sentNow(sent)) != 0 {
		t.Fatal("a held key survived losing focus")
	}
	m = run(t, m, add(8, "a/b", "p"))
	m.selID = 7
	m, hold = pressNow(settled(step(m, tea.FocusMsg{})), "a")
	m.selID = 8
	if step(m, hold()); len(sentNow(sent)) != 0 {
		t.Fatal("a held key moved to another request")
	}
}

func TestGainingFocusQuietsTheKeysWithNoTakeover(t *testing.T) {
	m, _, _ := rexClient(t)
	m = step(settled(m), tea.FocusMsg{})
	if m.take.active || !m.quiet() || !m.guarded() {
		t.Fatal("keys count as soon as the pane gains focus")
	}
}

func TestLeavingDuringTheSwitchIsNotSentBack(t *testing.T) {
	m, log, _ := rexClient(t)
	next, _ := m.Update(add(7, "a/b", "p"))
	m = step(step(next.(model), tea.FocusMsg{}), tea.BlurMsg{})
	m = run(t, m, shownMsg{apps: []string{"client:a"}})
	run(t, m, removeMsg{id: 7, by: "web"})
	time.Sleep(150 * time.Millisecond)
	for _, c := range calls(t, log, 1) {
		if strings.HasPrefix(c, "agent back") {
			t.Fatal("moved a user who had left")
		}
	}
}

func TestAnOpenEditorKeepsTheScreen(t *testing.T) {
	m, log, _ := rexClient(t)
	m.tab = tabGrants
	m.openCreate()
	m = run(t, arrive(t, m, 7), removeMsg{id: 7, by: "web"})
	if got := focusCalls(t, log); len(got) != 1 || !m.take.active {
		t.Fatalf("left a half-written grant: %q", got)
	}
}

func TestFocusReportsAreAskedForInRexOnly(t *testing.T) {
	if len(programOptions(false)) != 1 {
		t.Fatal("outside rex")
	}
	fakeRex(t, "")
	if len(programOptions(false)) != 2 {
		t.Fatal("inside rex")
	}
}

func captureTakeLog(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var lines []string
	old := takeLog
	takeLog = func(s string) { mu.Lock(); defer mu.Unlock(); lines = append(lines, s) }
	t.Cleanup(func() { takeLog = old })
	return func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(lines) }
}

// rex can report focus-out while the user is still here, and no focus-in after it.
func TestADecisionAfterAStrayFocusOutStillGoesBack(t *testing.T) {
	for _, key := range []string{"a", "d"} {
		m, log, sent := rexClient(t)
		lines := captureTakeLog(t)
		m = step(arrive(t, m, 7), tea.BlurMsg{})
		m.take.leftAt = time.Now().Add(-5 * time.Second)
		m = settled(run(t, m, tickMsg(time.Now())))
		m, cmd := press(m, key)
		runBatch(cmd)
		if got := focusCalls(t, log); len(got) != 2 || got[1] != "agent back --client client:a" || len(sent()) != 1 {
			t.Errorf("%s: calls %q", key, got)
		}
		if !strings.Contains(strings.Join(lines(), "\n"), "ago ignored, a key was taken") {
			t.Errorf("%s: log %q", key, lines())
		}
	}
}

func TestEverySkippedReturnSaysWhy(t *testing.T) {
	remote := removeMsg{id: 7, by: "timeout"}
	for want, do := range map[string]func(model) model{
		"no key here since the switch": func(m model) model { return run(t, m, remote) },
		"last key 11s ago": func(m model) model {
			m.take.actedAt = time.Now().Add(-11 * time.Second)
			return run(t, m, remote)
		},
		"you were already here": func(m model) model {
			m.take.wasHere, m.take.actedAt = true, time.Now()
			return run(t, m, remote)
		},
		"focus-out 2s ago, no key since": func(m model) model {
			m = step(m, tea.BlurMsg{})
			m.take.leftAt = time.Now().Add(-2 * time.Second)
			return run(t, m, remote)
		},
		"left for 2s and came back": func(m model) model {
			m = step(m, tea.BlurMsg{})
			m.take.leftAt = time.Now().Add(-2 * time.Second)
			return run(t, m, tea.FocusMsg{})
		},
		"decided elsewhere after a focus-out": func(m model) model {
			m = step(m, tea.BlurMsg{})
			m.take.leftAt = time.Time{}
			return run(t, m, removeMsg{id: 7, by: "pane"})
		},
		"no app switched": func(m model) model {
			m.take.apps, m.take.actedAt = nil, time.Now()
			return run(t, m, remote)
		},
	} {
		m, log, _ := rexClient(t)
		lines := captureTakeLog(t)
		m = do(arrive(t, m, 7))
		if got := focusCalls(t, log); len(got) != 1 || m.take.active {
			t.Errorf("%s: moved %q active %v", want, got, m.take.active)
		}
		skips := slices.DeleteFunc(lines(), func(s string) bool { return !strings.Contains(s, "no return") })
		if len(skips) != 1 || skips[0] != "request 7: no return: "+want {
			t.Errorf("want %q, log %q", want, lines())
		}
	}
}

func TestAReturnIsLogged(t *testing.T) {
	for app, want := range map[string]string{
		fakeApps: "request 7: returned",
		`case "$1 $2" in "agent focus") echo '{"result":{"apps":["client:a"]}}';; "agent back") exit 1;; esac`: "request 7: return failed: exit status 1",
	} {
		m, _, _ := rexClient(t)
		log := fakeRex(t, app)
		lines := captureTakeLog(t)
		m.herdr.bin = newModel().herdr.bin
		m, cmd := press(arrive(t, m, 7), "a")
		runBatch(cmd)
		focusCalls(t, log)
		if got := lines(); len(got) < 2 || got[0] != "request 7: switched 1 app" || got[len(got)-1] != want {
			t.Errorf("want %q, log %q", want, got)
		}
	}
}

// The app and the web send "pane": the broker's approval socket, which the TUI
// also uses. The TUI drops its own decisions before that arrives.
func TestADecisionInTheAppSendsTheMacBack(t *testing.T) {
	m, log, _ := rexClient(t)
	lines := captureTakeLog(t)
	m = run(t, arrive(t, m, 7, 8), removeMsg{id: 7, by: "pane"})
	if got := focusCalls(t, log); len(got) != 1 || !m.take.active {
		t.Fatalf("went back with 8 waiting: %q", got)
	}
	m = run(t, m, removeMsg{id: 8, by: "pane"})
	if got := focusCalls(t, log); len(got) != 2 || got[1] != "agent back --client client:a" || m.take.active {
		t.Fatalf("calls %q", got)
	}
	if got := lines(); !slices.Contains(got, "request 7: decided in the app or on the web") {
		t.Errorf("log %q", got)
	}
}

func TestADecisionElsewhereDoesNotMoveAUserWhoWasHereOrLeft(t *testing.T) {
	for name, do := range map[string]func(model) model{
		"was here": func(m model) model {
			m = step(m, tea.FocusMsg{})
			m.lastInput = time.Now().Add(-15 * time.Second)
			return run(t, m, add(7, "a/b", "p"))
		},
		"left and came back": func(m model) model {
			m = step(arrive(t, m, 7), tea.BlurMsg{})
			m.take.leftAt = time.Now().Add(-2 * time.Second)
			return step(m, tea.FocusMsg{})
		},
		"expired": func(m model) model { return arrive(t, m, 7) },
	} {
		m, log, _ := rexClient(t)
		by := "pane"
		if name == "expired" {
			by = "timeout"
		}
		m = run(t, do(m), removeMsg{id: 7, by: by})
		if got := focusCalls(t, log); len(got) > 1 || m.take.active {
			t.Errorf("%s: calls %q active %v", name, got, m.take.active)
		}
	}
}

func TestAFocusInAfterAStrayFocusOutStillLetsTheAppDecisionGoBack(t *testing.T) {
	m, log, _ := rexClient(t)
	m = step(step(arrive(t, m, 7), tea.BlurMsg{}), tea.FocusMsg{})
	m = run(t, m, removeMsg{id: 7, by: "pane"})
	if got := focusCalls(t, log); len(got) != 2 {
		t.Fatalf("calls %q", got)
	}
}

func TestAKeyAfterAFocusOutLetsALaterAppDecisionGoBack(t *testing.T) {
	m, log, _ := rexClient(t)
	m = step(arrive(t, m, 7, 8), tea.BlurMsg{})
	m, cmd := press(m, "a")
	runBatch(cmd)
	m.take.actedAt = time.Now().Add(-time.Minute)
	m = run(t, m, removeMsg{id: 8, by: "pane"})
	if got := focusCalls(t, log); len(got) != 2 {
		t.Fatalf("calls %q", got)
	}
}
