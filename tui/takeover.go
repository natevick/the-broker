package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

const (
	attendedFor = 10 * time.Second
	blurGrace   = 750 * time.Millisecond
	moveWait    = herdrTimeout + 2*time.Second
	// How long a key counts as proof the user is still in this pane.
	hereFor = time.Minute
	actFor  = 10 * time.Second
	readFor = 30 * time.Second
)

// takeover is one stretch of the TUI holding the user's screen because a request
// arrived while they were somewhere else in Rex.app. It only decides where the
// app should be; the typing guard in rexKey does not depend on it.
type takeover struct {
	active  bool
	showing bool
	// id is the request the log names.
	id int
	// actedAt is the last accepted key since the switch. Only that proves the
	// switch reached the user: rex reports focus when the session's focused pane
	// changes, with no app showing it, and not when the app switches session.
	actedAt time.Time
	wasHere bool
	// elsewhere is set when a request it switched for is decided in the app or
	// on the web. That decision means the user is done here too.
	elsewhere bool
	// blurred is a focus-out since the switch with no focus-in or key after it.
	blurred  bool
	wantBack bool
	shownAt  time.Time
	leftAt   time.Time
	apps     []string
}

type shownMsg struct {
	apps []string
	err  error
}

// attended is true while the user is plainly working in this pane. Focus alone
// is not enough: a focus-out that never arrives must not stop the next switch.
func (m model) attended() bool {
	return m.focused && time.Since(m.lastInput) < attendedFor
}

func (m *model) takeOver(id int) tea.Cmd {
	// The broker replays pending requests on a reconnect.
	if !m.rex || m.herdr == nil || m.asked[id] {
		return nil
	}
	m.asked[id] = true
	if m.take.showing || m.attended() {
		return nil
	}
	if t := m.take; t.active && t.leftAt.IsZero() && !t.wantBack && time.Since(t.actedAt) > readFor && time.Since(t.shownAt) > readFor {
		// They may have left with no report, or still be reading.
		m.take.showing, m.take.id = true, id
		if t.actedAt.IsZero() {
			m.showRequest(id)
		}
		m.requireQuiet()
		return m.show()
	} else if t.active && t.leftAt.IsZero() && !t.wantBack {
		return nil
	}
	m.take = takeover{active: true, showing: true, id: id, wasHere: m.focused && time.Since(m.lastInput) < hereFor}
	m.requireQuiet()
	m.showRequest(id)
	return m.show()
}

func (m *model) showRequest(id int) {
	m.helpOn = false
	m.clearPrompts()
	if m.editor == nil {
		m.tab, m.marks, m.selID = tabApprovals, nil, id
	}
	m.resize()
}

func (m *model) show() tea.Cmd {
	h := m.herdr
	return h.move(func() tea.Msg {
		apps, err := h.show()
		return shownMsg{apps, err}
	})
}

// move runs the switches one at a time in the order they were asked for, so a
// slow "back" cannot undo a later switch.
func (h *herdr) move(f func() tea.Msg) tea.Cmd {
	before, done := h.lastMove, make(chan struct{})
	h.lastMove = done
	return func() tea.Msg {
		defer close(done)
		if before != nil {
			select {
			case <-before:
			case <-time.After(moveWait):
			}
		}
		return f()
	}
}

func (h *herdr) show() ([]string, error) {
	// A request must not move the phone's screen.
	out, err := h.call("agent", "focus", h.pane, "--platform", "macos")
	if err != nil {
		return nil, err
	}
	var reply struct {
		Result struct {
			Apps []string `json:"apps"`
		} `json:"result"`
	}
	err = json.Unmarshal(out, &reply)
	return reply.Result.Apps, err
}

func (h *herdr) call(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), herdrTimeout+time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, h.bin, args...)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		h.failed.Store(true)
	}
	return out, err
}

func (m *model) shown(msg shownMsg) {
	if !m.take.active {
		return
	}
	m.take.showing, m.take.shownAt = false, time.Now()
	switch n := len(msg.apps); {
	case msg.err != nil:
		m.take.log("switch failed: %v", msg.err)
	case n == 1:
		m.take.log("switched 1 app")
	default:
		m.take.log("switched %d apps", n)
	}
	if len(msg.apps) > 0 {
		m.take.apps = msg.apps
	}
	if !m.focused {
		// That focus-out came from before the switch landed.
		m.take.leftAt = time.Time{}
	}
	m.requireQuiet()
}

// focusReport restores reports bubbletea only recognises when nothing else
// arrives in the same read.
func focusReport(msg tea.Msg) tea.Msg {
	if _, key := msg.(tea.KeyMsg); key {
		return msg
	}
	if s, ok := msg.(fmt.Stringer); ok {
		switch s.String() {
		case "?CSI[73]?":
			return tea.FocusMsg{}
		case "?CSI[79]?":
			return tea.BlurMsg{}
		}
	}
	return msg
}

func (m *model) focusIn() {
	m.focused = true
	m.requireQuiet()
	switch t := &m.take; {
	case !t.active:
	case !t.showing && !t.leftAt.IsZero() && time.Since(t.leftAt) > blurGrace:
		m.endTake("left for %s and came back", ago(t.leftAt))
	default:
		t.leftAt, t.blurred = time.Time{}, false
	}
}

// decidedElsewhere notes a request this pane still showed being decided by
// someone else. An expiry is not a decision.
func (m *model) decidedElsewhere(id int, by string) {
	if !m.take.active || by == "timeout" {
		return
	}
	for _, r := range m.reqs {
		if r.RequestID == id {
			m.take.elsewhere = true
		}
	}
}

// keyTaken records a key that passed the guard, which means the user is here.
func (m *model) keyTaken() {
	m.lastInput, m.focused = time.Now(), true
	if t := m.take; t.active {
		if !t.leftAt.IsZero() && time.Since(t.leftAt) > blurGrace {
			t.log("focus-out %s ago ignored, a key was taken", ago(t.leftAt))
		}
		m.take.actedAt, m.take.leftAt, m.take.blurred = m.lastInput, time.Time{}, false
	}
}

func (m *model) focusOut() {
	m.focused, m.holdKey = false, ""
	if m.take.active {
		m.take.leftAt, m.take.blurred = time.Now(), true
	}
}

// settle gives the screen back when nothing is waiting any more, or ends the
// takeover if the user is not here. A focus-out alone does not end it sooner: rex
// can send one with the user still here, and then a key that counts says so.
func (m *model) settle() tea.Cmd {
	t := m.take
	switch {
	case !t.active || t.showing:
		return nil
	case !t.leftAt.IsZero() && (len(m.reqs) > 0 || time.Since(t.leftAt) <= blurGrace):
		return nil
	case !t.leftAt.IsZero():
		m.endTake("focus-out %s ago, no key since", ago(t.leftAt))
		return nil
	case !t.wantBack && (len(m.reqs) > 0 || time.Since(m.connAt) < time.Second || m.editor != nil):
		return nil
	case !t.wasHere && m.focused && time.Since(t.actedAt) < actFor:
		return m.giveBack()
	case !t.wasHere && t.elsewhere && !t.blurred:
		t.log("decided in the app or on the web")
		return m.giveBack()
	case !t.wasHere && t.elsewhere:
		m.endTake("decided elsewhere after a focus-out")
	case t.wasHere:
		m.endTake("you were already here")
	case t.actedAt.IsZero():
		m.endTake("no key here since the switch")
	case !m.focused:
		m.endTake("focus is elsewhere")
	default:
		m.endTake("last key %s ago", ago(t.actedAt))
	}
	return nil
}

// endTake ends the takeover with the user left where they are, and logs why.
func (m *model) endTake(why string, args ...any) {
	m.take.log("no return: "+why, args...)
	m.take = takeover{}
}

func (m *model) giveBack() tea.Cmd {
	t, h := m.take, m.herdr
	m.take = takeover{}
	m.requireQuiet()
	if len(t.apps) == 0 || h == nil {
		t.log("no return: no app switched")
		return nil
	}
	// Until a key or a focus report says otherwise.
	m.focused = false
	args := []string{"agent", "back"}
	for _, id := range t.apps {
		args = append(args, "--client", id)
	}
	return h.move(func() tea.Msg {
		if _, err := h.call(args...); err != nil {
			t.log("return failed: %v", err)
		} else {
			t.log("returned")
		}
		return nil
	})
}

func (m model) quiet() bool {
	return m.rex && time.Since(m.opened) < overlayGuard
}

const burstNote = "ignored: pause, then press one key"

// rexKey is the typing guard. Under rex this pane can get the keyboard while the
// user is typing for another one, at any time and without a report, so a key that
// acts counts only with no other key within decisionHold on either side of it.
func (m model) rexKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	gap := time.Since(m.keyAt)
	m.keyAt = time.Now()
	typing := m.editor != nil || m.signInOpen() || m.modeArm && m.modeWant == "bypass"
	if m.quiet() || m.holdKey != "" {
		if key != "esc" || m.holdKey != "" {
			m.requireQuiet()
			if !typing {
				m.clearPrompts()
			}
		}
		m.clearFlash()
		return m, nil
	}
	if typing && !m.commits(key) {
		m.keyTaken()
		return m.handleKey(msg)
	}
	if !typing && !m.prompting() && !m.helpOn {
		switch key {
		case "j", "k", "up", "down", "pgup", "pgdown":
			return m.handleKey(msg)
		}
	}
	if msg.Paste || len(msg.Runes) > 1 || gap < decisionHold {
		m.requireQuiet()
		if !typing {
			m.clearPrompts()
		}
		m.setFlash(flashInfo, burstNote)
		return m, nil
	}
	switch {
	case m.tab != tabApprovals || typing || m.prompting() || len(m.reqs) == 0:
	case key == "a":
		m.setFlash(flashInfo, "approving…")
	case key == "d":
		m.setFlash(flashInfo, "denying…")
	}
	m.heldKey = msg
	return m, m.hold(key, m.selID)
}

// commits is true for the keys that do more than edit the open text field.
func (m model) commits(key string) bool {
	switch key {
	case "enter":
		return m.editor == nil || m.editor.onSubmit()
	case "esc", "ctrl+s", "ctrl+c":
		return true
	}
	return false
}

func (m model) releaseRexKey() (tea.Model, tea.Cmd) {
	if m.holdID != m.selID {
		return m, nil
	}
	m.clearFlash()
	m.keyTaken()
	switch m.heldKey.String() {
	case "ctrl+c", "q":
		// A stray one must not take the approvals away.
		quits := m.heldKey.String() == "ctrl+c" || !m.prompting() && !m.helpOn && m.editor == nil
		if quits && m.editor == nil && !m.confirmQuit {
			m.helpOn = false
			m.closeSignIn()
			m.clearPrompts()
			m.confirmQuit = true
			return m, nil
		}
		if m.editor != nil && m.heldKey.String() == "ctrl+c" {
			return m, nil
		}
	case "esc":
		if m.take.active && m.editor == nil && !m.signInOpen() && m.tab == tabApprovals && !m.prompting() && !m.helpOn && len(m.marks) == 0 {
			m.take.wantBack = true
			return m, nil
		}
	}
	return m.handleKey(m.heldKey)
}
