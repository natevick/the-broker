package main

import (
	"cmp"
	"fmt"
	"strings"
	"unicode"

	"github.com/charmbracelet/lipgloss"
)

const editorFullButtonsH = 20

type chipSet struct{ labels, values []string }

var grantDurations = chipSet{
	labels: []string{"15m", "1h", "8h", "until midnight", "indefinite", "custom…"},
	values: []string{"15m", "1h", "8h", "until-midnight", "indefinite", ""},
}

var bypassDurations = chipSet{
	labels: []string{"15m", "1h", "8h", "until midnight", "custom…"},
	values: []string{"15m", "1h", "8h", "until-midnight", ""},
}

func (c chipSet) custom() int { return len(c.labels) - 1 }

func (c chipSet) index(value string) int {
	for i, v := range c.values[:c.custom()] {
		if value == v {
			return i
		}
	}
	return c.custom()
}

func (c chipSet) step(value string, delta int) string {
	i := c.index(value)
	j := clamp(i+delta, 0, c.custom())
	if j == i {
		return value
	}
	return c.values[j]
}

func chipLines(labels []string, sel int, focused bool, w int) []string {
	var lines []string
	line, width := "", 0
	for i, label := range labels {
		chip := ink.Render(label)
		switch {
		case i == sel && focused:
			chip = pill(label, colAccent)
		case i == sel:
			chip = cPhos.Bold(true).Underline(true).Render(label)
		}
		cost := lipgloss.Width(chip)
		if line != "" && width+3+cost > w {
			lines = append(lines, line)
			line, width = "", 0
		}
		if line != "" {
			line += cDim.Render(" · ")
			width += 3
		}
		line += chip
		width += cost
	}
	return append(lines, line)
}

type patternToken struct {
	text   string
	quoted bool
}

func patternTokens(pattern string) ([]patternToken, bool) {
	runes := []rune(pattern)
	var tokens []patternToken
	for i := 0; i < len(runes); {
		if unicode.IsSpace(runes[i]) {
			i++
			continue
		}
		if runes[i] == '"' {
			var text []rune
			closed := false
			for i++; i < len(runes); {
				switch ch := runes[i]; {
				case ch == '\\':
					if i+1 >= len(runes) || (runes[i+1] != '"' && runes[i+1] != '\\') {
						return nil, false
					}
					text = append(text, runes[i+1])
					i += 2
					continue
				case ch == '"':
					closed = true
				default:
					text = append(text, ch)
				}
				i++
				if closed {
					break
				}
			}
			if !closed || (i < len(runes) && !unicode.IsSpace(runes[i])) {
				return nil, false
			}
			tokens = append(tokens, patternToken{string(text), true})
			continue
		}
		start := i
		for i < len(runes) && !unicode.IsSpace(runes[i]) {
			if runes[i] == '"' {
				return nil, false
			}
			i++
		}
		tokens = append(tokens, patternToken{string(runes[start:i]), false})
	}
	return tokens, true
}

func wildcardCallout(pattern string) string {
	tokens, ok := patternTokens(pattern)
	if !ok {
		for _, f := range strings.Fields(pattern) {
			tokens = append(tokens, patternToken{text: f})
		}
	}
	var parts []string
	for i, token := range tokens {
		switch {
		case token.quoted:
		case token.text == "*":
			parts = append(parts, fmt.Sprintf("`*` (token %d) matches any one argument", i+1))
		case token.text == "**":
			parts = append(parts, "`**` matches every remaining argument")
		case strings.Contains(token.text, "*"):
			parts = append(parts, fmt.Sprintf("`%s` (token %d) matches any text inside that one argument", token.text, i+1))
		}
	}
	if len(parts) > 3 {
		parts = append(parts[:3], "…")
	}
	return strings.Join(parts, " · ")
}

func (m model) editorArea() (w, h int) {
	if m.layout() == layoutTwoPane {
		lw := listWidth(m.innerW())
		return m.innerW() - lw - 3, m.bodyH()
	}
	return m.innerW(), m.bodyH()
}

func (m *model) sizeEditor() {
	if m.editor == nil {
		return
	}
	w, _ := m.editorArea()
	for i := range m.editor.inputs {
		m.editor.inputs[i].Width = max(8, w-fieldLabelCols-2)
	}
	m.editor.inputs[fieldDuration].Width = max(8, w-fieldLabelCols-10)
}

type editorParts struct {
	top, mid, bot []string
	focusLine     int
	cut           bool
}

func fieldRowLines(label string, focused bool, view string) string {
	style := cPhos
	if focused {
		style = header
	}
	return style.Render(padLabel(label)) + view
}

func (e *editor) title() string {
	switch e.kind {
	case kindFromPending:
		return "grant from request " + cmp.Or(e.idLabel, fmt.Sprintf("#%d", e.requestID))
	case kindEdit:
		return "edit " + cleanLine(e.grantID)
	case kindExtend:
		return "set expiry " + cleanLine(e.grantID)
	}
	return "new grant"
}

func (e *editor) submitLabel() (icon, label string) {
	switch e.kind {
	case kindFromPending:
		return "⚡", "Grant + approve"
	case kindEdit:
		return "✎", "Save edit"
	case kindExtend:
		return "~", "Set expiry"
	}
	return "+", "Create"
}

func (m model) editorParts(w, h int) editorParts {
	e := m.editor
	var p editorParts
	p.top = append(p.top, header.Render(cleanLine(e.title())))
	if e.contextFrom != nil {
		for i, line := range commandLines(e.contextFrom, max(4, w-fieldLabelCols), ink, cYellow) {
			label := strings.Repeat(" ", fieldLabelCols)
			if i == 0 {
				label = padLabel("Request")
			}
			p.top = append(p.top, cPhos.Render(label)+line)
		}
	}
	if e.kind == kindExtend && e.grant != nil {
		for i, line := range wrapKeep(cleanLine(e.grant.Match), max(4, w-fieldLabelCols)) {
			label := strings.Repeat(" ", fieldLabelCols)
			if i == 0 {
				label = padLabel("Grant")
			}
			p.top = append(p.top, cPhos.Render(label)+ink.Render(line))
		}
	}
	if note := cleanLine(e.note); note != "" && e.prefillBlocked() {
		for _, line := range wrapKeep(note, w) {
			p.top = append(p.top, cYellow.Render(line))
		}
	}

	for i, id := range e.fields {
		focused := i == e.focus
		if focused {
			p.focusLine = len(p.mid)
		}
		switch id {
		case fieldScope:
			sel := 1
			if e.scopeThis {
				sel = 0
			}
			labels := []string{"this session " + e.sessionTag(), "all sessions"}
			for j, line := range chipLines(labels, sel, focused, w-fieldLabelCols) {
				label := ""
				if j == 0 {
					label = "Scope"
				}
				p.mid = append(p.mid, fieldRowLines(label, focused, line))
			}
			if e.scopeThis {
				if claim := e.scopeClaim(); claim != "" {
					p.mid = append(p.mid, cYellow.Render(strings.Repeat(" ", fieldLabelCols)+claim))
				}
			}
		case fieldDuration:
			value := e.duration()
			sel := grantDurations.index(value)
			for j, line := range chipLines(grantDurations.labels, sel, focused, w-fieldLabelCols) {
				label := ""
				if j == 0 {
					label = "Duration"
				}
				p.mid = append(p.mid, fieldRowLines(label, focused, line))
			}
			if sel == grantDurations.custom() {
				p.mid = append(p.mid, fieldRowLines("custom", focused, e.inputs[fieldDuration].View()+hintIfEmpty(value, "  e.g. 45 (minutes), 2h, 3d")))
			}
		default:
			view := e.inputs[id].View()
			if view == "" && !focused {
				view = cDim.Render("·")
			}
			p.mid = append(p.mid, fieldRowLines(fieldTitles[id], focused, view))
		}
	}
	if e.scopeLineStatic() != "" {
		p.mid = append([]string{cYellow.Render(e.scopeLineStatic())}, p.mid...)
		p.focusLine++
	}
	if e.kind == kindExtend {
		p.mid = append(p.mid, "", e.expiryChangeLine(clock()))
	}
	if ctx := m.editorContext(); ctx != "" {
		p.mid = append(p.mid, "")
		for i, line := range wrapKeep(ctx, w-fieldLabelCols) {
			label := strings.Repeat(" ", fieldLabelCols)
			if i == 0 {
				label = padLabel("Context")
			}
			p.mid = append(p.mid, cPhos.Render(label)+cCyan.Render(line))
		}
	}
	if body, warn := e.summaryText(); body != "" {
		p.mid = append(p.mid, "")
		for _, line := range wrapKeep(body, w) {
			p.mid = append(p.mid, ink.Render(line))
		}
		if warn != "" {
			for _, line := range wrapKeep(warn, w) {
				p.mid = append(p.mid, cYellow.Render(line))
			}
		}
	}

	if e.err != "" {
		for _, line := range wrapKeep(cleanLine(e.err), w) {
			p.bot = append(p.bot, cRed.Render(line))
		}
	}
	icon, label := e.submitLabel()
	submitColor := colPass
	if e.onSubmit() {
		submitColor = colAccent
	}
	specs := []btnSpec{{"✕", "Cancel", "Esc", colInk, true}, {icon, label, "ctrl+s", submitColor, true}}
	if h >= editorFullButtonsH {
		p.bot = append(p.bot, buttonRow(specs, w)...)
	} else {
		p.bot = append(p.bot, labeledButtons(specs, w))
	}
	p.cut = e.kind == kindFromPending && len(p.top) > max(1, h-len(p.bot)-1)
	return p
}

func hintIfEmpty(value, hint string) string {
	if strings.TrimSpace(value) == "" {
		return cDim.Render(hint)
	}
	return ""
}

var fieldTitles = []string{"Pattern", "Duration", "Note", "Profile", "Creds", "AWS"}

func (e *editor) sessionTag() string {
	if e.contextFrom == nil || e.contextFrom.Session == nil {
		return ""
	}
	return shortSession(cleanLine(e.contextFrom.Session.ID))
}

func (e *editor) scopeClaim() string {
	if e.contextFrom == nil || e.contextFrom.Session == nil {
		return ""
	}
	s := e.contextFrom.Session
	var parts []string
	if s.Status == "mismatch" {
		parts = append(parts, "ID mismatch")
	}
	if c := cleanLine(s.Claims); c != "" {
		parts = append(parts, "claims "+c)
	}
	return strings.Join(parts, " · ")
}

func (e *editor) scopeLineStatic() string {
	switch e.kind {
	case kindEdit, kindExtend:
		return ""
	case kindCreate:
		return "Scope: all sessions (no session selected)"
	}
	if e.scopeFixed {
		return "Scope: all sessions (request unverified)"
	}
	return ""
}

func (m model) editorContext() string {
	e := m.editor
	var parts []string
	if e.contextFrom != nil {
		r := e.contextFrom
		if len(r.Credentials) > 0 {
			parts = append(parts, "creds "+credsValue(*r))
		}
		if profile := cleanLine(r.Profile); profile != "" {
			parts = append(parts, "profile "+profile)
		}
		if r.AWS != nil {
			parts = append(parts, "aws "+awsCompact(r.AWS))
		}
	} else if e.grant != nil {
		if ctx := grantContext(*e.grant); ctx != "" {
			parts = append(parts, ctx)
		}
	}
	return strings.Join(parts, " · ")
}

func (m model) editorCut() bool {
	if m.editor == nil {
		return false
	}
	w, h := m.editorArea()
	return m.editorParts(w, h).cut
}

func (m model) editorBody(w, h int) string {
	p := m.editorParts(w, h)
	avail := max(1, h-len(p.top)-len(p.bot))
	mid := p.mid
	if len(mid) > avail {
		mid = windowLines(mid, p.focusLine, p.focusLine+1, avail, w)
	}
	for len(mid) < avail {
		mid = append(mid, "")
	}
	lines := append(append(append([]string{}, p.top...), mid...), p.bot...)
	if p.cut {
		lines = append(append([]string{}, p.top[:max(1, h-len(p.bot)-1)]...), cRed.Render("▼ the request is cut off here"))
		lines = append(lines, p.bot...)
	}
	return fitLines(strings.Join(lines, "\n"), w, h)
}
