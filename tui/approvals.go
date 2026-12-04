package main

import (
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

const (
	listMinW     = 44
	listMaxW     = 64
	fullBtnRows  = 14
	marksRefusal = "approve is one at a time — Esc to clear marks"
	cutRefusal   = "command is cut off: PgDn/PgUp until all of it is on screen, or d to deny"
)

func typeOf(r *event) (string, lipgloss.Color) {
	switch {
	case r.Root:
		return "ROOT", colFail
	case r.AWS != nil:
		return "AWS", colRunning
	case len(r.Credentials) > 0:
		return "CREDS", colPending
	}
	return "COMMAND", colAccent
}

func (m model) workspaceOf(s *approvalSession) string {
	if s == nil {
		return ""
	}
	pane := cleanLine(s.HerdrPane)
	if pane == "" {
		return ""
	}
	for _, p := range m.sessions {
		if p.Machine == "" && cleanLine(p.PaneID) == pane {
			return cleanLine(p.Workspace)
		}
	}
	return ""
}

func statusGlyph(s *approvalSession) (string, lipgloss.Style) {
	switch sessionToneOf(s) {
	case "pass":
		return "✓", cGreen
	case "fail":
		return "✗ mismatch", cRed
	case "flake":
		return "? unverified", cYellow
	}
	return "", cDim
}

func listLeft(r *event) string {
	if r.ExpiresAt <= 0 {
		return ""
	}
	return humanDur(timeUntil(r.ExpiresAt))
}

func (m model) countdownText(r *event) string {
	left := listLeft(r)
	if left == "" {
		return ""
	}
	if m.conn == nil {
		return cDim.Render(left)
	}
	if timeUntil(r.ExpiresAt) < 30*time.Second {
		return cRed.Render(left)
	}
	return cYellow.Render(left)
}

func (m model) isMarked(id int) bool { return m.marks[id] }

func (m model) listRow(r event, selected, marked bool, w, lines int) []string {
	offline := m.conn == nil
	bar := spaces(1)
	if selected {
		bar = cPhos.Render("▌")
	}
	markCh := cDim.Render("○")
	if marked {
		markCh = cYellow.Render("●")
	}
	id := cBold.Render(m.shortID(r.RequestID))
	tag, tagColor := typeOf(&r)
	tagText := base.Foreground(tagColor).Bold(true).Render(tag + " ")
	cmdStyle := ink
	switch {
	case offline:
		id, tagText, cmdStyle = cDim.Render(m.shortID(r.RequestID)), cDim.Render(tag+" "), cDim
	case selected:
		cmdStyle = cSel
	}
	command := commandText(&r)
	if lines == 1 {
		head := bar + markCh + spaces(1) + id + spaces(1)
		if r.Root {
			head += tagText
		}
		if left := m.countdownText(&r); left != "" {
			head += left + spaces(1)
		}
		return []string{head + cmdStyle.Render(truncate(command, max(2, w-lipgloss.Width(head))))}
	}
	line1 := rightAlign(bar+markCh+spaces(1)+id+spaces(1)+tagText, m.countdownText(&r), w)
	line2 := bar + spaces(2) + cmdStyle.Render(truncate(command, max(2, w-3)))
	if lines == 2 {
		return []string{line1, line2}
	}
	return []string{line1, line2, bar + spaces(2) + m.rowContext(&r, offline)}
}

func (m model) rowContext(r *event, offline bool) string {
	var parts []string
	if ctx := cleanLine(r.Context); ctx != "" {
		short := ctx
		if j := strings.LastIndex(ctx, "/"); j >= 0 {
			short = ctx[j+1:]
		}
		style := ctxStyle(ctx)
		if offline {
			style = cDim
		}
		parts = append(parts, style.Render(short))
	}
	if who := m.sessionBrief(r); who != "" {
		parts = append(parts, who)
	}
	if profile := cleanLine(r.Profile); profile != "" {
		parts = append(parts, cDim.Render(profile))
	}
	creds := "none"
	if len(r.Credentials) > 0 {
		creds = credsValue(*r)
	}
	parts = append(parts, cDim.Render(creds))
	return strings.Join(parts, cDim.Render(" · "))
}

func (m model) sessionBrief(r *event) string {
	if r.Session == nil {
		return ""
	}
	var parts []string
	if label := m.workspaceOf(r.Session); label != "" {
		parts = append(parts, ink.Render(label)+cDim.Render(" (claimed)"))
	}
	glyph, style := statusGlyph(r.Session)
	verifies := r.Session.Status == "verified" || r.Session.Status == "mismatch"
	id := shortSession(cleanLine(r.Session.ID))
	switch {
	case verifies && id != "":
		parts = append(parts, ink.Render(id)+spaces(1)+style.Render(glyph))
	case id != "" && len(parts) == 0:
		parts = append(parts, ink.Render(id)+spaces(1)+style.Render(glyph))
	case glyph != "":
		parts = append(parts, style.Render(glyph))
	}
	return strings.Join(parts, cDim.Render(" · "))
}

func shortSession(id string) string {
	if r := []rune(id); len(r) > 8 {
		return string(r[:8])
	}
	return id
}

func (m model) approvalList(w, h, rowH int) string {
	n := len(m.reqs)
	start, end, above, below := windowRows(n, m.selIndex(), h, rowH)
	var out []string
	if above > 0 {
		out = append(out, moreMarker("▲", above, w))
	}
	for i := start; i < end; i++ {
		r := m.reqs[i]
		out = append(out, m.listRow(r, r.RequestID == m.selID, m.isMarked(r.RequestID), w, rowH)...)
	}
	if below > 0 {
		out = append(out, moreMarker("▼", below, w))
	}
	return strings.Join(out, "\n")
}

func (m model) listRowH() int {
	switch m.layout() {
	case layoutTwoPane:
		return 3
	case layoutSingle:
		return 2
	}
	return 1
}

func (m model) stackedListH() int {
	return min(len(m.reqs)*m.listRowH(), max(4, m.bodyH()/3))
}

func (m model) detailArea() (w, h int) {
	if m.layout() == layoutTwoPane {
		lw := listWidth(m.innerW())
		return m.innerW() - lw - 3, m.bodyH()
	}
	return m.innerW(), max(1, m.bodyH()-m.stackedListH()-1)
}

func listWidth(innerW int) int { return clamp(innerW*42/100, listMinW, listMaxW) }

func (m model) approvalsBody(w, h int) string {
	if len(m.reqs) == 0 {
		return m.allClear(w, h)
	}
	r := m.selected()
	if m.layout() == layoutTwoPane {
		lw := listWidth(w)
		rw := w - lw - 3
		return joinPanes(m.approvalList(lw, h, 3), m.approvalDetail(r, rw, h), lw, rw, h)
	}
	listH := m.stackedListH()
	return fitLines(m.approvalList(w, listH, m.listRowH()), w, listH) + "\n" + rule(w) + "\n" + m.approvalDetail(r, w, max(1, h-listH-1))
}

func (m model) allClear(w, h int) string {
	var out []string
	out = append(out, cGreen.Render("✓ nothing waiting for you"), "")
	soon := expiringSoon(m.grants, clock(), 3)
	if len(soon) > 0 {
		out = append(out, cPhos.Render("Grants expiring soon"))
		for _, g := range soon {
			left := grantLeftText(g)
			out = append(out, rightAlign(spaces(2)+ink.Render(truncate(cleanLine(g.Match), w-16)), cYellow.Render(left), w))
		}
		out = append(out, "")
	}
	out = append(out, cPhos.Render("Recent decisions"))
	recent := m.log
	if len(recent) > 5 {
		recent = recent[len(recent)-5:]
	}
	if len(recent) == 0 {
		out = append(out, spaces(2)+cDim.Render("none yet"))
	}
	for _, l := range recent {
		out = append(out, spaces(2)+l)
	}
	return fitLines(strings.Join(out, "\n"), w, h)
}

func (m model) detailHeader(r *event, w int) string {
	short := m.shortID(r.RequestID)
	left := cBold.Render(short) + spaces(2)
	tag, c := typeOf(r)
	if r.Root {
		left += rootBadge()
	} else {
		left += base.Foreground(c).Bold(true).Render(tag)
	}
	if full := "#" + strconv.Itoa(r.RequestID); full != short {
		if wide := left + cDim.Render("  "+full); lipgloss.Width(wide)+16 <= w {
			left = wide
		}
	}
	right := ""
	if r.ExpiresAt > 0 {
		style := cYellow
		if timeUntil(r.ExpiresAt) < 30*time.Second {
			style = cRed
		}
		right = cDim.Render("expires in ") + style.Render(humanDur(timeUntil(r.ExpiresAt)))
	}
	if m.conn == nil {
		right = cDim.Render("stale · offline")
	}
	return rightAlign(left, right, w)
}

func (m model) detailBar(r *event, w int) string {
	if r.ExpiresAt <= 0 || r.TimeoutMs <= 0 {
		return rule(w)
	}
	filled := countdownFilled(clock().UnixMilli(), r.ExpiresAt, r.TimeoutMs, w)
	fill := cYellow
	if timeUntil(r.ExpiresAt) < 30*time.Second {
		fill = cRed
	}
	if m.conn == nil {
		fill = cDim
	}
	return fill.Render(strings.Repeat("█", filled)) + base.Foreground(colLine).Render(strings.Repeat("░", w-filled))
}

func detailFields(r event, workspace string) []fieldRow {
	var rows []fieldRow
	if ctx := cleanLine(r.Context); ctx != "" {
		rows = append(rows, fieldRow{Label: "Repo", Value: ctx, Tone: "ink", Wrap: true})
	}
	if workspace != "" {
		rows = append(rows, fieldRow{Label: "Session", Value: workspace, Tone: "ink", Suffix: " (claimed)"})
		rows = append(rows, fieldRow{Label: "", Value: sessionValue(r.Session), Tone: sessionToneOf(r.Session), Wrap: true})
	} else {
		rows = append(rows, fieldRow{Label: "Session", Value: sessionValue(r.Session), Tone: sessionToneOf(r.Session), Wrap: true})
	}
	profile := "none"
	if p := cleanLine(r.Profile); p != "" {
		profile = p
	}
	rows = append(rows,
		fieldRow{Label: "Profile", Value: profile, Tone: "ink"},
		fieldRow{Label: "Creds", Value: credsValue(r), Tone: "ink", Wrap: true},
	)
	if r.AWS != nil {
		rows = append(rows,
			fieldRow{Label: "AWS", Value: awsIdentity(r.AWS), Tone: "ink", Wrap: true},
			fieldRow{Label: "Role", Value: awsRole(r.AWS), Tone: "ink", Role: true},
		)
	}
	rows = append(rows,
		fieldRow{Label: "Timeout", Value: timeoutWindow(r), Tone: "ink"},
		alwaysRow(&r),
		fieldRow{Label: "Reason", Value: reasonText(r), Tone: "ink", Wrap: true},
	)
	return rows
}

func reasonText(r event) string {
	if why := cleanLine(r.Reason); why != "" {
		return why
	}
	return "none"
}

func timeoutWindow(r event) string {
	if r.TimeoutMs <= 0 {
		return "none"
	}
	return humanDur(time.Duration(r.TimeoutMs) * time.Millisecond)
}

func alwaysRow(r *event) fieldRow {
	if alwaysOffered(r) {
		return fieldRow{Label: "Always", Value: alwaysInstallsText(cleanLine(r.AllowAlwaysRule)), Tone: "flake", Wrap: true}
	}
	note := cleanLine(r.AllowAlwaysNote)
	if note == "" {
		note = alwaysRefusal(r)
	}
	return fieldRow{Label: "Always", Value: "not available: " + note, Tone: "dim", Wrap: true}
}

func sessionValue(s *approvalSession) string {
	if s == nil {
		return "none"
	}
	var status string
	switch s.Status {
	case "verified":
		status = "✓ verified"
	case "mismatch":
		status = "✗ ID mismatch"
	default:
		status = "unverified"
	}
	var parts []string
	if id := shortSession(cleanLine(s.ID)); id != "" && (s.Status == "verified" || s.Status == "mismatch") {
		parts = append(parts, id)
	}
	parts = append(parts, status)
	out := strings.Join(parts, " ")
	if claims := cleanLine(s.Claims); claims != "" {
		out += " · claims " + claims
	}
	if pane := cleanLine(s.HerdrPane); pane != "" {
		out += " · pane " + pane + " (claimed)"
	}
	return out
}

type detailLayout struct {
	head           []string
	middle         []string
	cmdFrom, cmdTo int
	foot           []string
	vpH            int
	more           bool
}

func (m model) detailButtons(r *event, w, h int) []string {
	guarded := m.guarded() || m.conn == nil
	if len(m.marks) > 0 {
		guarded = true
	}
	specs := []btnSpec{
		{"✓", "Approve", "a", colPass, !guarded},
		{"✗", "Deny", "d", colFail, m.conn != nil},
		{"»", "Always", "A", colAccent, !guarded && alwaysOffered(r)},
		{"⚡", "Grant…", "g", colPending, !guarded && grantable(r)},
	}
	if h < fullBtnRows {
		return []string{compactButtons(specs, w)}
	}
	return buttonRow(specs, w)
}

func (m model) armedLines(r *event, w int) []string {
	text := alwaysInstallsText(clipAlwaysText(cleanLine(r.AllowAlwaysRule)))
	lines := wrapKeep(text, w)
	out := make([]string, 0, len(lines)+1)
	for _, l := range lines {
		out = append(out, cYellow.Render(l))
	}
	return append(out, cBold.Render("Enter")+cDim.Render(" confirm · Esc cancel"))
}

func (m model) detailFoot(r *event, w, h int) []string {
	switch {
	case m.armDecision != "" && m.armID == r.RequestID:
		return m.armedLines(r, w)
	}
	return m.detailButtons(r, w, h)
}

func commandBlock(r *event, w int) []string {
	title := cPhos.Render("Command") + spaces(1) + base.Foreground(colLine).Render(strings.Repeat("─", max(0, w-8)))
	return append([]string{title}, commandLines(r, w, ink, cYellow)...)
}

func diffLines(r *event, w int) []string {
	details := cleanBlock(r.Details)
	if details == "" {
		return nil
	}
	out := []string{""}
	for _, line := range strings.Split(details, "\n") {
		style := cDim
		switch {
		case strings.HasPrefix(line, "---"), strings.HasPrefix(line, "+++"):
			style = cYellow
		case strings.HasPrefix(line, "+"):
			style = cGreen
		case strings.HasPrefix(line, "-"):
			style = cRed
		}
		for _, seg := range wrapKeep(line, w) {
			out = append(out, style.Render(seg))
		}
	}
	return out
}

func (m model) detailLayout(r *event, w, h int) detailLayout {
	d := detailLayout{head: []string{m.detailHeader(r, w), m.detailBar(r, w)}, foot: m.detailFoot(r, w, h)}
	avail := max(1, h-len(d.head)-len(d.foot))
	grid := strings.Split(strings.TrimRight(renderFieldGrid(detailFields(*r, m.workspaceOf(r.Session)), w), "\n"), "\n")
	cmd := commandBlock(r, w)
	extra := diffLines(r, w)
	normal := append(append(append([]string{}, grid...), ""), cmd...)
	normal = append(normal, extra...)
	if len(normal) <= avail {
		d.middle = normal
		d.cmdFrom, d.cmdTo = len(grid)+2, len(grid)+1+len(cmd)
	} else {
		d.middle = append(append(append([]string{}, cmd...), ""), grid...)
		d.middle = append(d.middle, extra...)
		d.cmdFrom, d.cmdTo = 1, len(cmd)
	}
	d.vpH = avail
	if len(d.middle) > avail {
		d.vpH = max(1, avail-1)
		d.more = true
	}
	return d
}

func (m *model) syncDetail() {
	r := m.selected()
	if r == nil {
		m.vp.SetContent("")
		m.vpID, m.cmdFrom, m.cmdTo = 0, 0, 0
		return
	}
	w, h := m.detailArea()
	d := m.detailLayout(r, w, h)
	m.vp.Width, m.vp.Height = w, d.vpH
	m.vp.SetContent(strings.Join(d.middle, "\n"))
	if m.vpID != r.RequestID {
		m.vp.GotoTop()
		m.vpID = r.RequestID
	}
	m.vp.SetYOffset(m.vp.YOffset)
	m.cmdFrom, m.cmdTo = d.cmdFrom, d.cmdTo
}

func (m model) commandCut() bool {
	if m.overlay {
		return false
	}
	c := m
	c.syncDetail()
	if c.selected() == nil {
		return false
	}
	w, h := c.detailArea()
	if d := c.detailLayout(c.selected(), w, h); len(d.head)+d.vpH > h {
		return true
	}
	return c.cmdFrom < c.vp.YOffset || c.cmdTo > c.vp.YOffset+c.vp.Height
}

func (m model) approvalDetail(r *event, w, h int) string {
	c := m
	c.syncDetail()
	d := c.detailLayout(r, w, h)
	lines := append([]string{}, d.head...)
	content := strings.Split(strings.Join(d.middle, "\n"), "\n")
	from := clamp(c.vp.YOffset, 0, max(0, len(content)-1))
	to := min(len(content), from+d.vpH)
	window := append([]string{}, content[from:to]...)
	for len(window) < d.vpH {
		window = append(window, "")
	}
	lines = append(lines, window...)
	if d.more {
		switch {
		case to < len(content):
			lines = append(lines, cDim.Render("▼ more (PgDn)"))
		default:
			lines = append(lines, cDim.Render("▲ more (PgUp)"))
		}
	}
	lines = append(lines, d.foot...)
	return fitLines(strings.Join(lines, "\n"), w, h)
}
