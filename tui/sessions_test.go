package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

const (
	agentLocal = `{"id":"cli:agent:list","result":{"agents":[{"agent":"claude","agent_status":"working","pane_id":"w1:p1","workspace_id":"w1","terminal_title_stripped":"broker"},{"agent":"ghost","agent_status":"done","pane_id":"","workspace_id":"w1"}]}}`
	wsLocal    = `{"id":"cli:workspace:list","result":{"workspaces":[{"workspace_id":"w1","label":"~"},{"workspace_id":"w2","label":"approvals"}]}}`
	agentMac   = `{"id":"cli:agent:list","result":{"agents":[{"agent":"codex","agent_status":"blocked","pane_id":"w3:p1","workspace_id":"w9","terminal_title_stripped":"remote"}]}}`
	wsMac      = `{"result":{"workspaces":[{"workspace_id":"w9","label":"approvals"}]}}`
)

func TestHerdrSessionsListAndAgentFocus(t *testing.T) {
	var got [][]string
	h := herdrSessions{run: func(args ...string) ([]byte, error) {
		got = append(got, append([]string(nil), args...))
		switch strings.Join(args, " ") {
		case "agent list":
			return []byte(agentLocal), nil
		case "workspace list":
			return []byte(wsLocal), nil
		case "machine list --json":
			return []byte(`[{"label":"mac","enabled":true},{"label":"down","enabled":false}]`), nil
		case "--machine mac agent list":
			return []byte(agentMac), nil
		case "--machine mac workspace list":
			return []byte(wsMac), nil
		case "agent focus w1:p1", "--machine mac agent focus w3:p1":
			return nil, nil
		default:
			return nil, errors.New("unexpected " + strings.Join(args, " "))
		}
	}}
	rows, err := h.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows %+v", rows)
	}
	if rows[0].Machine != "" || rows[0].Workspace != "~" || rows[0].PaneID != "w1:p1" || rows[0].Agent != "claude" || rows[0].Status != "working" || rows[0].Title != "broker" {
		t.Fatalf("local %+v", rows[0])
	}
	if rows[1].Machine != "mac" || rows[1].Workspace != "approvals" || rows[1].PaneID != "w3:p1" || rows[1].Status != "blocked" {
		t.Fatalf("remote %+v", rows[1])
	}
	for _, args := range got {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "focus") || strings.Contains(joined, "send-") || args[0] == "pane" {
			t.Fatalf("list changed herdr state: %q", args)
		}
	}
	if err := h.Focus(rows[0]); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got[len(got)-1], " ") != "agent focus w1:p1" {
		t.Fatal(got[len(got)-1])
	}
	if err := h.Focus(rows[1]); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got[len(got)-1], " ") != "--machine mac agent focus w3:p1" {
		t.Fatal(got[len(got)-1])
	}
	if strings.Join(focusArgs(paneSession{PaneID: "w1:p2"}), " ") != "agent focus w1:p2" {
		t.Fatal(focusArgs(paneSession{PaneID: "w1:p2"}))
	}
}

func TestHerdrSessionsSkipsFailedMachines(t *testing.T) {
	h := herdrSessions{run: func(args ...string) ([]byte, error) {
		switch strings.Join(args, " ") {
		case "agent list":
			return []byte(agentLocal), nil
		case "workspace list":
			return []byte(wsLocal), nil
		case "machine list --json":
			return nil, errors.New("no machines")
		default:
			return nil, errors.New("unexpected")
		}
	}}
	rows, err := h.List()
	if err != nil || len(rows) != 1 || rows[0].PaneID != "w1:p1" {
		t.Fatalf("err %v rows %+v", err, rows)
	}

	h.run = func(args ...string) ([]byte, error) {
		switch strings.Join(args, " ") {
		case "agent list":
			return []byte(agentLocal), nil
		case "workspace list":
			return []byte(wsLocal), nil
		case "machine list --json":
			return []byte(`["mac"]`), nil
		case "--machine mac agent list":
			return nil, errors.New("timeout")
		default:
			return nil, errors.New("unexpected " + strings.Join(args, " "))
		}
	}
	rows, err = h.List()
	if err != nil || len(rows) != 1 {
		t.Fatalf("remote failure err %v rows %+v", err, rows)
	}

	h.run = func(args ...string) ([]byte, error) {
		return nil, errors.New("agent list down")
	}
	if _, err = h.List(); err == nil {
		t.Fatal("local list failure was ignored")
	}
}

func TestParseMachines(t *testing.T) {
	if parseMachines(nil) != nil || parseMachines([]byte("[]")) != nil || parseMachines([]byte("null")) != nil {
		t.Fatal("empty")
	}
	got := parseMachines([]byte(`[{"label":"mac"},{"name":"other"},{"id":"idonly"},{"label":"off","enabled":false}]`))
	if strings.Join(got, ",") != "mac,other,idonly" {
		t.Fatal(got)
	}
	got = parseMachines([]byte(`["a","b"]`))
	if strings.Join(got, ",") != "a,b" {
		t.Fatal(got)
	}
	bare := parseAgents([]byte(`{"agents":[{"agent":"claude","agent_status":"done","pane_id":"w2:p4","workspace_id":"w2"}]}`), "", map[string]string{"w2": "approvals"})
	if len(bare) != 1 || bare[0].Workspace != "approvals" || bare[0].Status != "done" || bare[0].PaneID != "w2:p4" {
		t.Fatalf("%+v", bare)
	}
	got = parseMachines([]byte(`[{"label":"-mac"},{"label":"ok"},{"name":"-n"},{"id":"id"}]`))
	if strings.Join(got, ",") != "ok,id" {
		t.Fatalf("dash labels %v", got)
	}
	got = parseMachines([]byte(`["-a","b",` + "\"a\\u009bb\"" + `]`))
	if strings.Join(got, ",") != "b" {
		t.Fatalf("string labels %v", got)
	}
	panes := parseAgents([]byte(`{"agents":[{"pane_id":"-rf","agent":"x"},{"pane_id":"\u001b-rf","agent":"y"},{"pane_id":"w1:p1","agent":"z","workspace_id":"w"}]}`), "", map[string]string{"w": "-ws"})
	if len(panes) != 1 || panes[0].PaneID != "w1:p1" || panes[0].Workspace != "-ws" {
		t.Fatalf("panes %+v", panes)
	}
	if len(parseAgents([]byte(`{"agents":[{"pane_id":"w1:p1"}]}`), "-mac", nil)) != 0 {
		t.Fatal("bad machine was kept")
	}
}

type scriptRunner struct {
	rows     []paneSession
	err      error
	focused  []paneSession
	focusErr error
}

func (s *scriptRunner) List() ([]paneSession, error) { return s.rows, s.err }
func (s *scriptRunner) Focus(p paneSession) error {
	s.focused = append(s.focused, p)
	return s.focusErr
}

func TestSessionsTabJumpsWithTheRunner(t *testing.T) {
	m := quietModel(t)
	runner := &scriptRunner{rows: []paneSession{
		{Workspace: "~", WorkspaceID: "w1", PaneID: "w1:p1", Agent: "claude", Status: "working", Title: "broker"},
		{Machine: "mac", Workspace: "approvals", PaneID: "w3:p1", Agent: "codex", Status: "blocked"},
	}}
	m.runSess = runner
	m, cmd := press(m, "2")
	if m.tab != tabSessions || cmd == nil {
		t.Fatalf("tab %d cmd %v", m.tab, cmd != nil)
	}
	m = step(m, cmd())
	view := m.View()
	for _, want := range []string{"~", "w1:p1", "claude", "working", "MAC", "approvals", "w3:p1", "codex", "needs you"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q in %s", want, view)
		}
	}
	if len(runner.focused) != 0 {
		t.Fatal("listing focused a pane")
	}
	m, cmd = press(m, "enter")
	m = step(m, cmd())
	if len(runner.focused) != 1 || runner.focused[0].PaneID != "w1:p1" || m.flash != "✓ focused w1:p1" {
		t.Fatalf("focus %+v flash %q", runner.focused, m.flash)
	}
	m, _ = press(m, "j")
	m, cmd = press(m, "enter")
	m = step(m, cmd())
	if runner.focused[1].PaneID != "w3:p1" || runner.focused[1].Machine != "mac" {
		t.Fatalf("%+v", runner.focused)
	}

	runner.err = errors.New("herdr down")
	m, cmd = press(m, "r")
	m = step(m, cmd())
	if !strings.Contains(m.View(), "herdr down") {
		t.Fatal(m.View())
	}
	runner.focusErr = errors.New("focus failed")
	m, cmd = press(m, "enter")
	m = step(m, cmd())
	if m.flash != "focus failed" {
		t.Fatal(m.flash)
	}
}

func TestHerdrRefusesDashAndControlTokens(t *testing.T) {
	var got [][]string
	h := herdrSessions{run: func(args ...string) ([]byte, error) {
		got = append(got, append([]string(nil), args...))
		switch strings.Join(args, " ") {
		case "agent list":
			return []byte(`{"result":{"agents":[` +
				`{"agent":"ok","agent_status":"working","pane_id":"w1:p1","workspace_id":"w1"},` +
				`{"agent":"dash","agent_status":"working","pane_id":"-rf","workspace_id":"w1"},` +
				`{"agent":"esc","agent_status":"working","pane_id":"\u001b-rf","workspace_id":"w1"},` +
				`{"agent":"c1","agent_status":"working","pane_id":"a\u009bb","workspace_id":"w1"}` +
				`]}}`), nil
		case "workspace list":
			return []byte(wsLocal), nil
		case "machine list --json":
			return []byte(`[{"label":"-mac"},{"label":"mac\u001b"},{"label":"ok"}]`), nil
		case "--machine ok agent list":
			return []byte(`{"result":{"agents":[{"agent":"codex","agent_status":"done","pane_id":"w9:p1","workspace_id":"w9"}]}}`), nil
		case "--machine ok agent focus w9:p1":
			return nil, nil
		case "--machine ok workspace list":
			return []byte(`{"result":{"workspaces":[{"workspace_id":"w9","label":"-ws"}]}}`), nil
		default:
			return nil, errors.New("unexpected " + strings.Join(args, " "))
		}
	}}
	rows, err := h.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].PaneID != "w1:p1" || rows[1].PaneID != "w9:p1" || rows[1].Machine != "ok" || rows[1].Workspace != "-ws" {
		t.Fatalf("rows %+v", rows)
	}
	for _, args := range got {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "--machine -") || strings.Contains(joined, "\x1b") || strings.Contains(joined, "focus") {
			t.Fatalf("list invoked %q", args)
		}
	}
	calls := len(got)
	for _, row := range []paneSession{
		{PaneID: "-rf"},
		{PaneID: "\x1b-rf"},
		{PaneID: "a\u009bb"},
		{Machine: "-mac", PaneID: "w1:p1"},
		{Machine: "mac\x1b", PaneID: "w1:p1"},
	} {
		if err := h.Focus(row); err == nil || err.Error() != herdrTokenRefused {
			t.Fatalf("focus %+v err %v", row, err)
		}
	}
	if _, err := h.listMachine("-mac"); err == nil || err.Error() != herdrTokenRefused {
		t.Fatal(err)
	}
	if len(got) != calls {
		t.Fatalf("refused token reached herdr: %q", got[calls:])
	}
	if err := h.Focus(rows[1]); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got[len(got)-1], " ") != "--machine ok agent focus w9:p1" {
		t.Fatal(got[len(got)-1])
	}
}

func TestSessionsDoNotFocusADashPane(t *testing.T) {
	m := quietModel(t)
	runner := &scriptRunner{rows: []paneSession{
		{PaneID: "-x", Agent: "claude", Status: "working"},
		{PaneID: "\x1b-rf", Machine: "mac"},
		{PaneID: "ok", Machine: "-mac"},
		{PaneID: "w1:p2", Workspace: "-ws", Agent: "claude"},
	}}
	m.runSess = runner
	m.sessions = runner.rows
	m.tab = tabSessions
	for i := 0; i < 3; i++ {
		m.scursor = i
		got, cmd := press(m, "enter")
		m = got
		if cmd != nil || len(runner.focused) != 0 || m.flash != herdrTokenRefused {
			t.Fatalf("row %d cmd %v focused %+v flash %q", i, cmd != nil, runner.focused, m.flash)
		}
	}
	m.scursor = 3
	m, cmd := press(m, "enter")
	if cmd == nil {
		t.Fatal("safe pane was refused")
	}
	m = step(m, cmd())
	if len(runner.focused) != 1 || runner.focused[0].PaneID != "w1:p2" || runner.focused[0].Workspace != "-ws" {
		t.Fatalf("%+v", runner.focused)
	}
}

func TestSessionStatusToneTreatsWaitingForInputAsNeedsYou(t *testing.T) {
	for status, want := range map[string]lipgloss.Style{
		"blocked": cYellow, "waiting": cYellow, "waiting for input": cYellow, "needs input": cYellow,
		"working": cCyan, "running": cCyan, "done": cGreen, "idle": cDim, "": cDim,
	} {
		if got := statusStyle(status); got.GetForeground() != want.GetForeground() {
			t.Errorf("%q: %v want %v", status, got.GetForeground(), want.GetForeground())
		}
	}
}

func TestSessionsRefreshOnATickFromAnyTab(t *testing.T) {
	prev := sessionBackoff
	sessionBackoff = []time.Duration{time.Millisecond}
	t.Cleanup(func() { sessionBackoff = prev })
	m := quietModel(t)
	runner := &scriptRunner{rows: []paneSession{{PaneID: "w1:p1", Agent: "claude", Status: "waiting for input"}}}
	m.runSess = runner
	if m.tab != tabApprovals || strings.Contains(m.View(), "2 Sessions 1") {
		t.Fatal("precondition")
	}
	next, cmd := m.Update(sessionTickMsg(time.Now()))
	m = next.(model)
	if !m.sessBusy || cmd == nil {
		t.Fatal("the tick did not start a load")
	}
	next, rearm := m.Update(cmd())
	m = next.(model)
	if m.sessBusy || len(m.sessions) != 1 || !strings.Contains(m.View(), "2 Sessions 1") || rearm == nil {
		t.Fatalf("badge not refreshed on the Approvals tab or the poll was not re-armed (busy %v):\n%s", m.sessBusy, m.View())
	}
	if _, ok := rearm().(sessionTickMsg); !ok {
		t.Fatal("re-arm is not a tick")
	}

	m.sessBusy = true
	_, cmd = m.Update(sessionTickMsg(time.Now()))
	if _, isTick := cmd().(sessionTickMsg); !isTick {
		t.Fatal("a tick during a load must only re-arm, not start a second load")
	}
}

func TestSessionPollBacksOffOnErrorsAndResetsOnSuccess(t *testing.T) {
	for fails, want := range map[int]time.Duration{0: 5 * time.Second, 1: 30 * time.Second, 2: time.Minute, 3: time.Minute, 50: time.Minute} {
		if got := sessionDelay(fails); got != want {
			t.Fatalf("%d failures: %v want %v", fails, got, want)
		}
	}
	m := quietModel(t)
	m.runSess = &scriptRunner{err: errors.New("herdr: not found")}
	m.sessTicked = true
	for i := 1; i <= 3; i++ {
		next, cmd := m.Update(sessionsMsg{err: errors.New("herdr: not found")})
		m = next.(model)
		if m.sessFails != i || cmd == nil {
			t.Fatalf("failure %d: fails %d rearm %v", i, m.sessFails, cmd != nil)
		}
		m.sessTicked = true
	}
	next, _ := m.Update(sessionsMsg{rows: nil})
	m = next.(model)
	if m.sessFails != 0 || sessionDelay(m.sessFails) != 5*time.Second {
		t.Fatalf("success did not reset the backoff: %d", m.sessFails)
	}
}

func TestManualSessionLoadsDoNotStartASecondPollChain(t *testing.T) {
	m := quietModel(t)
	next, cmd := m.Update(sessionsMsg{rows: nil})
	if cmd != nil || next.(model).sessTicked {
		t.Fatal("a manual load re-armed the poll")
	}
	m.runSess = nil
	_, cmd = m.Update(sessionTickMsg(time.Now()))
	if cmd == nil {
		t.Fatal("with no runner the poll must still be re-armed")
	}
}

func TestOverlayDoesNotPollSessions(t *testing.T) {
	m, _ := overlayClient(t)
	m.runSess = &scriptRunner{}
	msg := m.Init()()
	batch, ok := msg.(tea.BatchMsg)
	if !ok || len(batch) != 2 {
		t.Fatalf("overlay Init should dial and tick only, got %T len %d", msg, len(batch))
	}
}

func TestSessionsSayWhyThereAreNoneWithoutRexOrHerdr(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("REX_BLOCK", "")
	t.Setenv("HERDR_BIN_PATH", "")
	if _, err := newSessions().List(); !errors.Is(err, errNoMultiplexer) {
		t.Errorf("no multiplexer: %v", err)
	}
	t.Setenv("HERDR_BIN_PATH", "/nonexistent/herdr")
	if _, err := newSessions().List(); err == nil || errors.Is(err, errNoMultiplexer) {
		t.Errorf("a configured herdr that is missing must be named: %v", err)
	}
}
