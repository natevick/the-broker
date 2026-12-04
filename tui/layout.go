package main

import (
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

const (
	twoPaneMinW   = 110
	singleColMinW = 80
	chromeRows    = 5
)

type layoutKind int

const (
	layoutNarrow layoutKind = iota
	layoutSingle
	layoutTwoPane
)

func layoutFor(innerW int) layoutKind {
	switch {
	case innerW >= twoPaneMinW:
		return layoutTwoPane
	case innerW >= singleColMinW:
		return layoutSingle
	}
	return layoutNarrow
}

func (m model) layout() layoutKind { return layoutFor(m.innerW()) }

func (m model) bodyH() int { return max(1, m.innerH()-chromeRows) }

func clamp(v, lo, hi int) int {
	return min(max(v, lo), hi)
}

func spaces(n int) string {
	if n <= 0 {
		return ""
	}
	return base.Render(strings.Repeat(" ", n))
}

func padLine(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) > w {
		s = ansi.Truncate(s, w, "")
	}
	return s + spaces(w-lipgloss.Width(s))
}

func fitLines(s string, w, h int) string {
	if h <= 0 {
		return ""
	}
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	out := make([]string, h)
	for i := range out {
		if i < len(lines) {
			out[i] = padLine(lines[i], w)
		} else {
			out[i] = spaces(w)
		}
	}
	return strings.Join(out, "\n")
}

func rightAlign(left, right string, w int) string {
	gap := w - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		return padLine(left, w-lipgloss.Width(right)-1) + spaces(1) + right
	}
	return left + spaces(gap) + right
}

func rule(w int) string {
	return base.Foreground(colLine).Render(strings.Repeat("─", max(0, w)))
}

func joinPanes(left, right string, lw, rw, h int) string {
	l := strings.Split(fitLines(left, lw, h), "\n")
	r := strings.Split(fitLines(right, rw, h), "\n")
	div := base.Foreground(colLine).Render("│")
	out := make([]string, h)
	for i := range out {
		out[i] = l[i] + spaces(1) + div + spaces(1) + r[i]
	}
	return strings.Join(out, "\n")
}

func windowRows(n, sel, lines, rowH int) (start, end, above, below int) {
	if n <= 0 {
		return 0, 0, 0, 0
	}
	sel = clamp(sel, 0, n-1)
	if lines/rowH >= n {
		return 0, n, 0, 0
	}
	capacity := (lines - 2) / rowH
	if capacity < 1 {
		return sel, sel + 1, sel, n - sel - 1
	}
	start = clamp(sel-capacity/2, 0, n-capacity)
	end = start + capacity
	switch {
	case start == 0:
		end = min(n, (lines-1)/rowH)
	case end == n:
		start = max(0, n-(lines-1)/rowH)
	}
	return start, end, start, n - end
}

func moreMarker(arrow string, n, w int) string {
	return cDim.Render(truncate(arrow+" "+strconv.Itoa(n)+" more", w))
}

func pill(label string, c lipgloss.Color) string {
	return base.Foreground(colBg).Background(c).Bold(true).Padding(0, 1).Render(label)
}

func button(label, key string, c lipgloss.Color, enabled bool) string {
	st := framed(base.Border(lipgloss.NormalBorder()).BorderForeground(c).Foreground(c).Padding(0, 1))
	if !enabled {
		st = st.BorderForeground(colLine).Foreground(colInk3)
	}
	return st.Render(label + " " + cDim.Render(key))
}

type btnSpec struct {
	icon, label, key string
	color            lipgloss.Color
	on               bool
}

func buttonRow(specs []btnSpec, w int) []string {
	parts := make([]string, 0, len(specs)*2)
	for i, s := range specs {
		if i > 0 {
			parts = append(parts, strings.TrimSuffix(strings.Repeat(spaces(1)+"\n", 3), "\n"))
		}
		parts = append(parts, button(s.icon+" "+s.label, s.key, s.color, s.on))
	}
	row := lipgloss.JoinHorizontal(lipgloss.Top, parts...)
	if lipgloss.Width(row) > w {
		return []string{compactButtons(specs, w)}
	}
	return strings.Split(row, "\n")
}

func compactButtons(specs []btnSpec, w int) string {
	parts := make([]string, len(specs))
	for i, s := range specs {
		st := base.Foreground(s.color)
		if !s.on {
			st = cDim
		}
		parts[i] = st.Render(s.icon + " " + s.key)
	}
	return padLine(strings.Join(parts, spaces(2)), w)
}

func labeledButtons(specs []btnSpec, w int) string {
	parts := make([]string, len(specs))
	for i, s := range specs {
		st := base.Foreground(s.color)
		if !s.on {
			st = cDim
		}
		parts[i] = st.Render(s.icon+" "+s.label) + spaces(1) + cDim.Render(s.key)
	}
	line := strings.Join(parts, spaces(3))
	if lipgloss.Width(line) > w {
		return compactButtons(specs, w)
	}
	return padLine(line, w)
}
