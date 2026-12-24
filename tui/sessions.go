package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/lipgloss"
)

// herdrTokenRefused is the flash and the error when a pane id or machine
// label would be a flag or a terminal control on the herdr command line.
const herdrTokenRefused = "refusing a pane id or machine label that starts with '-' or contains a control character"

// badHerdrToken is true when s, or s after display cleaning, would be read
// as a flag or still carries a control or format character. Empty is local.
func badHerdrToken(s string) bool {
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "-") || strings.HasPrefix(cleanLine(s), "-") {
		return true
	}
	return tokenHasControlOrFormat(s) || cleanLine(s) != s
}

// paneSession is one herdr agent pane. Machine is empty for this host.
type paneSession struct {
	Machine     string
	Workspace   string
	WorkspaceID string
	PaneID      string
	Agent       string
	Status      string
	Title       string
}

type sessionRunner interface {
	List() ([]paneSession, error)
	Focus(paneSession) error
}

type nopSessions struct{}

func (nopSessions) List() ([]paneSession, error) { return nil, nil }
func (nopSessions) Focus(paneSession) error      { return nil }

type sessionsMsg struct {
	rows []paneSession
	err  error
}

type focusDoneMsg struct {
	pane string
	err  error
}

// herdrSessions lists agent panes and jumps to one.
// `herdr pane focus` only moves to a neighbor (`--direction` is required), so
// the jump uses `herdr agent focus <pane-id>`, the CLI for the agent.focus API.
type herdrSessions struct {
	bin string
	run func(args ...string) ([]byte, error)
}

var errNoMultiplexer = errors.New("no sessions to show: this is not a rex terminal (REX_BLOCK is not set), and herdr is not installed")

func (h herdrSessions) exec(args ...string) ([]byte, error) {
	if h.run != nil {
		return h.run(args...)
	}
	bin := h.bin
	if bin == "" {
		bin = "herdr"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			return nil, fmt.Errorf("%s", strings.TrimSpace(string(ee.Stderr)))
		}
		if h.bin == "" && errors.Is(err, exec.ErrNotFound) {
			return nil, errNoMultiplexer
		}
		return nil, err
	}
	return out, nil
}

func (h herdrSessions) List() ([]paneSession, error) {
	local, err := h.listMachine("")
	if err != nil {
		return nil, err
	}
	raw, err := h.exec("machine", "list", "--json")
	if err != nil {
		return local, nil
	}
	rows := local
	for _, label := range parseMachines(raw) {
		more, err := h.listMachine(label)
		if err != nil {
			continue
		}
		rows = append(rows, more...)
	}
	return rows, nil
}

func (h herdrSessions) listMachine(machine string) ([]paneSession, error) {
	if badHerdrToken(machine) {
		return nil, errors.New(herdrTokenRefused)
	}
	agents, err := h.exec(withMachine(machine, "agent", "list")...)
	if err != nil {
		return nil, err
	}
	wsOut, _ := h.exec(withMachine(machine, "workspace", "list")...)
	return parseAgents(agents, machine, parseWorkspaces(wsOut)), nil
}

func (h herdrSessions) Focus(s paneSession) error {
	if badHerdrToken(s.Machine) || badHerdrToken(s.PaneID) {
		return errors.New(herdrTokenRefused)
	}
	_, err := h.exec(focusArgs(s)...)
	return err
}

func withMachine(machine string, args ...string) []string {
	if machine == "" {
		return args
	}
	return append([]string{"--machine", machine}, args...)
}

func focusArgs(s paneSession) []string {
	return withMachine(s.Machine, "agent", "focus", s.PaneID)
}

func parseMachines(out []byte) []string {
	out = []byte(strings.TrimSpace(string(out)))
	if len(out) == 0 || string(out) == "[]" || string(out) == "null" {
		return nil
	}
	var objs []struct {
		Label   string `json:"label"`
		Name    string `json:"name"`
		ID      string `json:"id"`
		Enabled *bool  `json:"enabled"`
	}
	if json.Unmarshal(out, &objs) == nil && len(objs) > 0 {
		var labels []string
		for _, o := range objs {
			if o.Enabled != nil && !*o.Enabled {
				continue
			}
			label := o.Label
			if label == "" {
				label = o.Name
			}
			if label == "" {
				label = o.ID
			}
			if label != "" && !badHerdrToken(label) {
				labels = append(labels, label)
			}
		}
		return labels
	}
	var strs []string
	if json.Unmarshal(out, &strs) == nil {
		var labels []string
		for _, s := range strs {
			if !badHerdrToken(s) {
				labels = append(labels, s)
			}
		}
		return labels
	}
	return nil
}

type agentJSON struct {
	Agent       string `json:"agent"`
	Status      string `json:"agent_status"`
	PaneID      string `json:"pane_id"`
	WorkspaceID string `json:"workspace_id"`
	Title       string `json:"terminal_title_stripped"`
}

func parseAgents(out []byte, machine string, workspaces map[string]string) []paneSession {
	var wrap struct {
		Result struct {
			Agents []agentJSON `json:"agents"`
		} `json:"result"`
		Agents []agentJSON `json:"agents"`
	}
	if json.Unmarshal(out, &wrap) != nil {
		return nil
	}
	src := wrap.Result.Agents
	if len(src) == 0 {
		src = wrap.Agents
	}
	rows := make([]paneSession, 0, len(src))
	for _, a := range src {
		if a.PaneID == "" || badHerdrToken(machine) || badHerdrToken(a.PaneID) {
			continue
		}
		label := workspaces[a.WorkspaceID]
		if label == "" {
			label = a.WorkspaceID
		}
		rows = append(rows, paneSession{
			Machine: machine, Workspace: label, WorkspaceID: a.WorkspaceID,
			PaneID: a.PaneID, Agent: a.Agent, Status: a.Status, Title: a.Title,
		})
	}
	return rows
}

func parseWorkspaces(out []byte) map[string]string {
	labels := map[string]string{}
	var wrap struct {
		Result struct {
			Workspaces []struct {
				ID    string `json:"workspace_id"`
				Label string `json:"label"`
			} `json:"workspaces"`
		} `json:"result"`
	}
	if json.Unmarshal(out, &wrap) != nil {
		return labels
	}
	for _, w := range wrap.Result.Workspaces {
		if w.ID != "" && w.Label != "" {
			labels[w.ID] = w.Label
		}
	}
	return labels
}

func stripSpinner(title string) string {
	runes := []rune(cleanLine(title))
	i := 0
	for i < len(runes) && unicode.Is(unicode.So, runes[i]) {
		i++
	}
	if i > 0 && i < len(runes) && runes[i] == ' ' {
		return strings.TrimSpace(string(runes[i:]))
	}
	return strings.TrimSpace(string(runes))
}

func paneHeadline(p paneSession) string {
	for _, s := range []string{p.Workspace, stripSpinner(p.Title), p.PaneID} {
		if s = cleanLine(s); s != "" {
			return s
		}
	}
	return "pane"
}

func groupSessions(rows []paneSession) []paneSession {
	var order []string
	groups := map[string][]paneSession{}
	for _, p := range rows {
		if _, seen := groups[p.Machine]; !seen {
			order = append(order, p.Machine)
		}
		groups[p.Machine] = append(groups[p.Machine], p)
	}
	sort.SliceStable(order, func(i, j int) bool { return order[i] == "" && order[j] != "" })
	out := make([]paneSession, 0, len(rows))
	for _, machine := range order {
		out = append(out, groups[machine]...)
	}
	return out
}

func machineLabel(machine string) string {
	if machine == "" {
		return "LOCAL"
	}
	return strings.ToUpper(cleanLine(machine))
}

func stateWord(status string) (string, lipgloss.Style) {
	status = cleanLine(status)
	if sessionNeedsInput(status) {
		return "needs you", cYellow
	}
	return status, statusStyle(status)
}

func (m model) pendingFor(p paneSession) int {
	if p.Machine != "" {
		return 0
	}
	n := 0
	for _, r := range m.reqs {
		if r.Session != nil && cleanLine(r.Session.HerdrPane) == cleanLine(p.PaneID) {
			n++
		}
	}
	return n
}

func (m model) sessionRow(i int, w, lines int) []string {
	p := m.sessions[i]
	selected := i == m.scursor
	bar := spaces(1)
	headStyle := cBold
	if selected {
		bar, headStyle = cPhos.Render("▌"), cSel
	}
	word, wordStyle := stateWord(p.Status)
	badge := ""
	if n := m.pendingFor(p); n > 0 {
		badge = pill(strconv.Itoa(n)+" pending", colBadge)
	}
	head := bar + headStyle.Render(paneHeadline(p))
	if lines == 1 {
		return []string{rightAlign(head, wordStyle.Render(word), w)}
	}
	sub := stripSpinner(p.Title)
	if sub == "" {
		sub = cleanLine(p.Agent)
	}
	second := bar + cDim.Render(sub+" · "+cleanLine(p.PaneID))
	return []string{rightAlign(head, badge, w), rightAlign(second, wordStyle.Render(word), w)}
}

func (m model) sessionLines(w, rowH int) (lines []string, selFrom, selTo int) {
	count := map[string]int{}
	for _, p := range m.sessions {
		count[p.Machine]++
	}
	last := "\x00"
	for i, p := range m.sessions {
		if p.Machine != last {
			last = p.Machine
			lines = append(lines, cPhos.Render("#")+spaces(1)+cBold.Render(machineLabel(p.Machine))+cDim.Render(" "+strconv.Itoa(count[p.Machine])))
		}
		if i == m.scursor {
			selFrom = len(lines)
		}
		lines = append(lines, m.sessionRow(i, w, rowH)...)
		if i == m.scursor {
			selTo = len(lines)
		}
	}
	return lines, selFrom, selTo
}

func windowLines(lines []string, selFrom, selTo, h, w int) []string {
	if len(lines) <= h {
		return lines
	}
	span := selTo - selFrom
	off := clamp(selFrom-(h-span)/2, 0, len(lines)-h)
	for range 3 {
		top, bottom := 0, 0
		if off > 0 {
			top = 1
		}
		if off+h < len(lines) {
			bottom = 1
		}
		switch {
		case selFrom < off+top:
			off = max(0, selFrom-1)
		case selTo > off+h-bottom:
			off = min(len(lines)-h, selTo-h+1)
		}
	}
	out := append([]string{}, lines[off:off+h]...)
	if off > 0 {
		out[0] = cDim.Render(truncate("▲ more", w))
	}
	if off+h < len(lines) {
		out[h-1] = cDim.Render(truncate("▼ more", w))
	}
	return out
}

func (m model) sessionsList(w, h int) string {
	rowH := 2
	if m.layout() == layoutNarrow {
		rowH = 1
	}
	var head []string
	if m.sessErr != "" {
		head = append(head, cRed.Render(truncate(cleanLine(m.sessErr), w)))
	}
	if len(m.sessions) == 0 {
		if m.sessErr == "" {
			head = append(head, cDim.Render("no agent panes"))
		}
		return strings.Join(head, "\n")
	}
	lines, from, to := m.sessionLines(w, rowH)
	return strings.Join(append(head, windowLines(lines, from, to, max(1, h-len(head)), w)...), "\n")
}

func (m model) sessionsBody(w, h int) string {
	if m.layout() != layoutTwoPane {
		return fitLines(m.sessionsList(w, h), w, h)
	}
	lw := listWidth(w)
	rw := w - lw - 3
	return joinPanes(m.sessionsList(lw, h), m.sessionDetail(m.selectedSession(), rw, h), lw, rw, h)
}

func (m model) skipsApproval(p paneSession) []grant {
	ids := map[string]bool{}
	for _, r := range m.reqs {
		if r.Session != nil && p.Machine == "" && cleanLine(r.Session.HerdrPane) == cleanLine(p.PaneID) {
			ids[cleanLine(r.Session.ID)] = true
		}
	}
	var out []grant
	for _, g := range m.grants {
		if left, finite := grantLeft(g, clock()); finite && left <= 0 {
			continue
		}
		if !g.Session.Pinned || ids[cleanLine(g.Session.Label)] {
			out = append(out, g)
		}
	}
	return out
}

func (m model) sessionDetail(p *paneSession, w, h int) string {
	if p == nil {
		return cDim.Render("no pane selected")
	}
	word, _ := stateWord(p.Status)
	machine := cleanLine(p.Machine)
	if machine == "" {
		machine = "local"
	}
	rows := []fieldRow{
		{Label: "Machine", Value: machine, Tone: "ink"},
		{Label: "Workspace", Value: paneHeadline(*p), Tone: "ink"},
		{Label: "Pane", Value: cleanLine(p.PaneID), Tone: "dim"},
		{Label: "Agent", Value: cleanLine(p.Agent), Tone: "ink"},
		{Label: "State", Value: word, Tone: "ink"},
		{Label: "Title", Value: stripSpinner(p.Title), Tone: "ink", Wrap: true},
	}
	if n := m.pendingFor(*p); n > 0 {
		rows = append(rows, fieldRow{Label: "Pending", Value: strconv.Itoa(n), Tone: "flake", Suffix: " (claimed)"})
	}
	lines := strings.Split(strings.TrimRight(renderFieldGrid(rows, w), "\n"), "\n")
	lines = append(lines, "", cPhos.Render("What skips approval"))
	skips := m.skipsApproval(*p)
	if len(skips) == 0 {
		lines = append(lines, cDim.Render("  nothing: every request asks"))
	}
	for _, g := range skips {
		left := grantLeftText(g)
		lines = append(lines, rightAlign(spaces(2)+ink.Render(truncate(cleanLine(g.Match), max(8, w-len(left)-4))), cDim.Render(left), w))
	}
	foot := buttonRow([]btnSpec{
		{"↵", "Focus pane", "enter", colAccent, m.runSess != nil},
		{"↻", "Refresh", "r", colAccent, true},
	}, w)
	room := max(0, h-len(foot))
	body := fitLines(strings.Join(lines, "\n"), w, room)
	return body + "\n" + strings.Join(foot, "\n")
}
