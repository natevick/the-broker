package main

import (
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

func (m model) modeState() (label, tone, blurb string) {
	name := cleanLine(m.modeName)
	label, tone = modeStripLabel(name, m.modeExp, clock())
	switch {
	case name == "":
		return label, tone, "waiting for the broker…"
	case name == "bypass" && label == "NORMAL":
		return label, tone, "bypass expired. Policy decides again: allow rules run, everything else asks you."
	case name == "bypass":
		blurb = "Every ask is auto-approved. " + bypassLimits
		if m.modeExp != nil {
			blurb = "Every ask is auto-approved until " + endClock(time.UnixMilli(*m.modeExp).Sub(clock())) + ". " + bypassLimits
		}
		return label, tone, blurb
	case name == "lockdown":
		return label, tone, "Every request is refused and cached AWS credentials were dropped, until you set normal."
	case name == "normal":
		return label, tone, "Policy decides: allow rules run, everything else asks you."
	}
	return label, tone, ""
}

const bypassLimits = "Still asks: ROOT, and a command policy allows only without the credentials or profile requested. Still denied: policy denies and boundary paths."

func endClock(d time.Duration) string {
	at := clock().Add(d)
	if d >= 24*time.Hour {
		return at.Format("Mon 15:04")
	}
	return at.Format("15:04")
}

func bigPill(label string, c lipgloss.Color) string {
	return base.Foreground(colBg).Background(c).Bold(true).Padding(1, 4).Render(label)
}

func (m model) bypassSentence() (string, lipgloss.Style) {
	d, label, ok := expiryOf(m.modeInput.Value(), clock())
	switch {
	case !ok:
		return "not a valid duration: the broker will refuse it", cRed
	case label == "indefinite":
		return "bypass needs a finite duration: the broker will refuse indefinite", cRed
	case label == "until midnight":
		return "Bypass until midnight: every ask is auto-approved until then. " + bypassLimits, cYellow
	}
	return "Bypass for " + humanDur(d) + ": every ask is auto-approved until " + endClock(d) + ". " + bypassLimits, cYellow
}

func (m model) modeRows(w int) []string {
	normalWord := "back to policy (Enter to confirm)"
	if m.modeName == "normal" {
		normalWord = "back to policy (already normal)"
	}
	rows := []struct {
		key  string
		st   lipgloss.Style
		name string
		word string
	}{
		{"b", cYellow, "Bypass", "auto-approve every ask for a duration (Enter to confirm)"},
		{"l", cRed, "Lockdown", "refuse every request until you set normal (immediate)"},
		{"n", ink, "Normal", normalWord},
	}
	out := make([]string, len(rows))
	for i, r := range rows {
		line := r.st.Bold(true).Render(r.key) + spaces(2) + cBold.Render(padRight(r.name, 9)) + cDim.Render(r.word)
		out[i] = padLine(line, w)
	}
	return out
}

func (m model) modeBody(w, h int) string {
	label, tone, blurb := m.modeState()
	lines := strings.Split(bigPill(label, modePillColor(tone)), "\n")
	lines = append(lines, "", ink.Render(truncate(blurb, w)), "")
	switch {
	case m.modeArm && m.modeWant == "normal":
		lines = append(lines, cBold.Render("set normal? ")+cDim.Render("back to policy: allow rules run, everything else asks you."))
	case m.modeArm:
		in := m.modeInput
		in.Width = max(8, w-12)
		sel := bypassDurations.index(in.Value())
		for i, line := range chipLines(bypassDurations.labels, sel, true, w-fieldLabelCols) {
			label := ""
			if i == 0 {
				label = "Duration"
			}
			lines = append(lines, header.Render(padLabel(label))+line)
		}
		if sel == bypassDurations.custom() {
			lines = append(lines, header.Render(padLabel("custom"))+in.View()+hintIfEmpty(in.Value(), "  e.g. 45 (minutes), 2h"))
		}
		lines = append(lines, "")
		sentence, style := m.bypassSentence()
		for _, line := range wrapKeep(sentence, w) {
			lines = append(lines, style.Render(line))
		}
	default:
		lines = append(lines, m.modeRows(w)...)
	}
	return fitLines(strings.Join(lines, "\n"), w, h)
}
