package main

import (
	"cmp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

func grantLeft(g grant, now time.Time) (time.Duration, bool) {
	if g.ExpiresAt == nil {
		return 0, false
	}
	return time.UnixMilli(*g.ExpiresAt).Sub(now), true
}

func grantLeftText(g grant) string {
	left, finite := grantLeft(g, clock())
	switch {
	case !finite:
		return "indefinite"
	case left <= 0:
		return "expired"
	}
	return humanDur(left) + " left"
}

func expiringSoon(gs []grant, now time.Time, n int) []grant {
	var out []grant
	for _, g := range gs {
		if left, finite := grantLeft(g, now); finite && left > 0 {
			out = append(out, g)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return *out[i].ExpiresAt < *out[j].ExpiresAt })
	return out[:min(n, len(out))]
}

func sortGrants(gs []grant) []grant {
	out := append([]grant(nil), gs...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].ExpiresAt, out[j].ExpiresAt
		switch {
		case a == nil:
			return false
		case b == nil:
			return true
		}
		return *a < *b
	})
	return out
}

func (m *model) setGrants(gs []grant) {
	keep := ""
	if g := m.selectedGrant(); g != nil {
		keep = g.ID
	}
	m.grants = sortGrants(gs)
	for i, g := range m.grants {
		if keep != "" && g.ID == keep {
			m.gcursor = i
		}
	}
	m.clampGrants()
}

const grantLeftCols = 11

func grantLeftCell(g grant) (string, lipgloss.Style) {
	if g.Session.Ended {
		return "ended", cRed
	}
	left, finite := grantLeft(g, clock())
	switch {
	case !finite:
		return "indefinite", cDim
	case left <= 0:
		return "expired", cRed
	case left < 5*time.Minute:
		return humanDur(left) + " left", cYellow
	}
	return humanDur(left) + " left", cDim
}

func (m model) grantRow(i, w, lines int) []string {
	g := m.grants[i]
	selected := i == m.gcursor
	bar, style := spaces(1), ink
	if selected {
		bar, style = cPhos.Render("▌"), cSel
	}
	id := truncate(cleanLine(g.ID), 8)
	id += strings.Repeat(" ", 8-lipgloss.Width(id))
	cell, cellStyle := grantLeftCell(g)
	right := cellStyle.Render(strings.Repeat(" ", max(0, grantLeftCols-lipgloss.Width(cell))) + cell)
	used := 1 + 8 + 2 + 1 + grantLeftCols
	pattern := truncate(cleanLine(g.Match), max(2, w-used))
	line1 := rightAlign(bar+cDim.Render(id)+spaces(2)+style.Render(pattern), right, w)
	if lines == 1 {
		return []string{line1}
	}
	parts := []string{grantScopePhrase(g), "uses " + strconv.Itoa(g.Uses)}
	if len(g.Creds) > 0 {
		parts = append(parts, credsValueOf(g.Creds))
	}
	if note := cleanLine(g.Note); note != "" {
		parts = append(parts, note)
	}
	line2 := bar + spaces(8+2) + cDim.Render(strings.Join(parts, " · "))
	return []string{line1, line2}
}

func credsValueOf(creds []string) string {
	return credsValue(event{Credentials: creds})
}

func (m model) grantRowH() int {
	if m.layout() == layoutNarrow {
		return 1
	}
	return 2
}

func (m model) grantsList(w, h int) string {
	if len(m.grants) == 0 {
		return cDim.Render("no grants") + "\n" + cDim.Render("c creates one")
	}
	rowH := m.grantRowH()
	start, end, above, below := windowRows(len(m.grants), m.gcursor, h, rowH)
	var out []string
	if above > 0 {
		out = append(out, moreMarker("▲", above, w))
	}
	for i := start; i < end; i++ {
		out = append(out, m.grantRow(i, w, rowH)...)
	}
	if below > 0 {
		out = append(out, moreMarker("▼", below, w))
	}
	return strings.Join(out, "\n")
}

func absTime(ms int64) string {
	return time.UnixMilli(ms).Local().Format("Mon Jan 2 15:04")
}

func (m model) grantDetail(g *grant, w, h int) string {
	if g == nil {
		return cDim.Render("no grant selected")
	}
	scopeTone := "ink"
	if g.Session.Ended || g.Session.Mismatch {
		scopeTone = "fail"
	}
	profile, aws := cleanLine(g.Profile), awsGrantText(*g)
	rows := []fieldRow{
		{Label: "Pattern", Value: cleanLine(g.Match), Tone: "ink", Wrap: true},
		{Label: "Scope", Value: grantScopePhrase(*g), Tone: scopeTone, Wrap: true},
		{Label: "Creds", Value: credsValueOf(g.Creds), Tone: "ink", Wrap: true},
		{Label: "Profile", Value: cmp.Or(profile, "none"), Tone: "ink"},
		{Label: "AWS", Value: cmp.Or(aws, "none"), Tone: "ink", Wrap: true},
	}
	cell, cellStyle := grantLeftCell(*g)
	expires := cell
	if g.ExpiresAt != nil {
		expires = absTime(*g.ExpiresAt) + " · " + cell
	}
	rows = append(rows, fieldRow{Label: "Expires", Value: expires, Tone: toneOf(cellStyle), Wrap: true})
	if g.CreatedAt > 0 {
		rows = append(rows, fieldRow{Label: "Created", Value: absTime(g.CreatedAt), Tone: "ink"})
	}
	rows = append(rows, fieldRow{Label: "Uses", Value: strconv.Itoa(g.Uses), Tone: "ink"})
	if note := cleanLine(g.Note); note != "" {
		rows = append(rows, fieldRow{Label: "Note", Value: note, Tone: "ink", Wrap: true})
	}
	foot := m.grantButtons(w, h)
	body := strings.TrimRight(renderFieldGrid(rows, w), "\n")
	return fitLines(body, w, max(0, h-len(foot))) + "\n" + strings.Join(foot, "\n")
}

func toneOf(s lipgloss.Style) string {
	switch s.GetForeground() {
	case cRed.GetForeground():
		return "fail"
	case cYellow.GetForeground():
		return "flake"
	case cDim.GetForeground():
		return "dim"
	}
	return "ink"
}

func awsGrantText(g grant) string {
	var parts []string
	for _, p := range []string{cleanLine(g.AWSProfile), cleanLine(g.AWSAccountID), cleanLine(g.AWSRoleName)} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, " ")
}

func (m model) grantButtons(w, h int) []string {
	specs := []btnSpec{
		{"~", "Set expiry", "x", colPending, true},
		{"✎", "Edit", "e", colAccent, true},
		{"✗", "Revoke", "r", colFail, true},
		{"+", "New", "c", colPass, true},
	}
	if h < fullBtnRows {
		return []string{compactButtons(specs, w)}
	}
	return buttonRow(specs, w)
}

func (m model) grantsBody(w, h int) string {
	if m.layout() == layoutTwoPane {
		lw := listWidth(w)
		rw := w - lw - 3
		return joinPanes(m.grantsList(lw, h), m.grantDetail(m.selectedGrant(), rw, h), lw, rw, h)
	}
	if m.gdetail {
		return fitLines(m.grantDetail(m.selectedGrant(), w, h), w, h)
	}
	return fitLines(m.grantsList(w, h), w, h)
}
