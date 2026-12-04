package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

// unreadableAudit is the only text a `{` audit line may show when it cannot
// be read as an entry. The raw JSON is not rendered: it can carry command
// output.
const unreadableAudit = "(unreadable audit entry)"

// activityView is one audit line the way the activity tab shows it.
// Raw is set when the line is not an audit entry; the other fields stay empty.
type activityView struct {
	Raw       string
	Glyph     string
	Tone      string
	Command   string
	Decision  string
	Tail      string
	Time      string
	Exit      string
	Dur       string
	RequestID int
	Kind      string
}

func presentActivity(line string, grants []grant) activityView {
	fields, ok := auditFields(line)
	if !ok {
		return undecodableActivity(line)
	}
	action, _ := jsonString(fields["action"])
	decisionRaw, _ := jsonString(fields["decision"])
	if cleanLine(action) == "" && cleanLine(decisionRaw) == "" {
		return undecodableActivity(line)
	}
	// User-influenced fields are strings or they are ignored. A number in
	// `reason` must not fail the whole entry and fall back to the raw line.
	reason, _ := jsonString(fields["reason"])
	profile, _ := jsonString(fields["profile"])
	decisionReason, _ := jsonString(fields["decisionReason"])
	grantID, _ := jsonString(fields["grantId"])
	session := auditSession(fields["session"])
	decision := cleanLine(decisionRaw)
	why := cleanLine(decisionReason)
	id := cleanLine(grantID)
	v := activityView{Command: cleanLine(action), Kind: "decision", Time: auditClock(fields["timestamp"])}
	if n, ok := jsonInt(fields["requestId"]); ok {
		v.RequestID = int(n)
	}
	// A command allowed by a grant is the grant, not a plain allow. The note
	// comes from the grants the pane already has. A missing grant omits it.
	switch {
	case decision == "mode":
		v.Kind = "mode"
		v.Glyph, v.Tone = "⚑", modeTone(cleanLine(modeOf(fields)))
		v.Command, v.Decision = modeEntry(cleanLine(modeOf(fields)), why)
	case id != "" && strings.HasPrefix(why, "Allowed by grant"):
		v.Kind = "grant"
		v.Glyph = "◆"
		v.Tone = "phos"
		v.Decision = grantAllowedLine(id, session, grants)
	default:
		if strings.HasPrefix(decision, "grant-") {
			v.Kind = decision
		}
		v.Glyph = activityGlyph(decision)
		v.Tone = activityTone(decision)
		v.Decision = activityDecision(decision, why, cleanLine(profile), cleanLine(reason), id)
		if phrase := sessionPhrase(session); phrase != "" && !strings.HasPrefix(decision, "grant-") && !policyDecided(why) {
			if v.Decision != "" {
				v.Decision += "  " + phrase
			} else {
				v.Decision = phrase
			}
		}
	}
	if exitCode, dur, ok := auditResult(fields["result"]); ok {
		v.Exit = fmt.Sprintf("exit %d", exitCode)
		v.Tail = v.Exit
		if dur != nil {
			v.Dur = formatDurationMs(*dur)
			v.Tail += " · " + v.Dur
		}
	}
	return v
}

func policyDecided(reason string) bool {
	switch reason {
	case "Allowed by policy rule", "Denied by policy rule", "Bypass mode active", "Proxy in lockdown mode":
		return true
	}
	return false
}

func modeOf(fields map[string]json.RawMessage) string {
	m, _ := jsonString(fields["mode"])
	return m
}

func modeTone(mode string) string {
	switch mode {
	case "bypass":
		return "flake"
	case "lockdown":
		return "fail"
	case "normal":
		return "pass"
	}
	return "dim"
}

func modeEntry(mode, reason string) (command, decision string) {
	command = "mode → " + cmp.Or(mode, "unknown")
	switch {
	case strings.HasPrefix(reason, "bypass for "):
		return command, "bypass for " + humanBypassArg(strings.TrimPrefix(reason, "bypass for "))
	case mode == "normal":
		return command, "back to policy"
	case mode == "lockdown":
		return command, "every request refused"
	}
	return command, cleanLine(reason)
}

func humanBypassArg(arg string) string {
	arg = strings.TrimSpace(arg)
	if ms, err := strconv.ParseInt(arg, 10, 64); err == nil && ms > 0 {
		return humanDur(time.Duration(ms) * time.Millisecond)
	}
	return strings.ReplaceAll(arg, "-", " ")
}

func auditClock(raw json.RawMessage) string {
	ts, ok := jsonString(raw)
	if !ok {
		return ""
	}
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(ts))
	if err != nil {
		return ""
	}
	return t.Local().Format("15:04")
}

// undecodableActivity never returns a `{` line. Command output lives in
// those objects, so the row is a placeholder plus a timestamp when that
// field is a string.
func undecodableActivity(line string) activityView {
	if !strings.HasPrefix(strings.TrimLeft(line, " \t"), "{") {
		return activityView{Raw: cleanLine(line)}
	}
	raw := unreadableAudit
	if ts := auditTimestamp(line); ts != "" {
		raw = ts + " " + unreadableAudit
	}
	return activityView{Raw: raw}
}

func auditTimestamp(line string) string {
	fields, ok := auditFields(line)
	if !ok {
		return ""
	}
	ts, ok := jsonString(fields["timestamp"])
	if !ok {
		return ""
	}
	return cleanLine(ts)
}

func auditFields(line string) (map[string]json.RawMessage, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(line), &fields) != nil || fields == nil {
		return nil, false
	}
	return fields, true
}

// jsonString accepts only a JSON string. Numbers, objects, and arrays are
// not displayed.
func jsonString(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

func auditSession(raw json.RawMessage) *approvalSession {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return nil
	}
	s := &approvalSession{}
	if v, ok := jsonString(obj["id"]); ok {
		s.ID = v
	}
	if v, ok := jsonString(obj["status"]); ok {
		s.Status = v
	}
	if v, ok := jsonString(obj["herdrPane"]); ok {
		s.HerdrPane = v
	}
	if v, ok := jsonString(obj["claims"]); ok {
		s.Claims = v
	}
	return s
}

// auditResult reads the exit code and duration only. stdout and stderr are
// command output and are never copied onto the activity row.
func auditResult(raw json.RawMessage) (exitCode int, dur *int64, ok bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, nil, false
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return 0, nil, false
	}
	n, hasExit := jsonInt(obj["exitCode"])
	if !hasExit {
		return 0, nil, false
	}
	if d, hasDur := jsonInt(obj["durationMs"]); hasDur {
		return int(n), &d, true
	}
	return int(n), nil, true
}

// grantAllowedLine is "Grant #<id> (session <label>) — <note>". The note is
// omitted when this pane has no grant with that id, or the grant has none.
func grantAllowedLine(id string, session *approvalSession, grants []grant) string {
	// The grant's own scope wins: an all-sessions grant is not "session <caller>".
	scope := ""
	if session != nil {
		scope = "session " + cleanLine(session.ID)
	}
	note := ""
	for i := range grants {
		g := &grants[i]
		if g.ID != id && cleanLine(g.ID) != id {
			continue
		}
		note = cleanLine(g.Note)
		switch {
		case !g.Session.Pinned:
			scope = "all sessions"
		case g.Session.Label != "":
			scope = "session " + cleanLine(g.Session.Label)
		}
		break
	}
	s := "Grant #" + id
	if scope != "" && scope != "session " {
		s += " (" + scope + ")"
	}
	if note != "" {
		s += " — " + note
	}
	return s
}

func formatActivity(line string) string {
	v := presentActivity(line, nil)
	if v.Raw != "" {
		return v.Raw
	}
	parts := []string{v.Glyph + " " + v.Command}
	if v.Decision != "" {
		parts = append(parts, v.Decision)
	}
	if v.Tail != "" {
		parts = append(parts, v.Tail)
	}
	return strings.Join(parts, "\n")
}

func activityTone(decision string) string {
	switch {
	case strings.HasPrefix(decision, "grant-"):
		return "phos"
	case decision == "allow" || decision == "approved":
		return "pass"
	case decision == "deny" || decision == "denied" || decision == "timeout" || decision == "lockdown":
		return "fail"
	default:
		return "dim"
	}
}

func activityGlyph(decision string) string {
	switch activityTone(decision) {
	case "pass":
		return "✓"
	case "fail":
		return "✗"
	case "phos":
		return "◆"
	default:
		return "·"
	}
}

func activityDecision(decision, reason, profile, why, grantID string) string {
	if strings.HasPrefix(decision, "grant-") {
		return grantDecisionLine(grantID, reason)
	}
	switch reason {
	case "Allowed by policy rule", "Denied by policy rule":
		return reason
	}
	if rule, ok := strings.CutPrefix(reason, "auto-approved read: "); ok && decision == "allow" {
		return "auto · read — " + rule
	}
	if strings.HasPrefix(reason, "Approved by the operator") {
		return nateDecision("Approved by the operator", profile, why, reason)
	}
	if reason == "Denied by the operator" {
		return nateDecision("Denied by the operator", profile, why, reason)
	}
	switch decision {
	case "deny", "denied", "timeout", "lockdown":
		if reason == "" {
			return "Refused: " + decision
		}
		if strings.HasPrefix(reason, "Refused:") {
			return reason
		}
		return "Refused: " + reason
	}
	if reason != "" {
		return reason
	}
	return decision
}

func nateDecision(who, profile, why, decisionReason string) string {
	// The allowlisted rule stays on the line whether or not the request
	// carried its own reason. Dropping it hid which rule approved the command.
	allow := ""
	const prefix = "Approved by the operator + allowlisted "
	if strings.HasPrefix(decisionReason, prefix) {
		if rule := strings.TrimSpace(decisionReason[len(prefix):]); rule != "" {
			allow = "+ allowlisted " + rule
		}
	}
	s := who
	if profile != "" {
		s += " · " + profile
	}
	if why != "" {
		s += " — " + why
	}
	if allow != "" {
		s += " " + allow
	}
	return s
}

// grantAuditReason is "<id> expires <when> uses <n> · <scope> - <note>".
// The note is split once, so a note may itself contain " - ".
func grantDecisionLine(id, reason string) string {
	scope, note := "", ""
	if i := strings.Index(reason, " · "); i >= 0 {
		rest := reason[i+len(" · "):]
		if j := strings.Index(rest, " - "); j >= 0 {
			scope = strings.TrimSpace(rest[:j])
			note = strings.TrimSpace(rest[j+len(" - "):])
		} else {
			scope = strings.TrimSpace(rest)
		}
	}
	if id == "" {
		if i := strings.Index(reason, " "); i > 0 {
			id = reason[:i]
		}
	}
	if scope == "" {
		scope = "grant"
	}
	s := "Grant #" + id + " (" + scope + ")"
	if note != "" {
		s += " — " + note
	}
	return s
}

func formatDurationMs(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	if ms < 60_000 {
		sec := float64(ms) / 1000
		s := fmt.Sprintf("%.1f", sec)
		s = strings.TrimSuffix(s, ".0")
		return s + "s"
	}
	return humanDur(time.Duration(ms) * time.Millisecond)
}

var activityFilters = []string{"all", "approved", "denied", "grant", "mode", repeatsFilter}

func activityKept(v activityView, filter string) bool {
	switch filter {
	case "approved":
		return v.Raw == "" && (v.Tone == "pass" || v.Kind == "grant") && v.Kind != "mode"
	case "denied":
		return v.Raw == "" && v.Tone == "fail" && v.Kind != "mode"
	case "grant":
		return v.Kind == "grant" || strings.HasPrefix(v.Kind, "grant-")
	case "mode":
		return v.Kind == "mode"
	case repeatsFilter:
		return false
	}
	return true
}

func foldActivity(lines []string, grants []grant, filter string) []activityView {
	views := make([]activityView, len(lines))
	for i, line := range lines {
		views[i] = presentActivity(line, grants)
	}
	out := make([]activityView, 0, len(views))
	for i, v := range views {
		next := i + 1
		if v.Kind == "grant-use" && v.RequestID != 0 && next < len(views) && views[next].Raw == "" && views[next].RequestID == v.RequestID {
			continue
		}
		if activityKept(v, filter) {
			out = append(out, v)
		}
	}
	return out
}

func (m model) activityFilter() string { return activityFilters[m.afilter%len(activityFilters)] }

func (m model) activityEntries() []activityView {
	return foldActivity(m.activity, m.grants, m.activityFilter())
}

func (m model) activitySel(n int) int {
	if n == 0 {
		return 0
	}
	if !m.apinned {
		return n - 1
	}
	return clamp(m.acursor, 0, n-1)
}

const (
	activityExitCols = 6
	activityDurCols  = 6
	activityTimeCols = 5
)

func activityRightBlock(v activityView) string {
	exit, dur := strings.Repeat(" ", activityExitCols), strings.Repeat(" ", activityDurCols)
	sep := spaces(3)
	exitStyle := cDim
	if v.Exit != "" {
		exit = padRight(v.Exit, activityExitCols)
		if v.Exit != "exit 0" {
			exitStyle = cRed
		}
		sep = cDim.Render(" · ")
		dur = padRight(v.Dur, activityDurCols)
	}
	clock := padRight(v.Time, activityTimeCols)
	return exitStyle.Render(exit) + sep + cDim.Render(dur) + spaces(2) + cDim.Render(clock)
}

func activityRow(v activityView, selected bool, w int) []string {
	bar := spaces(1)
	if selected {
		bar = cPhos.Render("▌")
	}
	if v.Raw != "" {
		style := cDim
		if selected {
			style = ink
		}
		return []string{bar + style.Render(truncate(v.Raw, max(2, w-1))), ""}
	}
	right := activityRightBlock(v)
	cmdStyle := ink
	if selected {
		cmdStyle = cSel
	}
	room := max(4, w-lipgloss.Width(right)-4)
	line1 := rightAlign(bar+toneStyle(v.Tone).Render(v.Glyph)+spaces(1)+cmdStyle.Render(truncate(v.Command, room)), right, w)
	line2 := bar + spaces(2) + cDim.Render(truncate(v.Decision, max(2, w-3)))
	return []string{line1, line2}
}

func (m model) activityBody(w, h int) string {
	if m.repeatsOn() {
		return m.repeatsBody(w, h)
	}
	entries := m.activityEntries()
	if len(entries) == 0 {
		text := "no audit lines yet"
		if len(m.activity) > 0 {
			text = "nothing matches the " + m.activityFilter() + " filter"
		}
		return cDim.Render(text)
	}
	sel := m.activitySel(len(entries))
	start, end, above, below := windowRows(len(entries), sel, h, 2)
	var out []string
	if above > 0 {
		out = append(out, moreMarker("▲", above, w))
	}
	for i := start; i < end; i++ {
		out = append(out, activityRow(entries[i], i == sel, w)...)
	}
	if below > 0 {
		out = append(out, moreMarker("▼", below, w))
	}
	return strings.Join(out, "\n")
}
