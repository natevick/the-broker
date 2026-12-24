package main

import (
	"bufio"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func fakeOverlayHerdr(t *testing.T) (log, busy string) {
	t.Helper()
	busy = filepath.Join(t.TempDir(), "busy")
	body := `case "$*" in
*"--placement overlay"*) exit 0;;
"plugin pane open"*) [ -e ` + busy + ` ] && { echo ui_busy >&2; exit 1; };;
esac
exit 0`
	return fakeHerdr(t, body), busy
}

func opens(log string) []string {
	var out []string
	b, _ := os.ReadFile(log)
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "plugin pane open") {
			out = append(out, l)
		}
	}
	return out
}

func waitOpens(t *testing.T, log string, n int) []string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if got := opens(log); len(got) >= n {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("want %d overlay opens, got %q", n, opens(log))
	return nil
}

func popupStarts(t *testing.T, open string) (exit func()) {
	t.Helper()
	path := strings.FieldsFunc(strings.SplitN(open, liveEnv+"=", 2)[1], func(r rune) bool { return r == ' ' || r == '|' })[0]
	t.Setenv(liveEnv, path)
	liveLock = nil
	t.Cleanup(func() { liveLock = nil })
	holdLiveLock()
	if liveLock == nil {
		t.Fatal("popup process could not take the liveness lock")
	}
	return func() { liveLock.Close() }
}

func waitClosed(t *testing.T, msgs chan tea.Msg) tea.Msg {
	t.Helper()
	deadline := time.After(4 * time.Second)
	for {
		select {
		case msg := <-msgs:
			if _, ok := msg.(overlayClosedMsg); ok {
				return msg
			}
		case <-deadline:
			t.Fatal("watcher did not notice the popup closing")
			return nil
		}
	}
}

func runBatch(cmd tea.Cmd) (msgs chan tea.Msg, n int) {
	msgs = make(chan tea.Msg, 8)
	if cmd == nil {
		return msgs, 0
	}
	b, ok := cmd().(tea.BatchMsg)
	if !ok {
		return msgs, 0
	}
	for _, c := range b {
		if c != nil {
			n++
			go func() { msgs <- c() }()
		}
	}
	return msgs, n
}

func TestPopupOpensOnFirstAddOnlyWhileNoneIsOpen(t *testing.T) {
	log, _ := fakeOverlayHerdr(t)
	m := newModel()
	m.sock = "/tmp/approve-test.sock"

	next, cmd := m.Update(add(1, "natevick/the-broker", "gh"))
	m = next.(model)
	msgs, _ := runBatch(cmd)
	got := waitOpens(t, log, 1)[0]
	for _, want := range []string{"--plugin agent.broker-approve", "--entrypoint overlay", "BROKER_APPROVE_SOCKET=/tmp/approve-test.sock", "BROKER_APPROVE_BIN=", liveEnv + "="} {
		if !strings.Contains(got, want) {
			t.Fatalf("open argv missing %q: %s", want, got)
		}
	}
	if strings.Contains(got, "--placement") {
		t.Fatalf("first attempt must use the manifest placement: %s", got)
	}
	exit := popupStarts(t, got)

	_, cmd = m.Update(add(2, "globex/admin", "ops"))
	_, again := runBatch(cmd)
	time.Sleep(100 * time.Millisecond)
	if again != 0 || len(opens(log)) != 1 {
		t.Fatalf("second popup opened while one is open: %q", opens(log))
	}

	liveLock.WriteString("1\n2\n")
	exit()
	m = step(m, waitClosed(t, msgs))
	_, cmd = m.Update(add(3, "a/b", "p"))
	runBatch(cmd)
	waitOpens(t, log, 2)
}

func TestPopupBusyFallsBackToOverlayPlacement(t *testing.T) {
	log, busy := fakeOverlayHerdr(t)
	os.WriteFile(busy, nil, 0o644)
	_, cmd := newModel().Update(add(1, "a/b", "p"))
	msgs, _ := runBatch(cmd)
	got := waitOpens(t, log, 2)
	if strings.Contains(got[0], "--placement") || !strings.Contains(got[1], "--placement overlay") {
		t.Fatalf("want manifest placement then overlay override, got %q", got)
	}
	popupStarts(t, got[1])()
	waitClosed(t, msgs)
}

func TestPopupNeverStartingOrSlowToStart(t *testing.T) {
	log, _ := fakeOverlayHerdr(t)
	quick := newModel()
	quick.herdr.startWait = 300 * time.Millisecond
	_, cmd := quick.Update(add(1, "a/b", "p"))
	msgs, _ := runBatch(cmd)
	waitOpens(t, log, 1)
	waitClosed(t, msgs)

	_, cmd = newModel().Update(add(2, "a/b", "p"))
	msgs, _ = runBatch(cmd)
	open := waitOpens(t, log, 2)[1]
	time.Sleep(600 * time.Millisecond)
	exit := popupStarts(t, open)
	select {
	case msg := <-msgs:
		if _, ok := msg.(overlayClosedMsg); ok {
			t.Fatal("watcher gave up on a popup that started late and is still running")
		}
	case <-time.After(600 * time.Millisecond):
	}
	exit()
	waitClosed(t, msgs)
}

func TestPopupAndOverlayBothRefusedNotesFailure(t *testing.T) {
	fakeHerdr(t, "exit 1")
	h := newHerdr()
	h.present("/bin/true", "/tmp/s")
	if !h.takeFailure() {
		t.Fatal("a request left without any surface must be reported")
	}
}

func TestOverlayMakesNoHerdrCallsWhenEnvUnset(t *testing.T) {
	for _, unset := range []string{"HERDR_ENV", "HERDR_PANE_ID", "HERDR_BIN_PATH"} {
		log, _ := fakeOverlayHerdr(t)
		t.Setenv(unset, "")
		next, cmd := newModel().Update(add(1, "a/b", "p"))
		_, n := runBatch(cmd)
		if next.(model).overlayUp || n != 0 {
			t.Fatalf("%s unset: overlay attempted", unset)
		}
		time.Sleep(100 * time.Millisecond)
		if b, _ := os.ReadFile(log); len(b) != 0 {
			t.Fatalf("%s unset: %q", unset, b)
		}
	}
}

func overlayClient(t *testing.T) (model, func() []string) {
	t.Helper()
	srv, cli := net.Pipe()
	var mu sync.Mutex
	var lines []string
	go func() {
		sc := bufio.NewScanner(srv)
		for sc.Scan() {
			mu.Lock()
			lines = append(lines, sc.Text())
			mu.Unlock()
		}
	}()
	t.Cleanup(func() { cli.Close(); srv.Close() })
	m := newModel()
	m.herdr = nil
	m.overlay, m.conn, m.opened = true, cli, time.Now().Add(-5*time.Second)
	return m, func() []string {
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), lines...)
	}
}

func press(m model, k string) (model, tea.Cmd) {
	m.guardUntil, m.lastKey, m.keyAt = time.Time{}, "", time.Time{}
	m, cmd := pressNow(m, k)
	if m.holdKey == "" {
		return m, cmd
	}
	next, cmd := m.Update(cmd())
	return next.(model), cmd
}

func pressNow(m model, k string) (model, tea.Cmd) {
	next, cmd := m.Update(keyMsg(k))
	return next.(model), cmd
}

func keyMsg(k string) tea.KeyMsg {
	switch k {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	case "shift+tab":
		return tea.KeyMsg{Type: tea.KeyShiftTab}
	case "backspace":
		return tea.KeyMsg{Type: tea.KeyBackspace}
	case "up":
		return tea.KeyMsg{Type: tea.KeyUp}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "home":
		return tea.KeyMsg{Type: tea.KeyHome}
	case "end":
		return tea.KeyMsg{Type: tea.KeyEnd}
	default:
		return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
	}
}

func quits(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}

func TestOverlayIgnoresAllInputDuringGuard(t *testing.T) {
	m, sent := overlayClient(t)
	m = step(m, add(1, "a/b", "p"))
	m.opened = time.Now()
	for _, k := range []string{"a", "d", "A"} {
		m, _ = press(m, k)
	}
	if len(sent()) != 0 || len(m.reqs) != 1 || m.armDecision != "" || m.armID != 0 {
		t.Fatalf("input acted on during guard: %q", sent())
	}
}

func TestOverlayAAndDDecideInOneKeyAfterGuard(t *testing.T) {
	for key, want := range map[string]string{"a": "approve", "d": "deny"} {
		m, sent := overlayClient(t)
		m = step(m, add(7, "a/b", "p"))
		_, cmd := press(m, key)
		got := sent()
		if len(got) != 1 || !strings.Contains(got[0], `"id":7`) || !strings.Contains(got[0], `"decision":"`+want+`"`) {
			t.Fatalf("%s: want one %s for #7, got %q", key, want, got)
		}
		if !quits(cmd) {
			t.Fatalf("%s: overlay should quit once the queue is empty", key)
		}
	}
}

func TestOverlayRetiredKeysFlashAndGrantPointsToTheMainWindow(t *testing.T) {
	for key, want := range map[string]string{"y": retiredKeysNote, "n": retiredKeysNote, "g": "grant from the main window"} {
		m, sent := overlayClient(t)
		m = step(m, add(7, "a/b", "p"))
		m, _ = press(m, key)
		if len(sent()) != 0 || len(m.reqs) != 1 || m.flash != want || !strings.Contains(m.overlayView(), want) {
			t.Fatalf("%s: lines %q flash %q", key, sent(), m.flash)
		}
	}
}

func TestOverlayAlwaysNeedsArmThenEnterAfterConfirmGap(t *testing.T) {
	m, sent := overlayClient(t)
	m = step(m, addMsg{RequestID: 7, Context: "a/b", Action: "ls", AllowAlwaysRule: "ls **"})

	m, _ = press(m, "A")
	if len(sent()) != 0 || m.armDecision != "always" {
		t.Fatalf("bare A decided or did not arm: %q", sent())
	}
	m, _ = press(m, "enter")
	if len(sent()) != 0 || m.armDecision != "always" {
		t.Fatalf("enter inside the confirm gap decided or dropped the prompt: %q", sent())
	}
	m.armedAt = time.Now().Add(-time.Second)
	for _, k := range []string{"a", "d", "x", "j"} {
		stray, _ := press(m, k)
		stray, _ = press(stray, "enter")
		if len(sent()) != 0 || stray.armDecision != "" {
			t.Fatalf("%s then Enter acted on the prompt: %q", k, sent())
		}
	}
	_, cmd := press(m, "enter")
	got := sent()
	if len(got) != 1 || !strings.Contains(got[0], `"id":7`) || !strings.Contains(got[0], `"decision":"always"`) {
		t.Fatalf("want one always for #7, got %q", got)
	}
	if !quits(cmd) {
		t.Fatal("overlay should quit once the queue is empty")
	}
}

func TestOverlayRefusedAlwaysOnlyFlashesTheNote(t *testing.T) {
	m, sent := overlayClient(t)
	m = step(m, addMsg{RequestID: 7, Context: "a/b", Action: "npm publish", Credentials: []string{"T"}, AllowAlwaysNote: "Allow Always isn't available for a credentialed command"})
	m, _ = press(m, "A")
	if m.armDecision != "" || len(sent()) != 0 || !strings.Contains(m.flash, "isn't available for a credentialed command") {
		t.Fatalf("arm %q lines %q flash %q", m.armDecision, sent(), m.flash)
	}
	m.armID, m.armDecision, m.armedAt = 7, "always", time.Now().Add(-time.Second)
	m, _ = press(m, "enter")
	if len(sent()) != 0 {
		t.Fatalf("a refused Always fell through: %q", sent())
	}
}

func TestOverlayArmedAlwaysDoesNotTransferToAnotherRequest(t *testing.T) {
	m, sent := overlayClient(t)
	m = step(m, addMsg{RequestID: 1, Context: "a/b", AllowAlwaysRule: "x **"})
	m = step(m, addMsg{RequestID: 2, Context: "c/d", AllowAlwaysRule: "y **"})
	m, _ = press(m, "A")
	m.armedAt = time.Now().Add(-time.Second)
	m = step(m, removeMsg{id: 1, by: "web"})
	m.opened = time.Now().Add(-5 * time.Second)
	m, cmd := press(m, "enter")
	if len(sent()) != 0 || m.armDecision != "" || quits(cmd) {
		t.Fatalf("always leaked onto #2: %q", sent())
	}
}

func TestOverlayGuardRearmsWhenTheSelectedRequestChanges(t *testing.T) {
	for name, change := range map[string]func(model) model{
		"decision": func(m model) model { m, _ = press(m, "a"); return m },
		"web":      func(m model) model { return step(m, removeMsg{id: 1, by: "web"}) },
		"expiry": func(m model) model {
			m.reqs[0].ExpiresAt = time.Now().UnixMilli() - 1
			return step(m, tickMsg(time.Now()))
		},
	} {
		m, sent := overlayClient(t)
		m = step(m, add(1, "a/b", "p"))
		m = step(m, add(2, "c/d", "q"))
		m = change(m)
		before := len(sent())
		press(m, "a")
		if got := len(sent()); got != before {
			t.Fatalf("%s: key right after the card changed decided #2", name)
		}
	}
}

func TestOverlayCommandTooLongToShowCannotBeApprovedButCanBeDenied(t *testing.T) {
	m, sent := overlayClient(t)
	m.h = 14
	m = step(m, addMsg{RequestID: 1, Context: "a/b", Action: "HEADWORD " + strings.Repeat("filler ", 150) + "TAILWORD"})
	view := m.overlayView()
	if !strings.Contains(view, "HEADWORD") || strings.Contains(view, "TAILWORD") || lipgloss.Height(view) > m.h {
		t.Fatalf("clipped card must show the head of the command within %d rows:\n%s", m.h, view)
	}
	for _, k := range []string{"a", "A", "enter"} {
		m, _ = press(m, k)
	}
	if len(sent()) != 0 || m.armDecision != "" {
		t.Fatalf("unseen command decided or armed: %q", sent())
	}
	m.opened = time.Now().Add(-time.Minute)
	press(m, "d")
	if got := sent(); len(got) != 1 || !strings.Contains(got[0], `"decision":"deny"`) {
		t.Fatalf("d should still deny: %q", got)
	}
}

func TestOverlayEscCancelsArmThenDismisses(t *testing.T) {
	m, sent := overlayClient(t)
	m = step(m, addMsg{RequestID: 1, Context: "a/b", AllowAlwaysRule: "x **"})
	m, _ = press(m, "A")
	m.armedAt = time.Now().Add(-time.Second)
	m, cmd := press(m, "esc")
	if quits(cmd) || m.armDecision != "" {
		t.Fatal("esc should cancel the prompt first")
	}
	m, _ = press(m, "enter")
	if len(sent()) != 0 {
		t.Fatalf("cancelled arm still decided: %q", sent())
	}
	m.opened = time.Now().Add(-time.Minute)
	_, cmd = press(m, "esc")
	if !quits(cmd) || len(sent()) != 0 {
		t.Fatal("esc should dismiss without deciding")
	}
}

func TestOverlayClosesWhenAnsweredElsewhereOrNothingArrives(t *testing.T) {
	m, _ := overlayClient(t)
	m = step(m, add(1, "a/b", "p"))
	next, cmd := m.Update(removeMsg{id: 1, by: "web"})
	if !quits(cmd) || len(next.(model).reqs) != 0 {
		t.Fatal("remove by web should close the overlay")
	}

	idle, _ := overlayClient(t)
	if _, cmd := idle.Update(tickMsg(time.Now())); !quits(cmd) {
		t.Fatal("overlay with nothing pending should exit")
	}
	idle.opened = time.Now()
	if _, cmd := idle.Update(tickMsg(time.Now())); quits(cmd) {
		t.Fatal("overlay must wait for the replay before giving up")
	}
}

func TestAlwaysSentence(t *testing.T) {
	rule := &event{AllowAlwaysRule: "git status **"}
	if got := alwaysSentence(rule); got != "Allow Always installed: git status **" {
		t.Fatalf("installed: %q", got)
	}
	if got := alwaysInstallsText(rule.AllowAlwaysRule); got != "Allow Always installs: git status **" {
		t.Fatalf("installs: %q", got)
	}
	note := &event{AllowAlwaysNote: "Allow Always isn't available for bash; approve once or create a grant"}
	if got := alwaysRefusal(note); got != "Always refused: Allow Always isn't available for bash; approve once or create a grant" || alwaysOffered(note) {
		t.Fatalf("refused: %q", got)
	}
	root := &event{Root: true, AllowAlwaysRule: "git status **"}
	if got := alwaysRefusal(root); got != "Always is not available for root requests" || alwaysOffered(root) {
		t.Fatalf("root: %q", got)
	}
	if !alwaysOffered(rule) {
		t.Fatal("a rule with no note is offered")
	}
	dirty := &event{AllowAlwaysRule: "git status **\u202e\u009b\n"}
	if got := alwaysSentence(dirty); got != "Allow Always installed: git status **" {
		t.Fatalf("rule cleaned: %q", got)
	}
	long := strings.Repeat("x", 80)
	if got := clipAlwaysText(long); got != strings.Repeat("x", 57)+"..." {
		t.Fatalf("clip: %q", got)
	}
	longRule := "gh workflow list " + strings.Repeat("x", 37) + " **"
	if got := clipAlwaysText(longRule); got != longRule {
		t.Fatalf("a rule that fits the overlay line is not cut: %q", got)
	}

	m, _ := overlayClient(t)
	m.w, m.h = 100, 40
	m = step(m, addMsg{RequestID: 7, Context: "a/b", Action: "git status", AllowAlwaysRule: "git status **"})
	m.armDecision = "always"
	m.armID = 7
	view := m.overlayView()
	if !strings.Contains(view, "Allow Always installs: git status **") {
		t.Fatalf("overlay missing the rule:\n%s", view)
	}
	if !strings.Contains(m.vp.View(), "Allow Always installs: git status **") {
		t.Fatalf("detail missing the rule:\n%s", m.vp.View())
	}
	logged := m
	logged.decide("always")
	if got := strings.Join(logged.log, "\n"); !strings.Contains(got, "Allow Always installed: git status **") {
		t.Fatalf("decision log: %q", got)
	}
}

func TestOverlayCardShowsCredsAwsReasonAndRoot(t *testing.T) {
	m, _ := overlayClient(t)
	m.w, m.h = 100, 40
	role := strings.Repeat("P", 80) + "TAIL_ROLE_UNIQUE"
	m = step(m, addMsg{
		RequestID: 7, Context: "a/b", Action: "aws s3 ls", Argv: []string{"aws", "s3", "ls"},
		Credentials: []string{"GH_TOKEN", "NPM_TOKEN"}, Reason: "list buckets for the release",
		AWS: &awsID{Profile: "demo-admin", AccountID: "210987654321", RoleName: role},
	})
	view := m.overlayView()
	for _, want := range []string{"Creds", "GH_TOKEN, NPM_TOKEN", "AWS", "210987654321", "Reason", "list buckets for the release", "aws s3 ls"} {
		if !strings.Contains(view, want) {
			t.Fatalf("overlay missing %q:\n%s", want, view)
		}
	}
	if flat := strings.Join(strings.Fields(boxToSpace(view)), ""); !strings.Contains(flat, role) || strings.Contains(view, "…") {
		t.Fatalf("role was clipped instead of wrapped:\n%s", view)
	}
	if strings.Contains(view, "ROOT") {
		t.Fatalf("non-root request shows ROOT:\n%s", view)
	}

	m = step(m, addMsg{RequestID: 8, Context: "a/b", Action: "systemctl restart x", Root: true})
	m, _ = press(m, "j")
	withColor(t)
	view = m.overlayView()
	if !strings.Contains(view, rootBadge()) || !strings.Contains(view, "Creds") {
		t.Fatalf("root card:\n%s", view)
	}
	if strings.Contains(view, "AWS") {
		t.Fatalf("absent AWS still takes a row:\n%s", view)
	}
}

func TestOverlayKeepsContextRowsAndClipsOnlyTheCommand(t *testing.T) {
	m, sent := overlayClient(t)
	m.h = 16
	m = step(m, addMsg{
		RequestID: 1, Context: "a/b", Reason: "REASONROW", Credentials: []string{"CREDROW"},
		AWS:    &awsID{AccountID: "111122223333", RoleName: "AWSROW"},
		Action: "HEADWORD " + strings.Repeat("filler ", 150) + "TAILWORD",
	})
	view := m.overlayView()
	for _, want := range []string{"REASONROW", "CREDROW", "AWSROW", "HEADWORD"} {
		if !strings.Contains(view, want) {
			t.Fatalf("clipped card dropped %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "TAILWORD") || lipgloss.Height(view) > m.h {
		t.Fatalf("command was not the thing that got clipped (height %d):\n%s", lipgloss.Height(view), view)
	}
	m, _ = press(m, "a")
	if len(sent()) != 0 {
		t.Fatalf("a clipped command was approved: %q", sent())
	}
}

func TestOverlayNeverHidesCredsAwsOrReasonBehindAnEllipsis(t *testing.T) {
	creds := []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN", "NPM_PUBLISH_TOKEN", "AWS_PROD_ROOT_KEY"}
	ev := addMsg{
		RequestID: 7, Context: "a/b", Action: "deploy", Argv: []string{"deploy"}, Credentials: creds,
		Reason: "a long reason that ends with the part that matters: ROTATE_PROD_ROOT_NOW",
		AWS:    &awsID{AccountID: "210987654321", RoleName: "AWSReservedSSO_DemoEngineeringAdministratorAccess_0a1b2c3d4e5f6789"},
	}

	roomy, sent := overlayClient(t)
	roomy.w, roomy.h = 60, 40
	roomy = step(roomy, ev)
	view := roomy.overlayView()
	flat := strings.Join(strings.Fields(boxToSpace(view)), " ")
	for _, want := range append(creds, "ROTATE_PROD_ROOT_NOW", "210987654321") {
		if !strings.Contains(flat, want) {
			t.Fatalf("60 columns hid %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "…") || roomy.clipped(roomy.selected()) {
		t.Fatalf("a card that fits was reported clipped or ellipsized:\n%s", view)
	}

	tight, tightSent := overlayClient(t)
	tight.w, tight.h = 60, 12
	tight = step(tight, ev)
	if !tight.clipped(tight.selected()) {
		t.Fatalf("context rows that do not fit must trip clipped():\n%s", tight.overlayView())
	}
	tight, _ = press(tight, "a")
	tight, _ = press(tight, "A")
	if len(tightSent()) != 0 || tight.armDecision != "" {
		t.Fatalf("approved or armed a card whose creds are cut off: %q", tightSent())
	}
	tight, _ = press(tight, "d")
	if got := tightSent(); len(got) != 1 || !strings.Contains(got[0], `"decision":"deny"`) {
		t.Fatalf("deny must still work: %q", got)
	}
	roomy, _ = press(roomy, "a")
	if got := sent(); len(got) != 1 || !strings.Contains(got[0], `"decision":"approve"`) {
		t.Fatalf("a roomy card must approve: %q", got)
	}
}

func TestOverlayShowsTheOnePasswordProfile(t *testing.T) {
	m, _ := overlayClient(t)
	m.w, m.h = 80, 30
	m = step(m, addMsg{RequestID: 7, Argv: []string{"gh", "pr", "merge"}, Profile: "work", Credentials: []string{"GH_TOKEN"}, Context: "globex/admin"})
	view := strings.Join(strings.Fields(boxToSpace(m.overlayView())), " ")
	if !strings.Contains(view, "Profile work Creds GH_TOKEN") {
		t.Fatalf("overlay lost the profile:\n%s", m.overlayView())
	}
	m = step(m, addMsg{RequestID: 8, Argv: []string{"ls"}})
	m, _ = press(m, "j")
	m.h = 10
	if strings.Contains(m.overlayView(), "Profile") {
		t.Fatalf("an empty profile takes a row in the compact card:\n%s", m.overlayView())
	}
}

func TestClosingOneOverlayClosesItsSiblings(t *testing.T) {
	lock, err := os.CreateTemp(t.TempDir(), "lock")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	t.Setenv(liveEnv, lock.Name())
	defer func() { liveLock = nil }()
	if !holdLiveLock() {
		t.Fatal("first overlay could not start")
	}
	first := liveLock
	if !holdLiveLock() {
		t.Fatal("a second overlay must share the lock")
	}
	second := liveLock
	m := model{overlay: true, seen: true, opened: time.Now(), reqs: []event{{RequestID: 1}}}
	if m.overlayDone() {
		t.Fatal("done with a request pending")
	}
	liveLock = first
	endOverlays()
	first.Close()
	liveLock = second
	if _, cmd := m.update(tickMsg(time.Now())); !quits(cmd) {
		t.Fatal("the sibling stayed open")
	}
	done := make(chan struct{})
	go func() { awaitExit(lock, time.Minute); close(done) }()
	select {
	case <-done:
		t.Fatal("the watcher returned while a sibling was still open")
	case <-time.After(3 * lockPoll):
	}
	second.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the watcher did not notice the last overlay closing")
	}
	if holdLiveLock() {
		t.Fatal("an overlay that starts late must not open after the others closed")
	}
}

func TestTextTypedIntoTheOverlayNeverDecides(t *testing.T) {
	for _, text := range []string{"add a test", "deny all", "Always", "a", "quad"} {
		m, sent := overlayClient(t)
		m = step(m, addMsg{RequestID: 7, Context: "a/b", Action: "ls", AllowAlwaysRule: "ls **"})
		var holds []tea.Cmd
		for _, c := range strings.Split(text+" ", "") {
			var cmd tea.Cmd
			m.guardUntil, m.lastKey = time.Time{}, ""
			if m, cmd = pressNow(m, c); m.holdKey != "" {
				holds = append(holds, cmd)
			}
		}
		m, _ = pressNow(m, "enter")
		for _, hold := range holds {
			next, _ := m.Update(hold())
			m = next.(model)
		}
		if len(sent()) != 0 || len(m.reqs) != 1 {
			t.Fatalf("%q decided: %q", text, sent())
		}
	}
}

func TestKeysDuringTheGuardAndFocusRestartIt(t *testing.T) {
	m, _ := overlayClient(t)
	m = step(m, add(7, "a/b", "p"))
	m.opened = time.Now().Add(-900 * time.Millisecond)
	before := m.opened
	if m, _ = pressNow(m, "x"); !m.opened.After(before) {
		t.Fatal("a key during the guard must extend it")
	}
	m.opened = before
	if m = step(m, tea.FocusMsg{}); !m.opened.After(before) {
		t.Fatal("gaining focus must restart the guard")
	}
}

func TestOverlayReopensForARequestTheUserDidNotDismiss(t *testing.T) {
	for _, c := range []struct {
		name      string
		closed    overlayClosedMsg
		reopened  bool
		wantOpens int
	}{
		{"dismissed all", overlayClosedMsg{true, []int{1, 2}}, false, 0},
		{"arrived while closing", overlayClosedMsg{true, []int{1}}, false, 1},
		{"pane closed under it", overlayClosedMsg{true, nil}, false, 1},
		{"only one retry", overlayClosedMsg{true, nil}, true, 0},
		{"never started", overlayClosedMsg{false, nil}, false, 0},
	} {
		fakeOverlayHerdr(t)
		m := newModel()
		m.reqs = []event{{RequestID: 1}, {RequestID: 2}}
		m.overlayUp, m.reopened = true, c.reopened
		next, cmd := m.Update(c.closed)
		if got := cmd != nil; got != (c.wantOpens == 1) || next.(model).overlayUp != got {
			t.Fatalf("%s: reopened=%v", c.name, got)
		}
	}
}

func TestDismissRecordsWhatTheUserSaw(t *testing.T) {
	lock, err := os.CreateTemp(t.TempDir(), "lock")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	t.Setenv(liveEnv, lock.Name())
	t.Cleanup(func() { liveLock = nil })
	holdLiveLock()
	m, _ := overlayClient(t)
	m = step(m, add(7, "a/b", "p"))
	m = step(m, add(8, "a/b", "p"))
	m.opened = time.Now().Add(-time.Minute)
	if _, cmd := press(m, "esc"); !quits(cmd) {
		t.Fatal("esc must close the overlay")
	}
	if got := readDismissed(lock); len(got) != 2 || got[0] != 7 || got[1] != 8 {
		t.Fatalf("dismissed %v", got)
	}
}

func TestARequestArrivingWhileDismissIsHeldKeepsTheOverlayOpen(t *testing.T) {
	m, _ := overlayClient(t)
	m = step(m, add(7, "a/b", "p"))
	m, hold := pressNow(m, "q")
	m = step(m, add(8, "a/b", "p"))
	if _, cmd := m.Update(hold()); quits(cmd) {
		t.Fatal("dismissed a request that arrived after the key")
	}
}

func TestOverlayButtonsAreLitOnlyWhenKeysCount(t *testing.T) {
	withColor(t)
	m, _ := overlayClient(t)
	m.w, m.h = 100, 30
	m = step(m, add(7, "a/b", "p"))
	m.guardUntil = time.Time{}
	if !m.overlayLive() {
		t.Fatal("keys should count after the guard")
	}
	lit := m.overlayView()
	held, _ := pressNow(m, "a")
	if held.overlayLive() || !strings.Contains(held.overlayView(), "approving…") {
		t.Fatalf("hold is not shown:\n%s", held.overlayView())
	}
	m.requireQuiet()
	if m.overlayLive() || m.overlayView() == lit || !strings.Contains(m.overlayView(), "input ignored") {
		t.Fatal("the guard is not shown")
	}
}

func TestCompactOverlayShowsTheWholeAlwaysRuleOrRefusesIt(t *testing.T) {
	rule := "exec: git push --force origin release/2026-11-29-hotfix-with-a-name-long-enough-to-clip **"
	for w := 20; w <= 110; w += 5 {
		for h := 8; h <= 34; h++ {
			m, _ := overlayClient(t)
			m.w, m.h = w, h
			m = step(m, addMsg{RequestID: 7, Context: "a/b", Argv: []string{"git", "push"}, AllowAlwaysRule: rule})
			m.armID, m.armDecision, m.armedAt = 7, "always", time.Now().Add(-time.Second)
			m.guardUntil = time.Time{}
			view := m.overlayView()
			if got := lipgloss.Height(view); got != h {
				t.Fatalf("%dx%d painted %d rows", w, h, got)
			}
			shown := strings.Contains(strings.Join(strings.Fields(boxToSpace(stripANSI(view))), ""), strings.ReplaceAll(rule, " ", ""))
			if !shown && !m.clipped(m.selected()) {
				t.Fatalf("%dx%d confirms a rule that is cut off:\n%s", w, h, view)
			}
		}
	}
}

func TestAnOverflowingDiffIsAlwaysMarked(t *testing.T) {
	for h := 8; h <= 40; h++ {
		m, _ := overlayClient(t)
		m.w, m.h = 80, h
		m = step(m, addMsg{RequestID: 7, Context: "a/b", Argv: []string{"write", "/x"}, Details: strings.Repeat("+line\n", 12) + "+LAST"})
		view := m.overlayView()
		if m.clipped(m.selected()) {
			continue
		}
		if !strings.Contains(view, "LAST") && !strings.Contains(view, "more lines") {
			t.Fatalf("height %d hides the diff unmarked:\n%s", h, view)
		}
	}
}
