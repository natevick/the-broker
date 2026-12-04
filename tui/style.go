package main

import (
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// One Dark (Atom's canonical palette), from docs/web-app.md. Every style is
// built on base so the One Dark background survives inner color resets
// instead of falling back to the terminal's own background.
var (
	colBg      = lipgloss.Color("#282c34")
	colSurface = lipgloss.Color("#21252b")
	colInk     = lipgloss.Color("#abb2bf")
	colInk3    = lipgloss.Color("#5c6370")
	colAccent  = lipgloss.Color("#61afef")
	colPass    = lipgloss.Color("#98c379")
	colFail    = lipgloss.Color("#e06c75")
	colPending = lipgloss.Color("#e5c07b")
	colRunning = lipgloss.Color("#56b6c2")
	colLine    = lipgloss.Color("#3e4451")

	base = lipgloss.NewStyle().Background(colBg)

	cDim    = base.Foreground(colInk3)
	cBold   = base.Bold(true)
	cGreen  = base.Foreground(colPass)
	cRed    = base.Foreground(colFail)
	cYellow = base.Foreground(colPending)
	cCyan   = base.Foreground(colRunning)
	cPhos   = base.Foreground(colAccent)
	cSel    = base.Foreground(colInk).Bold(true)
	header  = base.Bold(true).Foreground(colAccent)
	tabOn   = base.Bold(true).Foreground(colAccent)
	tabOff  = base.Foreground(colInk3)
	ink     = base.Foreground(colInk)

	colBadge = lipgloss.Color("#d19a66")

	ctxPalette = []string{"#61afef", "#56b6c2", "#c678dd", "#abb2bf", string(colBadge)}

	cBadge = base.Foreground(colBadge)
)

const (
	tabApprovals = iota
	tabSessions
	tabGrants
	tabActivity
	tabMode
	tabCount
)

var tabNames = []string{"Approvals", "Sessions", "Grants", "Activity", "Mode"}

func rootBadge() string {
	return base.Foreground(colBg).Background(colFail).Bold(true).Padding(0, 1).Render("ROOT")
}

// framed gives a border the One Dark background too. Skipped without color
// support: termenv joins two empty color codes into a stray "\x1b[;m".
func framed(s lipgloss.Style) lipgloss.Style {
	if lipgloss.ColorProfile() == termenv.Ascii {
		return s
	}
	return s.BorderBackground(colBg)
}
