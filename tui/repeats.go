package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

const (
	repeatsFilter         = "repeats"
	repeatsDays           = 7
	repeatsGrantDuration  = "8h"
	repeatsMaxGroups      = 50
	repeatsMaxArgv        = 256
	repeatsMaxExamples    = 5
	repeatsMaxCreds       = 32
	repeatsTruncatedWhy   = "command too long to grant exactly"
	repeatsUnreadable     = "the broker sent an unreadable repeat-asks answer"
	repeatsFailed         = "repeat asks failed"
	repeatsNotGrantable   = "this command can't be turned into a grant"
	repeatsOfflineNote    = "offline: repeats need the broker"
	repeatsCommandMaxRune = 1200
)

type repeatExample struct {
	Command string `json:"command"`
	Count   int    `json:"count"`
}

type repeatGroup struct {
	Shape        string           `json:"shape"`
	Tool         string           `json:"tool"`
	Count        int              `json:"count"`
	Approved     int              `json:"approved"`
	Denied       int              `json:"denied"`
	TimedOut     int              `json:"timedOut"`
	LastAt       string           `json:"lastAt"`
	Distinct     int              `json:"distinctCommands"`
	Examples     []repeatExample  `json:"examples"`
	Argv         []string         `json:"argv"`
	ArgvCount    int              `json:"argvCount"`
	Truncated    bool             `json:"truncated"`
	Latest       string           `json:"latestCommand"`
	Creds        []string         `json:"creds"`
	Profile      string           `json:"profile"`
	AWSProfile   string           `json:"awsProfile"`
	Session      *approvalSession `json:"session"`
	AutoNow      bool             `json:"autoNow"`
	AutoRefusal  string           `json:"autoRefusal"`
	Grantable    bool             `json:"grantable"`
	GrantRefusal string           `json:"grantRefusal"`

	Prefill     string `json:"-"`
	PrefillNote string `json:"-"`
}

type repeatsResultMsg struct {
	Ref    int
	OK     bool
	Error  string
	Days   int
	Total  int
	Groups []repeatGroup
}

type repeatsState struct {
	groups []repeatGroup
	loaded bool
	days   int
	total  int
	cursor int
	detail bool
	ref    int
	busy   bool
	err    string
}

func decodeRepeatsResult(line string) any {
	var raw struct {
		Ref    int             `json:"ref"`
		OK     bool            `json:"ok"`
		Error  string          `json:"error"`
		Days   int             `json:"days"`
		Total  int             `json:"total"`
		Groups json.RawMessage `json:"groups"`
	}
	if json.Unmarshal([]byte(line), &raw) != nil {
		return nil
	}
	msg := repeatsResultMsg{Ref: raw.Ref, OK: raw.OK, Error: cleanLine(raw.Error), Days: raw.Days, Total: raw.Total}
	if !raw.OK {
		msg.Error = cmp.Or(msg.Error, repeatsFailed)
		return msg
	}
	if len(raw.Groups) > 0 && string(raw.Groups) != "null" {
		if json.Unmarshal(raw.Groups, &msg.Groups) != nil {
			return repeatsResultMsg{Ref: raw.Ref, Error: repeatsUnreadable}
		}
	}
	if len(msg.Groups) > repeatsMaxGroups {
		msg.Groups = msg.Groups[:repeatsMaxGroups]
	}
	for i := range msg.Groups {
		msg.Groups[i].clean()
	}
	return msg
}

func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

func cleanClip(s string, n int) string { return clipRunes(cleanLine(s), n) }

func (g *repeatGroup) clean() {
	g.Shape = cleanClip(g.Shape, 200)
	g.Tool = cleanClip(g.Tool, 64)
	g.LastAt = cleanClip(g.LastAt, 64)
	g.Latest = cleanClip(g.Latest, repeatsCommandMaxRune)
	g.Profile = cleanClip(g.Profile, 64)
	g.AWSProfile = cleanClip(g.AWSProfile, 64)
	g.AutoRefusal = cleanClip(g.AutoRefusal, 400)
	g.GrantRefusal = cleanClip(g.GrantRefusal, 400)
	creds := make([]string, 0, len(g.Creds))
	for _, c := range g.Creds {
		if c = cleanClip(c, 64); c != "" && len(creds) < repeatsMaxCreds {
			creds = append(creds, c)
		}
	}
	g.Creds = creds
	examples := make([]repeatExample, 0, repeatsMaxExamples)
	for _, e := range g.Examples {
		if len(examples) == repeatsMaxExamples {
			break
		}
		examples = append(examples, repeatExample{Command: cleanClip(e.Command, repeatsCommandMaxRune), Count: e.Count})
	}
	g.Examples = examples
	if g.Session != nil {
		s := *g.Session
		g.Session = &approvalSession{ID: cleanClip(s.ID, 64), Status: cleanClip(s.Status, 64), HerdrPane: cleanClip(s.HerdrPane, 64), Claims: cleanClip(s.Claims, 64)}
	}
	if len(g.Argv) > repeatsMaxArgv {
		g.Argv, g.Truncated = g.Argv[:repeatsMaxArgv], true
	}
	if g.Truncated {
		g.Argv = nil
		g.Prefill, g.PrefillNote = "", repeatsTruncatedWhy
		return
	}
	g.Prefill, g.PrefillNote = patternPrefill(g.Argv)
}

func (g repeatGroup) grantRefusal() string {
	switch {
	case g.Truncated:
		return repeatsTruncatedWhy
	case !g.Grantable:
		return cmp.Or(g.GrantRefusal, repeatsNotGrantable)
	}
	return g.PrefillNote
}

func (g repeatGroup) command() string { return quoteArgv(g.Argv) }

func (g repeatGroup) plainCommand() string {
	parts := make([]string, len(g.Argv))
	for i, a := range g.Argv {
		parts[i] = cleanLine(a)
	}
	return strings.Join(parts, " ")
}

func (g repeatGroup) latestDiffers() bool {
	return g.Latest != "" && g.Latest != g.plainCommand()
}

var refusalShorts = []struct{ contains, short string }{
	{"autoApproveReads is off", "auto-read is off"},
	{"explicit policy rule", "a policy rule decides"},
	{"is not an allowlisted read prefix", "not a known read"},
	{"root request", "root"},
	{"AWS profile", "uses an AWS profile"},
	{"secret", "may print a secret"},
	{"credential", "has credentials"},
	{"may only carry", "has credentials"},
	{"policy does not allow", "has credentials"},
	{"is never auto-approved", "never auto-read"},
	{"option ", "has options"},
	{"local file", "reads a local file"},
	{"Allow Always would refuse", "no safe prefix"},
}

func shortRefusal(full string) string {
	clean := cleanLine(full)
	for _, r := range refusalShorts {
		if strings.Contains(clean, r.contains) {
			return r.short
		}
	}
	return clipRunes(clean, 28)
}

func ageShort(d time.Duration) string {
	switch s := int64(d / time.Second); {
	case s < 60:
		return "now"
	case s < 3600:
		return strconv.FormatInt(s/60, 10) + "m"
	case s < 86400:
		return strconv.FormatInt(s/3600, 10) + "h"
	default:
		return strconv.FormatInt(s/86400, 10) + "d"
	}
}

func (g repeatGroup) lastText() string {
	at, err := time.Parse(time.RFC3339Nano, g.LastAt)
	if err != nil {
		return ""
	}
	age := ageShort(clock().Sub(at))
	if age == "now" {
		return "last just now"
	}
	return "last " + age
}

func (m model) repeatsOn() bool { return m.activityFilter() == repeatsFilter }

func (m model) repeatsVisible() bool { return m.tab == tabActivity && m.repeatsOn() }

func (m *model) selectedRepeat() *repeatGroup {
	r := &m.repeats
	if r.cursor < 0 || r.cursor >= len(r.groups) {
		return nil
	}
	return &r.groups[r.cursor]
}

func (m *model) requestRepeats() {
	if m.conn == nil {
		m.repeats.busy = false
		m.repeats.err = repeatsOfflineNote
		return
	}
	m.repeats.ref = m.nextRef()
	m.repeats.busy = true
	m.writeJSON(map[string]any{"type": "repeat-asks", "ref": m.repeats.ref, "days": repeatsDays})
}

func (m *model) applyRepeats(msg repeatsResultMsg) {
	r := &m.repeats
	if !r.busy || msg.Ref != r.ref {
		return
	}
	r.busy = false
	if !msg.OK {
		r.err = msg.Error
		if m.repeatsVisible() {
			m.setFlash(flashErr, msg.Error)
		}
		return
	}
	keep := ""
	if g := m.selectedRepeat(); g != nil {
		keep = g.Shape
	}
	r.groups, r.loaded, r.err, r.days, r.total = msg.Groups, true, "", msg.Days, msg.Total
	r.cursor = slices.IndexFunc(r.groups, func(g repeatGroup) bool { return g.Shape == keep })
	if r.cursor < 0 {
		r.cursor = 0
	}
}

func (m model) repeatsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	r := &m.repeats
	switch msg.String() {
	case "up", "k":
		r.cursor = max(0, r.cursor-1)
	case "down", "j":
		r.cursor = max(0, min(len(r.groups)-1, r.cursor+1))
	case "home":
		r.cursor = 0
	case "end":
		r.cursor = max(0, len(r.groups)-1)
	case "enter":
		r.detail = !r.detail
	case "r":
		m.clearFlash()
		m.requestRepeats()
	case "g":
		cmd := m.openFromRepeat()
		return m, cmd
	}
	return m, nil
}

func (m *model) openFromRepeat() tea.Cmd {
	g := m.selectedRepeat()
	if g == nil {
		return nil
	}
	if why := g.grantRefusal(); why != "" {
		m.setFlash(flashInfo, why)
		return nil
	}
	e := newEditor(kindCreate)
	if n := len([]rune(g.Prefill)); n > e.inputs[fieldPattern].CharLimit {
		e.inputs[fieldPattern].CharLimit = n
	}
	e.inputs[fieldPattern].SetValue(g.Prefill)
	e.prefill = e.pattern()
	e.inputs[fieldDuration].SetValue(repeatsGrantDuration)
	e.inputs[fieldProfile].SetValue(g.Profile)
	e.inputs[fieldCreds].SetValue(strings.Join(g.Creds, ", "))
	e.inputs[fieldAWS].SetValue(g.AWSProfile)
	m.openEditor(e)
	return e.focusCurrent()
}

func (m model) repeatRowH() int {
	if m.layout() == layoutNarrow {
		return 1
	}
	return 2
}

func repeatCounts(g repeatGroup) string {
	parts := []string{cBold.Render(strconv.Itoa(g.Count) + "×")}
	if g.Approved > 0 {
		parts = append(parts, cGreen.Render(strconv.Itoa(g.Approved)+"✓"))
	}
	if g.Denied > 0 {
		parts = append(parts, cRed.Render(strconv.Itoa(g.Denied)+"✗"))
	}
	if g.TimedOut > 0 {
		parts = append(parts, cYellow.Render(strconv.Itoa(g.TimedOut)+" t/o"))
	}
	return strings.Join(parts, spaces(1))
}

func repeatChip(g repeatGroup) string {
	if g.AutoNow {
		return cGreen.Render("auto now")
	}
	return cDim.Render("asks: " + shortRefusal(g.AutoRefusal))
}

func repeatRow(g repeatGroup, selected bool, w, lines int) []string {
	bar, style := spaces(1), ink
	if selected {
		bar, style = cPhos.Render("▌"), cSel
	}
	right := repeatCounts(g)
	room := max(4, w-lipgloss.Width(right)-3)
	line1 := rightAlign(bar+style.Render(truncate(g.Shape, room)), right, w)
	if lines == 1 {
		return []string{line1}
	}
	chip := repeatChip(g)
	if last := g.lastText(); last != "" {
		chip += cDim.Render(" · " + last)
	}
	return []string{line1, bar + spaces(1) + padLine(chip, max(2, w-2))}
}

func (m model) repeatsSummary() string {
	r := m.repeats
	noun := "asks"
	if r.total == 1 {
		noun = "ask"
	}
	shapes := "shapes"
	if len(r.groups) == 1 {
		shapes = "shape"
	}
	return fmt.Sprintf("%d decided %s in %d days · %d %s", r.total, noun, cmp.Or(r.days, repeatsDays), len(r.groups), shapes)
}

func (m model) repeatsList(w, h int) string {
	r := m.repeats
	rowH := m.repeatRowH()
	body := max(1, h-1)
	start, end, above, below := windowRows(len(r.groups), r.cursor, body, rowH)
	out := []string{cDim.Render(truncate(m.repeatsSummary(), w))}
	if above > 0 {
		out = append(out, moreMarker("▲", above, w))
	}
	for i := start; i < end; i++ {
		out = append(out, repeatRow(r.groups[i], i == r.cursor, w, rowH)...)
	}
	if below > 0 {
		out = append(out, moreMarker("▼", below, w))
	}
	return strings.Join(out, "\n")
}

func (m model) repeatsNotice() (string, bool) {
	r := m.repeats
	switch {
	case !r.loaded && r.err != "":
		return cRed.Render(cleanLine(r.err)) + "\n" + cDim.Render("r tries again"), true
	case !r.loaded:
		return cDim.Render("loading repeats…"), true
	case len(r.groups) == 0:
		return cDim.Render(fmt.Sprintf("nothing was asked and decided in the last %d days", cmp.Or(r.days, repeatsDays))), true
	}
	return "", false
}

func repeatButtons(g repeatGroup, w, h int) []string {
	specs := []btnSpec{{"⚡", "Grant…", "g", colPending, g.grantRefusal() == ""}}
	if h < fullBtnRows {
		return []string{compactButtons(specs, w)}
	}
	return buttonRow(specs, w)
}

func repeatFields(g repeatGroup) []fieldRow {
	asked := strconv.Itoa(g.Count) + "×"
	for _, p := range []struct {
		n    int
		word string
	}{{g.Approved, "approved"}, {g.Denied, "denied"}, {g.TimedOut, "timed out"}} {
		if p.n > 0 {
			asked += fmt.Sprintf(" · %d %s", p.n, p.word)
		}
	}
	status, tone := "asks — "+cmp.Or(g.AutoRefusal, "this would ask"), "dim"
	if g.AutoNow {
		status, tone = "auto now — this would run without asking today", "pass"
	}
	rows := []fieldRow{{Label: "Asked", Value: asked, Tone: "ink", Wrap: true}}
	if last := strings.TrimPrefix(g.lastText(), "last "); last != "" {
		rows = append(rows, fieldRow{Label: "Last", Value: last, Tone: "ink"})
	}
	rows = append(rows,
		fieldRow{Label: "Status", Value: status, Tone: tone, Wrap: true},
		fieldRow{Label: "Creds", Value: credsValueOf(g.Creds), Tone: "ink", Wrap: true},
		fieldRow{Label: "Profile", Value: cmp.Or(g.Profile, "none"), Tone: "ink"},
	)
	if g.AWSProfile != "" {
		rows = append(rows, fieldRow{Label: "AWS", Value: g.AWSProfile, Tone: "ink", Wrap: true})
	}
	rows = append(rows,
		fieldRow{Label: "Session", Value: sessionValue(g.Session), Tone: sessionToneOf(g.Session), Wrap: true},
		fieldRow{Label: "Commands", Value: strconv.Itoa(g.Distinct) + " distinct", Tone: "ink"},
	)
	return rows
}

func repeatTitle(label string, w int) string {
	return cPhos.Render(label) + spaces(1) + rule(max(0, w-lipgloss.Width(label)-1))
}

func (m model) repeatDetail(g *repeatGroup, w, h int) string {
	if g == nil {
		return cDim.Render("no repeat selected")
	}
	var foot []string
	if why := g.grantRefusal(); why != "" {
		for _, line := range wrapKeep("can't grant: "+why, w) {
			foot = append(foot, cYellow.Render(line))
		}
	}
	foot = append(foot, repeatButtons(*g, w, h-len(foot))...)
	var body []string
	if len(g.Argv) > 0 {
		label := "Grant uses"
		if g.ArgvCount > 0 {
			label += fmt.Sprintf(" · most asked %d×", g.ArgvCount)
		}
		body = append(body, repeatTitle(label, w))
		body = append(body, commandLines(&event{Argv: g.Argv}, w, ink, cYellow)...)
	}
	if g.latestDiffers() || len(g.Argv) == 0 {
		body = append(body, repeatTitle("Latest", w))
		for _, line := range wrapKeep(cmp.Or(g.Latest, "(no command)"), w) {
			body = append(body, ink.Render(line))
		}
	}
	body = append(body, "")
	body = append(body, strings.Split(strings.TrimRight(renderFieldGrid(repeatFields(*g), w), "\n"), "\n")...)
	if len(g.Examples) > 1 {
		body = append(body, "", repeatTitle("Examples", w))
		for _, e := range g.Examples {
			count := strconv.Itoa(e.Count) + "× "
			body = append(body, cDim.Render(count)+ink.Render(truncate(e.Command, max(2, w-lipgloss.Width(count)))))
		}
	}
	return fitLines(strings.Join(body, "\n"), w, max(0, h-len(foot))) + "\n" + strings.Join(foot, "\n")
}

func (m model) repeatsBody(w, h int) string {
	if notice, ok := m.repeatsNotice(); ok {
		return notice
	}
	if m.layout() == layoutTwoPane {
		lw := listWidth(w)
		rw := w - lw - 3
		return joinPanes(m.repeatsList(lw, h), m.repeatDetail(m.selectedRepeat(), rw, h), lw, rw, h)
	}
	if m.repeats.detail {
		return fitLines(m.repeatDetail(m.selectedRepeat(), w, h), w, h)
	}
	return fitLines(m.repeatsList(w, h), w, h)
}
