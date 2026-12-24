package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func (m *model) nextRef() int {
	m.ref++
	return m.ref
}

type flashKind int

const (
	flashInfo flashKind = iota
	flashOK
	flashErr
)

const flashFor = 5 * time.Second

func (m *model) setFlash(kind flashKind, text string) {
	m.flash, m.flashKind, m.flashAt = text, kind, clock()
	m.disarm()
}

func (m *model) clearFlash() { m.flash = "" }

func (m model) flashStyle() lipgloss.Style { return kindStyle(m.flashKind) }

func kindStyle(kind flashKind) lipgloss.Style {
	style := cYellow
	switch kind {
	case flashOK:
		style = cGreen
	case flashErr:
		style = cRed
	}
	return style
}

func (m model) flashLine(w int) string {
	return m.flashStyle().Render(truncate(cleanLine(m.flash), w))
}

func (m *model) writeJSON(v any) {
	if m.conn == nil {
		m.setFlash(flashErr, offlineNote)
		return
	}
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	if _, err := m.conn.Write(append(b, '\n')); err != nil {
		m.setFlash(flashErr, err.Error())
	}
}

func (m *model) subscribe() {
	m.writeJSON(map[string]any{"type": "grant.subscribe", "ref": m.nextRef()})
	m.writeJSON(map[string]any{"type": "activity.subscribe", "ref": m.nextRef()})
	m.writeJSON(map[string]any{"type": "mode.subscribe", "ref": m.nextRef()})
	m.writeJSON(map[string]any{"type": "gcp.subscribe", "ref": m.nextRef()})
}

func (m *model) ensureModeInput() {
	if m.modeReady {
		return
	}
	in := newField(32)
	in.Width = 16
	m.modeInput = in
	m.modeReady = true
}

func (m *model) selectedGrant() *grant {
	if m.gcursor < 0 || m.gcursor >= len(m.grants) {
		return nil
	}
	return &m.grants[m.gcursor]
}

func (m *model) clampGrants() {
	if len(m.grants) == 0 {
		m.gcursor = 0
		return
	}
	if m.gcursor >= len(m.grants) {
		m.gcursor = len(m.grants) - 1
	}
	if m.gcursor < 0 {
		m.gcursor = 0
	}
}

func (m *model) selectedSession() *paneSession {
	if m.scursor < 0 || m.scursor >= len(m.sessions) {
		return nil
	}
	return &m.sessions[m.scursor]
}

func (m *model) clampSessions() {
	if len(m.sessions) == 0 {
		m.scursor = 0
		return
	}
	if m.scursor >= len(m.sessions) {
		m.scursor = len(m.sessions) - 1
	}
}

func (m model) loadSessions() tea.Cmd {
	if m.runSess == nil {
		return nil
	}
	runner := m.runSess
	return func() tea.Msg {
		rows, err := runner.List()
		return sessionsMsg{rows: rows, err: err}
	}
}

func (m model) onTab() tea.Cmd {
	if m.tab == tabSessions {
		return m.loadSessions()
	}
	return nil
}

func (m model) gotoTab(n int) (tea.Model, tea.Cmd) {
	m.tab = n
	m.clearFlash()
	m.clearPrompts()
	if m.repeatsVisible() {
		m.requestRepeats()
	}
	return m, m.onTab()
}

func (m *model) clearPrompts() {
	m.confirmDenyMarked = false
	m.confirmRevoke = ""
	m.modeArm = false
	m.modeWant = ""
	m.confirmQuit = false
	m.disarm()
}

func (m model) prompting() bool {
	return m.confirmRevoke != "" || m.modeArm || m.confirmQuit || m.confirmDenyMarked || m.armDecision != ""
}

func isTabDigit(key string) bool {
	return len(key) == 1 && key[0] >= '1' && key[0] < '1'+tabCount
}

func (m model) quit() (tea.Model, tea.Cmd) {
	m.quitting = true
	m.herdr.release()
	return m, tea.Quit
}

func (m model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch {
	case key == "ctrl+c":
		return m.quit()
	case m.helpOn:
		m.helpOn = false
		return m, nil
	case m.editor != nil:
		return m.editorKey(msg)
	case m.signInOpen():
		return m.signInKey(msg)
	case m.modeArm && m.modeWant == "bypass":
		return m.modeArmKey(msg)
	case isTabDigit(key):
		return m.gotoTab(int(key[0] - '1'))
	case m.prompting():
		return m.promptKey(key)
	}
	switch key {
	case "q":
		if len(m.reqs) > 0 {
			m.confirmQuit = true
			return m, nil
		}
		return m.quit()
	case "tab":
		return m.gotoTab((m.tab + 1) % tabCount)
	case "shift+tab":
		return m.gotoTab((m.tab + tabCount - 1) % tabCount)
	case "m":
		return m.gotoTab(tabMode)
	case "?":
		m.helpOn = true
		return m, nil
	case "L":
		return m.openSignIn()
	}
	switch m.tab {
	case tabApprovals:
		return m.queueKey(msg)
	case tabGrants:
		return m.grantsKey(msg)
	case tabActivity:
		return m.activityKey(msg)
	case tabMode:
		return m.modeKey(msg)
	case tabSessions:
		return m.sessionsKey(msg)
	}
	return m, nil
}

func (m model) promptKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "esc":
		m.clearPrompts()
	case "enter":
		return m.confirmPrompt()
	}
	return m, nil
}

func (m model) confirmPrompt() (tea.Model, tea.Cmd) {
	switch {
	case m.confirmRevoke != "":
		id := m.confirmRevoke
		m.clearPrompts()
		m.clearFlash()
		m.writeJSON(map[string]any{"type": "grant.revoke", "ref": m.nextRef(), "id": id})
	case m.modeArm:
		m.clearPrompts()
		m.clearFlash()
		m.writeJSON(map[string]any{"type": "mode.set", "ref": m.nextRef(), "mode": "normal"})
	case m.confirmQuit:
		return m.quit()
	case m.confirmDenyMarked:
		return m.denyMarked()
	case m.armDecision != "":
		if time.Since(m.armedAt) < confirmGap {
			return m, nil
		}
		r := m.selected()
		armed := r != nil && r.RequestID == m.armID
		m.disarm()
		if armed {
			return m, m.decide("always")
		}
	}
	return m, nil
}

func (m model) queueKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch key {
	case "up", "k":
		m.moveSel(-1)
		return m, nil
	case "down", "j":
		m.moveSel(1)
		return m, nil
	case "pgup":
		m.vp.PageUp()
		return m, nil
	case "pgdown":
		m.vp.PageDown()
		return m, nil
	case " ":
		if r := m.selected(); r != nil {
			m.toggleMark(r.RequestID)
		}
		return m, nil
	case "*":
		m.markAll()
		return m, nil
	case "esc":
		m.marks = nil
		return m, nil
	case "y", "n":
		m.setFlash(flashInfo, retiredKeysNote)
		return m, nil
	case "a", "d", "A", "g":
		if m.blocked(key) {
			return m, nil
		}
		if len(m.marks) > 0 {
			if key == "d" {
				m.confirmDenyMarked, m.armedAt = true, time.Now()
				m.disarm()
				return m, nil
			}
			m.setFlash(flashInfo, marksRefusal)
			return m, nil
		}
		switch key {
		case "a":
			return m, m.decide("approve")
		case "d":
			return m, m.decide("deny")
		case "A":
			m.armAlways()
			return m, nil
		}
		return m, m.openFromPending()
	}
	return m, nil
}

func (m *model) toggleMark(id int) {
	next := make(map[int]bool, len(m.marks)+1)
	for k := range m.marks {
		next[k] = true
	}
	if next[id] {
		delete(next, id)
	} else {
		next[id] = true
	}
	m.marks = nonEmpty(next)
}

func (m *model) unmark(id int) {
	next := make(map[int]bool, len(m.marks))
	for k := range m.marks {
		if k != id {
			next[k] = true
		}
	}
	m.marks = nonEmpty(next)
}

func (m *model) markAll() {
	if len(m.marks) >= len(m.reqs) {
		m.marks = nil
		return
	}
	next := make(map[int]bool, len(m.reqs))
	for _, r := range m.reqs {
		next[r.RequestID] = true
	}
	m.marks = nonEmpty(next)
}

func nonEmpty(set map[int]bool) map[int]bool {
	if len(set) == 0 {
		return nil
	}
	return set
}

func (m model) markedCount() int { return len(m.marks) }

func (m model) denyMarked() (tea.Model, tea.Cmd) {
	if time.Since(m.armedAt) < confirmGap {
		return m, nil
	}
	m.confirmDenyMarked = false
	var batch []event
	for _, r := range m.reqs {
		if m.marks[r.RequestID] {
			batch = append(batch, r)
		}
	}
	done := 0
	for i := range batch {
		if !m.send(&batch[i], "deny") {
			return m, nil
		}
		done++
	}
	if done > 0 {
		m.setFlash(flashErr, fmt.Sprintf("✗ denied %d marked", done))
	}
	return m, nil
}

func (m model) grantsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		if m.gcursor > 0 {
			m.gcursor--
		}
		return m, nil
	case "down", "j":
		if m.gcursor < len(m.grants)-1 {
			m.gcursor++
		}
		return m, nil
	case "enter":
		m.gdetail = !m.gdetail
		return m, nil
	case "c":
		cmd := m.openCreate()
		return m, cmd
	case "e":
		cmd := m.openEdit()
		return m, cmd
	case "x":
		cmd := m.openExtend()
		return m, cmd
	case "r":
		g := m.selectedGrant()
		if g == nil {
			return m, nil
		}
		m.clearFlash()
		m.confirmRevoke = g.ID
		return m, nil
	}
	return m, nil
}

func (m model) activityKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if key == "R" {
		m.afilter, m.acursor, m.apinned = slices.Index(activityFilters, repeatsFilter), 0, false
		m.requestRepeats()
		return m, nil
	}
	if m.repeatsOn() && key != "f" {
		return m.repeatsKey(msg)
	}
	n := len(m.activityEntries())
	sel := m.activitySel(n)
	switch key {
	case "up", "k":
		m.acursor, m.apinned = max(0, sel-1), true
	case "down", "j":
		m.acursor, m.apinned = min(n-1, sel+1), sel+1 < n-1
	case "home":
		m.acursor, m.apinned = 0, true
	case "end":
		m.acursor, m.apinned = max(0, n-1), false
	case "f":
		m.afilter = (m.afilter + 1) % len(activityFilters)
		m.acursor, m.apinned = 0, false
		if m.repeatsOn() {
			m.requestRepeats()
		}
	}
	return m, nil
}

func (m model) modeKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "b":
		m.modeArm = true
		m.modeWant = "bypass"
		m.ensureModeInput()
		m.modeInput.SetValue("15m")
		cmd := m.modeInput.Focus()
		return m, cmd
	case "l":
		m.clearFlash()
		m.modeArm = false
		m.modeWant = ""
		m.writeJSON(map[string]any{"type": "mode.set", "ref": m.nextRef(), "mode": "lockdown"})
		return m, nil
	case "n":
		m.clearFlash()
		// Leaving lockdown or bypass is a loosening, same as arming bypass.
		// Already-normal is not, so it stays one key. An unknown mode confirms too.
		if m.modeName == "normal" {
			m.modeArm = false
			m.modeWant = ""
			m.writeJSON(map[string]any{"type": "mode.set", "ref": m.nextRef(), "mode": "normal"})
			return m, nil
		}
		m.modeArm = true
		m.modeWant = "normal"
		m.modeInput.Blur()
		return m, nil
	case "r":
		m.writeJSON(map[string]any{"type": "mode.get", "ref": m.nextRef()})
		return m, nil
	}
	return m, nil
}

func (m model) modeArmKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.clearPrompts()
		m.modeInput.Blur()
		return m, nil
	case "left", "right":
		delta := 1
		if msg.String() == "left" {
			delta = -1
		}
		m.modeInput.SetValue(bypassDurations.step(m.modeInput.Value(), delta))
		return m, nil
	case "enter":
		dur := m.modeInput.Value()
		m.clearPrompts()
		m.modeInput.Blur()
		m.clearFlash()
		m.writeJSON(map[string]any{
			"type": "mode.set", "ref": m.nextRef(), "mode": "bypass", "duration": durationWire(dur),
		})
		return m, nil
	}
	var cmd tea.Cmd
	m.modeInput, cmd = m.modeInput.Update(msg)
	return m, cmd
}

func (m model) sessionsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		if m.scursor > 0 {
			m.scursor--
		}
		return m, nil
	case "down", "j":
		if m.scursor < len(m.sessions)-1 {
			m.scursor++
		}
		return m, nil
	case "r":
		return m, m.loadSessions()
	case "enter":
		s := m.selectedSession()
		if s == nil || m.runSess == nil {
			return m, nil
		}
		row := *s
		if badHerdrToken(row.Machine) || badHerdrToken(row.PaneID) {
			m.setFlash(flashErr, herdrTokenRefused)
			return m, nil
		}
		runner := m.runSess
		return m, func() tea.Msg {
			err := runner.Focus(row)
			return focusDoneMsg{pane: row.PaneID, err: err}
		}
	}
	return m, nil
}

func (m *model) applyGrantResult(msg grantResultMsg) {
	if msg.HasGrants {
		m.setGrants(msg.Grants)
	}
	forEditor := m.editor != nil && msg.Ref == m.editor.ref
	if !msg.OK {
		if forEditor {
			m.editor.err = msg.Error
		} else {
			m.setFlash(flashErr, msg.Error)
		}
		return
	}
	if forEditor {
		m.closeEditor()
	}
}

func (m *model) applyMode(msg modeStatusMsg) {
	if msg.OK != nil && !*msg.OK {
		m.setFlash(flashErr, msg.Error)
		return
	}
	if msg.Mode != "" {
		m.modeName = msg.Mode
		m.modeExp = msg.Expires
	}
}

func (m model) screen() string {
	w, h := m.innerW(), m.bodyH()
	inner := strings.Join([]string{
		m.headerLine(),
		m.tabBar(),
		rule(w),
		fitLines(m.bodyFor(w, h), w, h),
		rule(w),
		m.footerLine(),
	}, "\n")
	return m.frame(inner)
}

func (m model) bodyFor(w, h int) string {
	if m.helpOn {
		return m.helpBody(w, h)
	}
	if m.editor != nil {
		return m.editorPane(w, h)
	}
	if m.signInOpen() {
		return m.signInBody(w, h)
	}
	switch m.tab {
	case tabGrants:
		return m.grantsBody(w, h)
	case tabActivity:
		return m.activityBody(w, h)
	case tabMode:
		return m.modeBody(w, h)
	case tabSessions:
		return m.sessionsBody(w, h)
	}
	return m.approvalsBody(w, h)
}

func (m model) editorPane(w, h int) string {
	if m.layout() != layoutTwoPane {
		return m.editorBody(w, h)
	}
	lw := listWidth(w)
	rw := w - lw - 3
	list := m.grantsList(lw, h)
	if m.tab == tabApprovals && len(m.reqs) > 0 {
		list = m.approvalList(lw, h, 3)
	}
	if m.repeatsVisible() {
		list = m.repeatsList(lw, h)
	}
	return joinPanes(list, m.editorBody(rw, h), lw, rw, h)
}

func (m model) promptLine() string {
	switch {
	case m.confirmQuit:
		return cBold.Render(fmt.Sprintf("quit? %d pending — ", len(m.reqs))) + cBold.Render("Enter") + cDim.Render(" confirm · Esc cancel")
	case m.confirmDenyMarked:
		return cRed.Render(fmt.Sprintf("deny %d marked? ", m.markedCount())) + cBold.Render("Enter") + cDim.Render(" confirm · Esc cancel")
	case m.confirmRevoke != "":
		return cRed.Render(m.revokeText()+"? ") + cBold.Render("Enter") + cDim.Render(" confirm · Esc cancel")
	case m.armDecision != "" || m.modeArm:
		return cBold.Render("Enter") + cDim.Render(" confirm · Esc cancel")
	}
	return ""
}

func (m model) revokeText() string {
	text := "revoke " + cleanLine(m.confirmRevoke)
	for _, g := range m.grants {
		if g.ID == m.confirmRevoke {
			return text + " (" + truncate(cleanLine(g.Match), max(10, m.innerW()-len(text)-30)) + ")"
		}
	}
	return text
}

func (m model) footerLine() string {
	w := m.innerW()
	switch {
	case m.promptLine() != "":
		return padLine(m.promptLine(), w)
	case m.flash != "":
		return padLine(m.flashLine(w), w)
	}
	return m.hintLine(m.footerHints())
}

func (m model) editorHints() []hint {
	e := m.editor
	enter := hint{"enter", "next field", cPhos, true}
	if e.onSubmit() {
		enter.word = "submit"
	}
	hints := []hint{enter, {"ctrl+s", "submit", cPhos, true}, {"esc", "cancel", cPhos, true}, {"tab", "field", cPhos, true}}
	if !e.onSubmit() {
		if id := e.fields[e.focus]; id == fieldDuration || id == fieldScope {
			hints = append(hints, hint{"←/→", "choices", cPhos, true})
		}
	}
	return hints
}

func (m model) footerHints() ([]hint, bool) {
	if m.editor != nil && !m.helpOn {
		return m.editorHints(), false
	}
	if m.helpOn {
		return []hint{{"any key", "close help", cPhos, true}}, false
	}
	if m.signInOpen() && m.login.ended {
		return []hint{{"esc", "close", cPhos, true}}, false
	}
	if m.signInOpen() {
		return []hint{{"enter", "send code", cGreen, true}, {"ctrl+y", "copy link", cPhos, true}, {"esc", "close", cPhos, true}}, false
	}
	switch m.tab {
	case tabApprovals:
		r := m.selected()
		locked := r == nil || m.guarded() || m.conn == nil
		if len(m.marks) > 0 {
			return []hint{
				{"d", fmt.Sprintf("deny %d marked", m.markedCount()), cRed, true},
				{"space", "mark", cPhos, true},
				{"*", "mark all", cPhos, true},
				{"Esc", "clear marks", cPhos, true},
			}, false
		}
		hints := []hint{
			{"a", "approve", cGreen, true},
			{"d", "deny", cRed, true},
			{"A", "always", cYellow, r != nil && alwaysOffered(r)},
			{"g", "grant", header, r != nil && grantable(r)},
			{"space", "mark", cPhos, true},
			{"*", "mark all", cPhos, true},
			{"m", "mode", cPhos, true},
		}
		if m.take.active && !m.take.wasHere {
			hints = append([]hint{{"esc", "go back", cPhos, true}}, hints...)
		}
		return hints, locked
	case tabSessions:
		return []hint{{"enter", "focus", cPhos, true}, {"r", "refresh", cPhos, true}, {"1–5", "tabs", cPhos, true}}, false
	case tabGrants:
		return []hint{{"c", "new", cPhos, true}, {"e", "edit", cPhos, true}, {"x", "set expiry", cPhos, true}, {"r", "revoke", cPhos, true}}, false
	case tabMode:
		return []hint{{"b", "bypass", cYellow, true}, {"l", "lockdown", cRed, true}, {"n", "normal", ink, true}}, false
	}
	if m.repeatsOn() {
		g := m.selectedRepeat()
		return []hint{{"↑↓", "move", cPhos, true}, {"g", "grant", header, g != nil && g.grantRefusal() == ""}, {"r", "refresh", cPhos, true}, {"f", "filter: " + m.activityFilter(), cPhos, true}}, false
	}
	return []hint{{"↑↓", "scroll", cPhos, true}, {"f", "filter: " + m.activityFilter(), cPhos, true}, {"R", "repeats", cPhos, true}, {"Home/End", "jump", cPhos, true}, {"read-only", "", cDim, true}}, false
}

func (m model) hintLine(hints []hint, locked bool) string {
	w := m.innerW()
	withWord := w >= singleColMinW
	sep := " · "
	if !withWord {
		sep = " "
	}
	right := cDim.Render("? help")
	if !withWord {
		right = cDim.Render("?")
	}
	for n := len(hints); n > 0; n-- {
		line := joinHints(hints[:n], locked, withWord, sep)
		if lipgloss.Width(line)+2+lipgloss.Width(right) <= w {
			return rightAlign(line, right, w)
		}
	}
	return padLine(joinHints(hints[:1], locked, false, sep), w)
}

func (m model) helpBody(w, h int) string {
	rows := [][2]string{
		{"1–5, tab, shift+tab", "switch tab (digits also cancel a prompt)"},
		{"m", "jump to Mode · L gcloud sign-in"},
		{"q", "quit (asks while requests are pending) · ctrl+c quits now"},
		{"", ""},
		{"Approvals", ""},
		{"j k ↑ ↓", "move · PgUp PgDn scroll the detail"},
		{"a  d", "approve · deny (ignored for 500ms after a change)"},
		{"A  Enter", "arm Allow Always · confirm"},
		{"g", "grant from this request"},
		{"space  *", "mark for batch deny · mark all or none · Esc clears"},
		{"", ""},
		{"Activity", "j k ↑ ↓ · home end · f filter · R repeats"},
		{"Repeats", "j k move · enter detail · g grant… · r refresh"},
		{"Grants", "c new · e edit · x set expiry · r revoke then Enter"},
		{"Sessions", "enter focus the pane · r refresh"},
		{"Mode", "b bypass · l lockdown · n normal"},
		{"Editor", "tab fields · ←/→ choices · enter next · ctrl+s submit · esc cancel"},
	}
	var out []string
	for _, r := range rows {
		out = append(out, cPhos.Render(padRight(r[0], 22))+ink.Render(r[1]))
	}
	return fitLines(strings.Join(out, "\n"), w, h)
}

func padRight(s string, n int) string {
	if gap := n - lipgloss.Width(s); gap > 0 {
		return s + strings.Repeat(" ", gap)
	}
	return s
}

type hint struct {
	key, word string
	style     lipgloss.Style
	on        bool
}

func (h hint) render(locked, withWord bool) string {
	style := h.style
	if locked || !h.on {
		style = cDim
	}
	if withWord {
		return style.Render(h.key) + cDim.Render(" "+h.word)
	}
	return style.Render(h.key)
}

func joinHints(hints []hint, locked, withWord bool, sep string) string {
	parts := make([]string, len(hints))
	for i, h := range hints {
		parts[i] = h.render(locked, withWord)
	}
	return strings.Join(parts, cDim.Render(sep))
}

func statusStyle(status string) lipgloss.Style {
	if sessionNeedsInput(status) {
		return cYellow
	}
	switch status {
	case "working", "running":
		return cCyan
	case "done":
		return cGreen
	default:
		return cDim
	}
}

func timeUntil(unixMilli int64) time.Duration {
	return time.UnixMilli(unixMilli).Sub(clock())
}
