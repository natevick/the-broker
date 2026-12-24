// broker-approve — terminal approval pane for the-broker.
//
// Runs AS THE BROKER USER (operator) and connects to the 0600 approval socket
// the agent (agent) cannot open, so approvals given here cannot be forged by the
// agent.
//
// Built in Go for two reasons that bit the Node version: a static binary needs
// no runtime on operator's non-interactive PATH, and with several agents pushing
// to different repos at once you need a navigable LIST with per-repo context,
// not a one-at-a-time prompt.
//
// Keys: tab / shift-tab or 1–5 switch Approvals · Sessions · Grants · Activity · Mode; m jumps to Mode; ? lists keys.
// Approvals: ↑/↓ (or k/j) · a approve · d deny · A arm allow-always (Enter confirms) · g grant · space mark · * mark all · PgUp/PgDn.
// Marks are for batch deny only. Every confirm prompt confirms with Enter only; Esc cancels and other keys are ignored.
// Layout, safety rules and the full key map are in docs/tui.md.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// ── wire protocol (line-delimited JSON from paneapproval.ts) ────────────────

// Resolved AWS identity. The alias is never shown alone — a profile named
// "-ro" can sit in front of a write role, and the account id is the fact.
type awsID struct {
	Profile   string `json:"profile"`
	AccountID string `json:"accountId"`
	RoleName  string `json:"roleName"`
	// STSMinted is false on a pending request. The broker mints after approval.
	STSMinted bool `json:"stsMinted,omitempty"`
}

type event struct {
	Type        string   `json:"type"` // "add" | "remove"
	RequestID   int      `json:"requestId"`
	Action      string   `json:"action"`
	Reason      string   `json:"reason"`
	Details     string   `json:"details"`
	Credentials []string `json:"credentials"`
	Context     string   `json:"context"` // e.g. "globex/admin"
	Profile     string   `json:"profile"`
	Cwd         string   `json:"cwd"`
	AWS         *awsID   `json:"aws"`       // nil unless AWS creds are being injected
	ExpiresAt   int64    `json:"expiresAt"` // unix ms
	TimeoutMs   int64    `json:"timeoutMs"` // original window, for the countdown bar
	ID          int      `json:"id"`        // remove
	By          string   `json:"by"`        // remove
	Argv        []string `json:"argv"`
	Grantable   bool     `json:"grantable"`
	Root        bool     `json:"root"`
	// Set when Allow Always will not install a rule. Empty when it will.
	AllowAlwaysNote string `json:"allowAlwaysNote"`
	// The rule Allow Always will install. Empty when it will not.
	AllowAlwaysRule string `json:"allowAlwaysRule"`
	// Claimed session label. The broker keeps the pid.
	Session *approvalSession `json:"session,omitempty"`
}

// approvalSession is the label on an add frame. It is not the kernel identity.
type approvalSession struct {
	ID        string `json:"id,omitempty"`
	Status    string `json:"status"`
	HerdrPane string `json:"herdrPane,omitempty"`
	// Claims is the caller's claimed id, set only when it is not this session.
	Claims string `json:"claims,omitempty"`
}

type (
	addMsg    event
	removeMsg struct {
		id int
		by string
	}
	connMsg        struct{ conn net.Conn }
	errMsg         struct{ err error }
	tickMsg        time.Time
	retryMsg       struct{}
	sessionTickMsg time.Time
)

var sessionBackoff = []time.Duration{5 * time.Second, 30 * time.Second, time.Minute}

func sessionDelay(failures int) time.Duration {
	return sessionBackoff[min(failures, len(sessionBackoff)-1)]
}

func sessionTick(failures int) tea.Cmd {
	return tea.Tick(sessionDelay(failures), func(t time.Time) tea.Msg { return sessionTickMsg(t) })
}

var redialDelays = []time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second}

func redialDelay(attempt int) time.Duration {
	return redialDelays[min(attempt, len(redialDelays)-1)]
}

// Styles live in style.go (One Dark). Each repo still gets a stable colour so
// concurrent pushes are distinguishable without reading every command.

func ctxStyle(s string) lipgloss.Style {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s))
	return base.Foreground(lipgloss.Color(ctxPalette[int(h.Sum32())%len(ctxPalette)]))
}

// truncate clips to a VISUAL width. len() counts bytes, and these actions carry
// emoji and em-dashes — that mismatch is what pushed rows past the pane edge.
func truncate(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if n < 2 {
		return ""
	}
	if lipgloss.Width(s) <= n {
		return s
	}
	out := []rune{}
	for _, r := range s {
		if lipgloss.Width(string(out)+string(r)) > n-1 {
			break
		}
		out = append(out, r)
	}
	return string(out) + "…"
}

// truncateTail keeps the END of a string. IAM role names in one org share a
// long prefix and differ only in the suffix, so clipping the right-hand side
// turns CorpEngineeringReadOnly and CorpEngineeringAccess into the same glyphs.
func truncateTail(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if n < 2 {
		return ""
	}
	if lipgloss.Width(s) <= n {
		return s
	}
	runes := []rune(s)
	out := []rune{}
	for i := len(runes) - 1; i >= 0; i-- {
		if lipgloss.Width(string(runes[i])+string(out)) > n-1 {
			break
		}
		out = append([]rune{runes[i]}, out...)
	}
	return "…" + string(out)
}

// wrap word-wraps to a visual width (lipgloss handles wide runes correctly).
func wrap(s string, n int) string {
	if n < 4 {
		return s
	}
	return base.Width(n).Render(s)
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// ── model ───────────────────────────────────────────────────────────────────

type model struct {
	sock     string
	conn     net.Conn
	reqs     []event
	selID    int
	marks    map[int]bool
	vp       viewport.Model
	vpID     int
	cmdFrom  int
	cmdTo    int
	w, h     int
	log      []string // recent decisions, shown when nothing is pending
	quitting bool
	herdr    *herdr

	overlay     bool
	overlayUp   bool
	seen        bool
	opened      time.Time
	armID       int
	armDecision string
	armedAt     time.Time
	holdKey     string
	holdID      int
	holdSeq     int
	reopened    bool
	take        takeover
	focused     bool
	lastInput   time.Time
	keyAt       time.Time
	heldKey     tea.KeyMsg
	rex         bool
	asked       map[int]bool
	connAt      time.Time
	guardUntil  time.Time
	lastKey     string
	lastKeyAt   time.Time

	tab               int
	grants            []grant
	gcursor           int
	gdetail           bool
	confirmRevoke     string
	editor            *editor
	activity          []string
	acursor           int
	apinned           bool
	afilter           int
	modeName          string
	modeExp           *int64
	modeArm           bool
	modeWant          string // "bypass" or "normal" while modeArm is set
	confirmQuit       bool
	confirmDenyMarked bool
	helpOn            bool
	modeInput         field
	modeReady         bool
	flash             string
	flashKind         flashKind
	flashAt           time.Time
	shownID           int
	shownRev          int
	reqRev            int
	wasVisible        bool
	offlineSince      time.Time
	redials           int
	sessions          []paneSession
	scursor           int
	sessErr           string
	sessBusy          bool
	sessTicked        bool
	sessFails         int
	runSess           sessionRunner
	ref               int
	repeats           repeatsState
	login             *signIn
}

func (m model) Init() tea.Cmd {
	if m.overlay {
		return tea.Batch(dial(m.sock), overlayTick())
	}
	return tea.Batch(dial(m.sock), tick(), m.loadSessions(), sessionTick(0))
}

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// overlayTick is faster so the buttons light up when the input guard ends.
func overlayTick() tea.Cmd {
	return tea.Tick(lockPoll, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// dial connects and streams events. The read loop lives in its own goroutine
// feeding the Bubble Tea program via the returned channel-backed Cmds.
func dial(path string) tea.Cmd {
	return func() tea.Msg {
		c, err := net.Dial("unix", path)
		if err != nil {
			return errMsg{err}
		}
		return connMsg{c}
	}
}

func readNext(c net.Conn, r *bufio.Reader) tea.Cmd {
	return func() tea.Msg {
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return errMsg{err}
			}
			if msg := decodeWire(strings.TrimSpace(line)); msg != nil {
				return msg
			}
		}
	}
}

func shortID(id int, pending []event) string {
	full := strconv.Itoa(id)
	for n := 3; n < len(full); n++ {
		suffix := full[len(full)-n:]
		unique := true
		for _, r := range pending {
			if r.RequestID != id && strings.HasSuffix(strconv.Itoa(r.RequestID), suffix) {
				unique = false
				break
			}
		}
		if unique {
			return "#" + suffix
		}
	}
	return "#" + full
}

func (m model) shortID(id int) string { return shortID(id, m.reqs) }

func (m *model) selIndex() int {
	for i, r := range m.reqs {
		if r.RequestID == m.selID {
			return i
		}
	}
	return -1
}

func (m *model) selected() *event {
	if i := m.selIndex(); i >= 0 {
		return &m.reqs[i]
	}
	return nil
}

func (m *model) moveSel(delta int) {
	i := m.selIndex() + delta
	if i >= 0 && i < len(m.reqs) {
		m.clearFlash()
		m.selID = m.reqs[i].RequestID
		m.shownID = m.selID
		m.resize()
	}
}

const (
	guardFor  = 500 * time.Millisecond
	repeatGap = 150 * time.Millisecond
)

const (
	retiredKeysNote = "approve is now a, deny is d"
	offlineNote     = "✗ offline: not sent, waiting for the broker"
)

func (m *model) guard() { m.guardUntil = clock().Add(guardFor) }

func (m model) guarded() bool { return m.quiet() || clock().Before(m.guardUntil) }

func (m *model) blocked(key string) bool {
	now := clock()
	repeat := key == m.lastKey && now.Sub(m.lastKeyAt) < repeatGap
	m.lastKey, m.lastKeyAt = key, now
	if repeat {
		m.guard()
	}
	return repeat || m.guarded()
}

func (m *model) decide(decision string) tea.Cmd {
	r := m.selected()
	if r == nil {
		return nil
	}
	cp := *r
	m.send(&cp, decision)
	return nil
}

func (m *model) send(r *event, decision string) bool {
	if m.conn == nil {
		m.setFlash(flashErr, offlineNote)
		return false
	}
	if decision == "always" && !alwaysOffered(r) {
		m.setFlash(flashInfo, alwaysRefusal(r))
		return false
	}
	if decision != "deny" && m.commandCut() {
		m.setFlash(flashErr, cutRefusal)
		return false
	}
	payload, _ := json.Marshal(map[string]any{"id": r.RequestID, "decision": decision})
	if _, err := m.conn.Write(append(payload, '\n')); err != nil {
		m.setFlash(flashErr, offlineNote)
		return false
	}
	label := map[string]string{
		"approve": cGreen.Render("✓ approved"),
		"deny":    cRed.Render("✗ denied"),
		"always":  alwaysLabel(r),
	}[decision]
	id := m.shortID(r.RequestID)
	m.note(fmt.Sprintf("%s %s %s", id, label, cDim.Render(cleanLine(r.Context))))
	m.setFlash(decisionKind(decision), decisionFlash(id, r, decision))
	m.guard()
	m.drop(r.RequestID)
	return true
}

func removedBy(by string) string {
	if by == "timeout" {
		return "expired, not approved"
	}
	return "handled on " + cleanLine(by)
}

func decisionKind(decision string) flashKind {
	if decision == "deny" {
		return flashErr
	}
	return flashOK
}

func decisionFlash(id string, r *event, decision string) string {
	cmd := truncate(commandText(r), 48)
	switch decision {
	case "deny":
		return fmt.Sprintf("✗ denied %s %s", id, cmd)
	case "always":
		return fmt.Sprintf("✓ approved %s %s + always", id, cmd)
	}
	return fmt.Sprintf("✓ approved %s %s", id, cmd)
}

func alwaysOffered(r *event) bool {
	return !r.Root && len(r.Credentials) == 0 && r.AWS == nil &&
		cleanLine(r.AllowAlwaysNote) == "" && cleanLine(r.AllowAlwaysRule) != ""
}

func alwaysRefusal(r *event) string {
	switch {
	case r.Root:
		return "Always is not available for root requests"
	case cleanLine(r.AllowAlwaysNote) != "":
		return "Always refused: " + cleanLine(r.AllowAlwaysNote)
	case len(r.Credentials) > 0 || r.AWS != nil:
		return "Always is not available for credentialed or AWS requests"
	}
	return "Always is not available for this command"
}

func (m *model) armAlways() {
	r := m.selected()
	if r == nil {
		return
	}
	if !alwaysOffered(r) {
		m.setFlash(flashInfo, alwaysRefusal(r))
		return
	}
	if m.commandCut() {
		m.setFlash(flashErr, cutRefusal)
		return
	}
	m.armID, m.armDecision, m.armedAt = r.RequestID, "always", time.Now()
}

// Plain sentence for the decision log. Lipgloss wraps the colored label, so
// tests read this.
func alwaysSentence(r *event) string {
	if rule := cleanLine(r.AllowAlwaysRule); rule != "" {
		return "Allow Always installed: " + rule
	}
	return ""
}

// Shown in the detail pane and the overlay before the keypress.
func alwaysInstallsText(rule string) string {
	return "Allow Always installs: " + rule
}

// The overlay has one line for the reason. Past 60 characters the text is
// clipped, same as a refusal note.
func clipAlwaysText(s string) string {
	if len(s) > 60 {
		return s[:57] + "..."
	}
	return s
}

// The wire decision stays "always". The label names the rule.
func alwaysLabel(r *event) string {
	if cleanLine(r.AllowAlwaysRule) != "" {
		return cGreen.Render("✓ approved") + cDim.Render(" — "+alwaysSentence(r))
	}
	return cGreen.Render("✓ approved") + cDim.Render(" + allowlisted")
}

func (m *model) note(s string) {
	m.log = append(m.log, fmt.Sprintf("%s %s", cDim.Render(time.Now().Format("15:04")), s))
	if len(m.log) > 8 {
		m.log = m.log[len(m.log)-8:]
	}
}

func (m *model) drop(id int) {
	at := -1
	for i, r := range m.reqs {
		if r.RequestID == id {
			at = i
			m.reqs = append(m.reqs[:i], m.reqs[i+1:]...)
			m.reqRev++
			break
		}
	}
	if id == m.armID {
		m.disarm()
	}
	if m.marks[id] {
		m.unmark(id)
	}
	if len(m.marks) == 0 {
		m.confirmDenyMarked = false
	}
	if at >= 0 && id == m.selID {
		m.guard()
		m.selID = 0
		if len(m.reqs) > 0 {
			m.selID = m.reqs[min(at, len(m.reqs)-1)].RequestID
		}
	}
	m.herdr.sync(m.reqs)
	if len(m.reqs) > 0 && (m.overlay || m.take.active) {
		m.opened = time.Now()
	}
	m.resize()
}

// Box geometry: the whole pane is wrapped in a border (2 cols/rows) plus one
// column of padding each side. Everything inside is sized off innerW/innerH so
// a resized sidebar reflows instead of overflowing.
func (m model) innerW() int { return max(16, m.w-4) }
func (m model) innerH() int { return max(6, m.h-2) }

// resize recomputes the detail viewport for the current terminal + queue depth
// (the list grows downward, so the viewport has to give ground).
func (m *model) resize() {
	m.sizeEditor()
	m.syncDetail()
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.update(msg)
	shown := next.(model)
	shown.syncShown()
	shown.syncDetail()
	if back := shown.settle(); back != nil {
		cmd = tea.Batch(cmd, back)
	}
	return shown, cmd
}

func (m *model) setSessions(rows []paneSession) {
	var keep *paneSession
	if p := m.selectedSession(); p != nil {
		cp := *p
		keep = &cp
	}
	m.sessions = groupSessions(rows)
	for i, p := range m.sessions {
		if keep != nil && p.Machine == keep.Machine && p.PaneID == keep.PaneID {
			m.scursor = i
		}
	}
	m.clampSessions()
}

func (m *model) syncShown() {
	visible := m.tab == tabApprovals && m.editor == nil && !m.helpOn && !m.signInOpen()
	if visible {
		if m.selID != m.shownID || (!m.wasVisible && m.reqRev != m.shownRev) {
			m.guard()
		}
		m.shownID, m.shownRev = m.selID, m.reqRev
	}
	m.wasVisible = visible
}

func (m model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := focusReport(msg).(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.resize()

	case tea.KeyMsg:
		if m.overlay {
			return m.overlayKey(msg)
		}
		if m.rex {
			return m.rexKey(msg)
		}
		return m.handleKey(msg)

	case connMsg:
		m.conn, m.connAt = msg.conn, time.Now()
		m.offlineSince, m.redials = time.Time{}, 0
		m.reqs, m.selID, m.marks = nil, 0, nil
		m.reqRev++
		m.activity, m.acursor, m.apinned = nil, 0, false
		m.endSignIn()
		m.clearPrompts()
		m.herdr.sync(m.reqs)
		m.resize()
		// ONE reader for the life of the connection — a second bufio.Reader on the
		// same conn would strand whatever the first had already buffered.
		reader = bufio.NewReader(msg.conn)
		m.note(cDim.Render("connected"))
		m.repeats.busy = false
		if !m.overlay {
			m.subscribe()
			if m.repeatsVisible() {
				m.requestRepeats()
			}
		}
		return m, readNextFrom(msg.conn)

	case addMsg:
		m.reqs = append(m.reqs, event(msg))
		m.reqRev++
		if m.selIndex() < 0 {
			m.selID = msg.RequestID
			m.guard()
		}
		m.resize()
		m.seen = true
		m.herdr.sync(m.reqs)
		m.reopened = false
		if m.holdKey == "q" {
			m.holdKey = ""
		}
		return m, tea.Batch(readNextFrom(m.conn), bell(), m.openOverlay(), m.takeOver(msg.RequestID))

	case overlayClosedMsg:
		m.overlayUp = false
		if msg.started && !m.reopened && m.undismissed(msg.dismissed) {
			m.reopened = true
			return m, m.openOverlay()
		}
		return m, nil

	case holdMsg:
		return m.releaseHold(msg)

	case tea.FocusMsg:
		if m.overlay {
			m.requireQuiet()
		} else {
			m.focusIn()
		}
		return m, nil

	case tea.BlurMsg:
		m.focusOut()
		return m, nil

	case shownMsg:
		m.shown(msg)
		return m, nil

	case removeMsg:
		if msg.by != "pane" {
			m.note(fmt.Sprintf("%s %s", m.shortID(msg.id), cDim.Render(removedBy(msg.by))))
		}
		m.decidedElsewhere(msg.id, msg.by)
		m.drop(msg.id)
		if m.overlayDone() {
			return m, tea.Quit
		}
		return m, readNextFrom(m.conn)

	case errMsg:
		if m.overlay {
			return m, tea.Quit
		}
		if m.conn != nil {
			_ = m.conn.Close()
		}
		m.conn, reader = nil, nil
		if m.offlineSince.IsZero() {
			m.offlineSince = clock()
		}
		delay := redialDelay(m.redials)
		m.redials++
		return m, tea.Tick(delay, func(time.Time) tea.Msg { return retryMsg{} })

	case retryMsg:
		return m, dial(m.sock)

	case grantResultMsg:
		m.applyGrantResult(msg)
		return m, readNextFrom(m.conn)

	case grantsBroadcastMsg:
		m.setGrants(msg.Grants)
		return m, readNextFrom(m.conn)

	case activityLineMsg:
		m.activity = append(m.activity, msg.line)
		if len(m.activity) > 500 {
			m.activity = m.activity[len(m.activity)-500:]
		}
		return m, readNextFrom(m.conn)

	case repeatsResultMsg:
		m.applyRepeats(msg)
		return m, readNextFrom(m.conn)

	case signInLinksMsg:
		ring := m.applySignInLinks(msg)
		return m, tea.Batch(readNextFrom(m.conn), ring)

	case signInResultMsg:
		m.applySignInResult(msg)
		return m, readNextFrom(m.conn)

	case modeStatusMsg:
		m.applyMode(msg)
		return m, readNextFrom(m.conn)

	case flashMsg:
		m.setFlash(flashErr, msg.text)
		return m, readNextFrom(m.conn)

	case sessionTickMsg:
		load := m.loadSessions()
		if m.sessBusy || load == nil {
			return m, sessionTick(m.sessFails)
		}
		m.sessBusy, m.sessTicked = true, true
		return m, load

	case sessionsMsg:
		m.sessBusy = false
		if msg.err != nil {
			m.sessFails++
			m.sessErr = msg.err.Error()
		} else {
			m.sessFails = 0
			m.sessErr = ""
			m.setSessions(msg.rows)
		}
		if m.sessTicked {
			m.sessTicked = false
			return m, sessionTick(m.sessFails)
		}
		return m, nil

	case focusDoneMsg:
		if msg.err != nil {
			m.setFlash(flashErr, msg.err.Error())
		} else {
			m.setFlash(flashOK, "✓ focused "+cleanLine(msg.pane))
		}
		return m, nil

	case tickMsg:
		if m.flash != "" && clock().Sub(m.flashAt) >= flashFor {
			m.clearFlash()
		}
		if m.herdr.takeFailure() {
			m.note(cDim.Render("herdr signal failed"))
		}
		// expire anything past its deadline so the list can't go stale
		for _, r := range append([]event{}, m.reqs...) {
			if r.ExpiresAt > 0 && clock().UnixMilli() > r.ExpiresAt {
				m.note(fmt.Sprintf("%s %s", m.shortID(r.RequestID), cDim.Render("expired")))
				m.drop(r.RequestID)
			}
		}
		if m.login != nil && !m.login.expiresAt.IsZero() && clock().After(m.login.expiresAt) {
			m.endSignIn()
		}
		if m.modeName == "bypass" && m.modeExp != nil && clock().UnixMilli() > *m.modeExp {
			m.modeName = "normal"
			m.modeExp = nil
			if !m.overlay && m.conn != nil {
				m.writeJSON(map[string]any{"type": "mode.get", "ref": m.nextRef()})
			}
		}
		if m.overlayDone() {
			return m, tea.Quit
		}
		if m.overlay {
			return m, overlayTick()
		}
		return m, tick()
	}
	return m, nil
}

// reader is the single bufio.Reader for the current connection (set in connMsg).
// readNextFrom re-arms the read after each event so the stream keeps flowing.
var reader *bufio.Reader

func readNextFrom(c net.Conn) tea.Cmd {
	if c == nil || reader == nil {
		return nil
	}
	return readNext(c, reader)
}

func bell() tea.Cmd {
	return func() tea.Msg { fmt.Print("\a"); return nil }
}

func (m model) View() string {
	if m.quitting {
		return ""
	}
	if m.overlay {
		return m.overlayView()
	}
	return m.paint(m.screen())
}

// paint fills the whole window with the One Dark background so nothing of the
// terminal's own theme shows around or between the frame's cells.
func (m model) paint(s string) string {
	if m.w <= 0 || m.h <= 0 {
		return s
	}
	return lipgloss.Place(m.w, m.h, lipgloss.Left, lipgloss.Top, s,
		lipgloss.WithWhitespaceBackground(colBg))
}

func newApp(sock string, overlay bool, h *herdr) model {
	m := model{sock: sock, vp: viewport.New(60, 10), w: 60, h: 20, herdr: h, overlay: overlay, opened: time.Now(), runSess: newSessions(),
		rex: inRex() && !overlay, asked: map[int]bool{}}
	m.guard()
	return m
}

func programOptions(overlay bool) []tea.ProgramOption {
	opts := []tea.ProgramOption{tea.WithAltScreen()}
	if overlay || inRex() {
		opts = append(opts, tea.WithReportFocus())
	}
	return opts
}

func main() {
	sock := os.Getenv("BROKER_APPROVE_SOCKET")
	if sock == "" {
		sock = "/run/the-broker/approve.sock"
	}
	overlay := len(os.Args) > 1 && os.Args[1] == "--overlay"
	exe, _ := os.Executable()
	panelBranding = loadBranding(siteConfigPaths(os.Getenv, exe))
	var h *herdr
	if !overlay {
		h = newHerdr()
	}
	if overlay && !holdLiveLock() {
		return
	}
	if !overlay {
		startTakeLog()
	}
	prog := tea.NewProgram(newApp(sock, overlay, h), programOptions(overlay)...)
	if overlay {
		hup := make(chan os.Signal, 1)
		signal.Notify(hup, syscall.SIGHUP)
		go func() {
			<-hup
			endOverlays()
			os.Exit(0)
		}()
	}
	_, err := prog.Run()
	if overlay {
		endOverlays()
	}
	h.close()
	if err != nil {
		fmt.Fprintln(os.Stderr, "broker-approve:", err)
		os.Exit(1)
	}
}
