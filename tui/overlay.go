package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

const (
	overlayGuard    = time.Second
	overlayIdleExit = 2 * time.Second
	confirmGap      = 300 * time.Millisecond
	overlayPlugin   = "agent.broker-approve"
	overlayEntry    = "overlay"
	liveEnv         = "BROKER_APPROVE_LIVE"
	lockPoll        = 250 * time.Millisecond
)

// dismissed lists the requests the user closed the overlay on. started is false
// when no overlay process ever ran.
type overlayClosedMsg struct {
	started   bool
	dismissed []int
}

type holdMsg int

// decisionHold is how long a, d or q must be the only key before it counts, so
// text typed into an overlay that just took focus cannot decide a request.
const decisionHold = 400 * time.Millisecond

const overlayStartWait = 5 * time.Second

var liveLock *os.File

func (h *herdr) overlay(sock string) tea.Cmd {
	if h == nil {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		h.failed.Store(true)
		return nil
	}
	return func() tea.Msg {
		return h.present(exe, sock)
	}
}

func (h *herdr) present(exe, sock string) (closed overlayClosedMsg) {
	lock, err := os.CreateTemp("", "broker-approve-*.lock")
	if err != nil {
		h.failed.Store(true)
		return
	}
	defer os.Remove(lock.Name())
	defer lock.Close()
	for _, placement := range [][]string{nil, {"--placement", "overlay"}} {
		if h.openOverlay(exe, sock, lock.Name(), placement) {
			if closed.started = awaitExit(lock, h.startWait); !closed.started {
				h.failed.Store(true)
			}
			closed.dismissed = readDismissed(lock)
			return
		}
	}
	h.failed.Store(true)
	return
}

func (h *herdr) openOverlay(exe, sock, lock string, placement []string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), herdrTimeout)
	defer cancel()
	args := append([]string{"plugin", "pane", "open", "--plugin", overlayPlugin, "--entrypoint", overlayEntry,
		"--env", "BROKER_APPROVE_BIN=" + exe, "--env", "BROKER_APPROVE_SOCKET=" + sock, "--env", liveEnv + "=" + lock}, placement...)
	cmd := exec.CommandContext(ctx, h.bin, args...)
	cmd.WaitDelay = time.Second
	return cmd.Run() == nil
}

func awaitExit(lock *os.File, startWait time.Duration) bool {
	startBy := time.Now().Add(startWait)
	for ; ; time.Sleep(lockPoll) {
		info, err := lock.Stat()
		started := err == nil && info.Size() > 0
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
			if started || time.Now().After(startBy) {
				return started
			}
		}
	}
}

// holdLiveLock is false when the overlay was already closed elsewhere. The lock
// is shared: one request can have an overlay in several sessions.
func holdLiveLock() bool {
	path := os.Getenv(liveEnv)
	if path == "" {
		return true
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0)
	if err != nil {
		return !os.IsNotExist(err)
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_SH) != nil {
		f.Close()
		return true
	}
	f.WriteString("\n")
	liveLock = f
	return true
}

// endOverlays removes the shared lock file, which closes the sibling overlays.
func endOverlays() {
	if liveLock != nil {
		os.Remove(liveLock.Name())
	}
}

func (m model) dismiss() (tea.Model, tea.Cmd) {
	if liveLock != nil {
		for _, r := range m.reqs {
			fmt.Fprintln(liveLock, r.RequestID)
		}
	}
	return m, tea.Quit
}

func readDismissed(lock *os.File) (ids []int) {
	raw, _ := io.ReadAll(io.NewSectionReader(lock, 0, 1<<20))
	for _, line := range strings.Fields(string(raw)) {
		if id, err := strconv.Atoi(line); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

func (m model) undismissed(ids []int) bool {
	return slices.ContainsFunc(m.reqs, func(r event) bool { return !slices.Contains(ids, r.RequestID) })
}

func (m *model) openOverlay() tea.Cmd {
	if m.overlayUp || inRex() {
		return nil
	}
	open := m.herdr.overlay(m.sock)
	m.overlayUp = open != nil
	return open
}

func (m *model) requireQuiet() {
	m.holdKey = ""
	m.disarm()
	m.opened = time.Now()
}

func (m *model) hold(key string, id int) tea.Cmd {
	m.holdSeq++
	m.holdKey, m.holdID = key, id
	seq := m.holdSeq
	return tea.Tick(decisionHold, func(time.Time) tea.Msg { return holdMsg(seq) })
}

func (m model) releaseHold(msg holdMsg) (tea.Model, tea.Cmd) {
	key := m.holdKey
	if key == "" || int(msg) != m.holdSeq {
		return m, nil
	}
	m.holdKey = ""
	if !m.overlay {
		return m.releaseRexKey()
	}
	if key == "q" {
		return m.dismiss()
	}
	r := m.selected()
	if r == nil || r.RequestID != m.holdID {
		return m, nil
	}
	if key == "d" {
		return m.decided("deny")
	}
	if m.clipped(r) {
		return m, nil
	}
	return m.decided("approve")
}

func closedElsewhere() bool {
	if liveLock == nil {
		return false
	}
	_, err := os.Stat(liveLock.Name())
	return os.IsNotExist(err)
}

func (m model) overlayDone() bool {
	return m.overlay && (closedElsewhere() || len(m.reqs) == 0 && (m.seen || time.Since(m.opened) > overlayIdleExit))
}

func (m *model) disarm() { m.armID, m.armDecision = 0, "" }

func (m model) decided(decision string) (tea.Model, tea.Cmd) {
	m.disarm()
	m.decide(decision)
	if m.overlayDone() {
		return m, tea.Quit
	}
	return m, nil
}

func (m model) overlayKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if time.Since(m.opened) < overlayGuard || m.holdKey != "" {
		if k.String() != "esc" || m.holdKey != "" {
			m.requireQuiet()
		}
		return m, nil
	}
	r := m.selected()
	key := k.String()
	if m.armDecision != "" && (r == nil || m.armID != r.RequestID) {
		m.disarm()
	}
	if m.armDecision != "" {
		switch key {
		case "enter":
			if m.clipped(r) {
				m.disarm()
			} else if time.Since(m.armedAt) >= confirmGap {
				return m.decided(m.armDecision)
			}
		case "esc":
			m.disarm()
		default:
			m.requireQuiet()
		}
		return m, nil
	}
	switch key {
	case "y", "n":
		m.requireQuiet()
		m.setFlash(flashInfo, retiredKeysNote)
	case "g":
		m.requireQuiet()
		m.setFlash(flashInfo, "grant from the main window")
	case "a", "d", "A":
		if r == nil || m.blocked(key) {
			return m, nil
		}
		switch {
		case key == "d":
			return m, m.hold(key, r.RequestID)
		case m.clipped(r):
		case key == "a":
			return m, m.hold(key, r.RequestID)
		default:
			m.armAlways()
		}
	case "esc":
		return m.dismiss()
	case "q":
		return m, m.hold(key, 0)
	case "up", "k":
		m.moveSel(-1)
	case "down", "j":
		m.moveSel(1)
	default:
		m.requireQuiet()
	}
	return m, nil
}

// overlayFields is the approvals detail grid with every row wrapped: the overlay
// never shortens a credential, role or reason.
func (m model) overlayFields(r *event) []fieldRow {
	rows := detailFields(*r, m.workspaceOf(r.Session))
	for i := range rows {
		rows[i].Value += rows[i].Suffix
		rows[i].Suffix, rows[i].Role, rows[i].Wrap = "", false, true
	}
	return rows
}

func (m model) overlayLive() bool {
	return m.conn != nil && !m.guarded() && m.holdKey == "" && time.Since(m.opened) >= overlayGuard
}

func (m model) overlayFoot(r *event, full, clipped bool) []string {
	w := m.innerW()
	var foot []string
	live := m.overlayLive()
	specs := []btnSpec{
		{"✓", "Approve", "a", colPass, live && !clipped},
		{"✗", "Deny", "d", colFail, live},
		{"»", "Always", "A", colAccent, live && !clipped && alwaysOffered(r)},
	}
	switch {
	case m.armDecision != "" && m.armID == r.RequestID && full:
		foot = m.armedLines(r, w)
	case m.armDecision != "" && m.armID == r.RequestID:
		// The compact card has no Always row, so the whole rule must be here.
		if clipped {
			return []string{padLine(cRed.Render("rule too long to show here · Esc cancel"), w)}
		}
		for _, line := range wrapKeep(alwaysInstallsText(cleanLine(r.AllowAlwaysRule)), w) {
			foot = append(foot, cYellow.Render(line))
		}
		return append(foot, padLine(cBold.Render("Enter")+cDim.Render(" confirm · Esc cancel"), w))
	case full:
		foot = buttonRow(specs, w)
	default:
		return []string{compactButtons(specs, w), padLine(m.overlayHint(clipped, false), w)}
	}
	for i := range foot {
		foot[i] = padLine(foot[i], w)
	}
	return append(foot, rule(w), padLine(m.overlayHint(clipped, true), w))
}

func (m model) overlayHead(r *event, full bool) []string {
	w := m.innerW()
	rows := m.overlayFields(r)
	head := []string{m.detailHeader(r, w), m.detailBar(r, w)}
	if full {
		right := cDim.Render(m.overlayPosition() + "  ")
		if m.conn != nil {
			right += cGreen.Render("●") + cDim.Render(" live")
		} else {
			right += cRed.Render("● offline")
		}
		head = append([]string{rightAlign(m.overlayBrand(), right, w), rule(w)}, head...)
	} else {
		rows = slices.DeleteFunc(rows, func(f fieldRow) bool {
			return f.Label == "Timeout" || f.Label == "Always" || (f.Value == "none" && f.Label != "Creds")
		})
	}
	head = append(head, strings.Split(strings.TrimRight(renderFieldGrid(rows, w), "\n"), "\n")...)
	if full {
		head = append(head, "")
	}
	return append(head, commandBlock(r, w)...)
}

func (m model) overlayBrand() string {
	return cYellow.Bold(true).Render("⚡") + cPhos.Bold(true).Render(" N O R M") + cDim.Render("  approval")
}

func (m model) overlayPosition() string {
	return fmt.Sprintf("%d/%d", m.selIndex()+1, len(m.reqs))
}

func (m model) overlayNeeds(r *event, full bool) int {
	return 2 + len(m.overlayHead(r, full)) + len(m.overlayFoot(r, full, false)) + min(1, len(diffLines(r, m.innerW())))
}

// clipped is true when the fields and the command do not all fit even in the
// compact form. A diff that does not fit is marked and does not block approval.
func (m model) clipped(r *event) bool {
	return m.overlayNeeds(r, false) > m.h
}

func (m model) overlayHint(clipped, full bool) string {
	switch {
	case m.flash != "":
		return m.flashLine(m.innerW())
	case m.holdKey == "a":
		return cGreen.Render("approving…")
	case m.holdKey == "d":
		return cRed.Render("denying…")
	case m.holdKey != "":
		return cDim.Render("closing…")
	case time.Since(m.opened) < overlayGuard:
		return cDim.Render("input ignored for a moment…")
	case clipped:
		return cRed.Render(truncate("too long to show in full here: d deny · esc dismiss", m.innerW()))
	}
	if !full {
		return cDim.Render(m.overlayPosition() + m.overlayMoves() + " · esc dismiss")
	}
	hints := []hint{{"a", "approve", cGreen, true}, {"d", "deny", cRed, true}, {"A", "always", cYellow, alwaysOffered(m.selected())}}
	if len(m.reqs) > 1 {
		hints = append(hints, hint{"j/k", "move", cPhos, true})
	}
	hints = append(hints, hint{"esc", "dismiss", cPhos, true})
	return joinHints(hints, !m.overlayLive(), true, " · ")
}

func (m model) overlayMoves() string {
	if len(m.reqs) > 1 {
		return " · j/k move"
	}
	return ""
}

func (m model) overlayView() string {
	w, h := m.innerW(), max(1, m.h-2)
	r := m.selected()
	if r == nil {
		return m.paint(m.frame(fitLines(m.overlayBrand()+"\n"+rule(w)+"\n"+cDim.Render("waiting…"), w, h)))
	}
	clipped := m.clipped(r)
	diff := diffLines(r, w)
	full := m.overlayNeeds(r, true) <= m.h
	body, foot := m.overlayHead(r, full), m.overlayFoot(r, full, clipped)
	room := max(1, h-len(foot))
	switch cut := room - len(body) - 1; {
	case len(body) > room:
		body = append(body[:room-1], cDim.Render("…"))
	case len(body)+len(diff) <= room:
		body = append(body, diff...)
	default:
		cut = max(0, cut)
		body = append(append(body, diff[:cut]...), cDim.Render(fmt.Sprintf("▼ %d more lines in the main window", len(diff)-max(1, cut))))
	}
	return m.paint(m.frame(fitLines(strings.Join(body, "\n"), w, room) + "\n" + strings.Join(foot, "\n")))
}
