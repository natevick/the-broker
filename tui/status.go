package main

import (
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

// modeStripLabel is the header word for the broker mode. An expired bypass
// reads as NORMAL here; the mode tab still says the bypass expired.
func modeStripLabel(name string, exp *int64, now time.Time) (string, string) {
	switch cleanLine(name) {
	case "lockdown":
		return "LOCKDOWN", "fail"
	case "bypass":
		if exp != nil {
			left := time.UnixMilli(*exp).Sub(now)
			if left <= 0 {
				return "NORMAL", "ink"
			}
			return "BYPASS " + humanDur(left), "flake"
		}
		return "BYPASS", "flake"
	case "normal":
		return "NORMAL", "ink"
	default:
		if strings.TrimSpace(name) == "" {
			return "…", "dim"
		}
		return strings.ToUpper(cleanLine(name)), "dim"
	}
}

func (m model) tabCount(i int) int {
	switch i {
	case tabApprovals:
		return len(m.reqs)
	case tabGrants:
		return activeGrants(m.grants, clock())
	case tabSessions:
		return sessionsNeedingInput(m.sessions)
	default:
		return 0
	}
}

func activeGrants(gs []grant, now time.Time) int {
	n := 0
	nowMs := now.UnixMilli()
	for _, g := range gs {
		if g.ExpiresAt == nil || *g.ExpiresAt > nowMs {
			n++
		}
	}
	return n
}

func sessionNeedsInput(status string) bool {
	s := strings.ToLower(strings.TrimSpace(cleanLine(status)))
	switch s {
	case "blocked", "waiting", "input":
		return true
	default:
		return strings.Contains(s, "input")
	}
}

func sessionsNeedingInput(rows []paneSession) int {
	n := 0
	for _, row := range rows {
		if sessionNeedsInput(row.Status) {
			n++
		}
	}
	return n
}

func tabLabel(i int, count int, on, compact bool) string {
	digit := strconv.Itoa(i + 1)
	var label string
	switch {
	case on:
		label = tabOn.Underline(true).Render(digit + " " + tabNames[i])
	case compact:
		label = cDim.Render(digit)
	default:
		label = cDim.Render(digit) + base.Render(" ") + ink.Render(tabNames[i])
	}
	if count > 0 {
		n := strconv.Itoa(count)
		if on && i == tabApprovals {
			return label + pill(n, colBadge)
		}
		label += base.Render(" ") + cBadge.Render(n)
	}
	return label
}

func (m model) tabBar() string {
	sep := base.Foreground(colLine).Render(" │ ")
	bar := func(compact bool) string {
		parts := make([]string, len(tabNames))
		for i := range tabNames {
			parts[i] = tabLabel(i, m.tabCount(i), i == m.tab, compact)
		}
		return strings.Join(parts, sep)
	}
	line := bar(false)
	if lipgloss.Width(line) > m.innerW() {
		line = bar(true)
	}
	return padLine(line, m.innerW())
}

func modePillColor(tone string) lipgloss.Color {
	switch tone {
	case "ink":
		return colPass
	case "flake":
		return colPending
	case "fail":
		return colFail
	}
	return colInk3
}

func (m model) modeTint() (lipgloss.Color, bool) {
	label, tone := modeStripLabel(m.modeName, m.modeExp, clock())
	if strings.HasPrefix(label, "BYPASS") || label == "LOCKDOWN" {
		return modePillColor(tone), true
	}
	return "", false
}

func (m model) frameColor() lipgloss.Color {
	if c, tinted := m.modeTint(); tinted {
		return c
	}
	if m.tab == tabApprovals && len(m.reqs) > 0 && m.conn != nil {
		return colBadge
	}
	return colLine
}

func (m model) frame(inner string) string {
	return framed(base.
		Border(lipgloss.NormalBorder())).
		BorderForeground(m.frameColor()).
		Foreground(colInk).
		Background(colBg).
		Width(m.innerW()+2).
		Padding(0, 1).
		Render(inner)
}

func (m model) headerLine() string {
	w := m.innerW()
	left := brand() + cDim.Render("  approvals")
	label, tone := modeStripLabel(m.modeName, m.modeExp, clock())
	word := " offline"
	if !m.offlineSince.IsZero() {
		word += " " + humanDur(clock().Sub(m.offlineSince))
	}
	dot, wordStyle := cRed.Render("●"), cRed
	if m.conn != nil {
		word, dot, wordStyle = " live", cGreen.Render("●"), cDim
	}
	right := pill(label, modePillColor(tone)) + spaces(2) + dot + wordStyle.Render(word)
	if m.signInWaiting() {
		right = pill(signInPill, colPending) + spaces(2) + right
	}
	return rightAlign(left, right, w)
}
