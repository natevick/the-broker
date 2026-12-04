package main

import (
	"cmp"
	"fmt"
	"math"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

type editorKind int

const (
	kindCreate editorKind = iota
	kindFromPending
	kindEdit
	kindExtend
)

const (
	fieldPattern = iota
	fieldDuration
	fieldNote
	fieldProfile
	fieldCreds
	fieldAWS
	fieldCount
	fieldScope = fieldCount
)

// patternLimit is the pattern field width and the broker's match cap.
const (
	patternLimit     = 500
	editorCutRefusal = "the request is cut off here: enlarge the window to read all of it"
)

var fieldLabels = []string{"pattern", "duration", "note", "profile", "creds", "aws profile"}

// editor is the grant create / edit / extend form. Duration is set to 15m in
// newEditor and nowhere else, so reopening never keeps the previous value.
type editor struct {
	kind        editorKind
	fields      []int
	focus       int
	inputs      []field
	note        string
	prefill     string
	requestID   int
	idLabel     string
	grantID     string
	contextFrom *event
	grant       *grant
	ref         int
	// scopeThis pins the grant to the requesting session. scopeFixed means the
	// toggle is off: direct create has no session, and an unverified request
	// cannot be pinned.
	scopeThis  bool
	scopeFixed bool
	err        string
}

func newEditor(kind editorKind) *editor {
	e := &editor{kind: kind, inputs: make([]field, fieldCount)}
	for i := range e.inputs {
		limit := patternLimit
		if i == fieldNote {
			limit = 200
		}
		if i == fieldDuration {
			limit = 32
		}
		in := newField(limit)
		if i == fieldDuration {
			in.SetValue("15m")
		}
		e.inputs[i] = in
	}
	switch kind {
	case kindExtend:
		e.fields = []int{fieldDuration}
	case kindEdit:
		// Extend is the only way to change expiry.
		e.fields = []int{fieldPattern, fieldNote}
	case kindFromPending:
		e.fields = []int{fieldPattern, fieldDuration, fieldNote}
	default:
		e.fields = []int{fieldPattern, fieldDuration, fieldNote, fieldProfile, fieldCreds, fieldAWS}
		e.scopeFixed = true
	}
	return e
}

// setScopeFrom defaults a from-pending grant to the requesting session when
// that session was verified. Anything else stays on all sessions.
func (e *editor) setScopeFrom(r *event) {
	e.scopeThis = false
	e.scopeFixed = true
	if r == nil || r.Session == nil {
		return
	}
	if r.Session.Status == "verified" || r.Session.Status == "mismatch" {
		e.scopeThis = true
		e.scopeFixed = false
		e.fields = append(e.fields, fieldScope)
	}
}

func (e *editor) pattern() string  { return e.inputs[fieldPattern].Value() }
func (e *editor) duration() string { return e.inputs[fieldDuration].Value() }

func (e *editor) prefillBlocked() bool { return e.note != "" && e.pattern() == e.prefill }

func (e *editor) focusCurrent() tea.Cmd {
	if e == nil || len(e.fields) == 0 {
		return nil
	}
	for i := range e.inputs {
		e.inputs[i].Blur()
	}
	if e.onSubmit() || e.fields[e.focus] == fieldScope {
		return nil
	}
	return e.inputs[e.fields[e.focus]].Focus()
}

func (e *editor) onSubmit() bool { return e.focus == len(e.fields) }

func (e *editor) focusNext(delta int) tea.Cmd {
	n := len(e.fields) + 1
	e.focus = (e.focus + delta + n) % n
	return e.focusCurrent()
}

func (m *model) openEditor(e *editor) {
	m.editor = e
	m.clearFlash()
	m.resize()
}

func (m *model) closeEditor() {
	m.editor = nil
	m.clearFlash()
	m.resize()
}

func grantable(r *event) bool { return r.Grantable && !r.Root }

func grantRefusal(r *event) string {
	switch {
	case r.Root:
		return "Grant is not available for root requests"
	case !r.Grantable:
		return "This request can't be turned into a grant"
	}
	return ""
}

func (m *model) openFromPending() tea.Cmd {
	r := m.selected()
	if r == nil {
		return nil
	}
	if note := grantRefusal(r); note != "" {
		m.setFlash(flashInfo, note)
		return nil
	}
	e := newEditor(kindFromPending)
	pat, note := patternPrefill(r.Argv)
	if n := len([]rune(pat)); n > e.inputs[fieldPattern].CharLimit {
		e.inputs[fieldPattern].CharLimit = n
	}
	e.inputs[fieldPattern].SetValue(pat)
	e.prefill, e.note = e.pattern(), note
	e.requestID = r.RequestID
	e.idLabel = m.shortID(r.RequestID)
	cp := *r
	e.contextFrom = &cp
	e.setScopeFrom(e.contextFrom)
	m.openEditor(e)
	return e.focusCurrent()
}

func (m *model) openCreate() tea.Cmd {
	e := newEditor(kindCreate)
	m.openEditor(e)
	return e.focusCurrent()
}

func (m *model) openEdit() tea.Cmd {
	g := m.selectedGrant()
	if g == nil {
		return nil
	}
	e := newEditor(kindEdit)
	e.inputs[fieldPattern].SetValue(g.Match)
	e.inputs[fieldNote].SetValue(g.Note)
	e.grantID = g.ID
	cp := *g
	e.grant = &cp
	m.openEditor(e)
	return e.focusCurrent()
}

func (m *model) openExtend() tea.Cmd {
	g := m.selectedGrant()
	if g == nil {
		return nil
	}
	e := newEditor(kindExtend)
	e.grantID = g.ID
	cp := *g
	e.grant = &cp
	m.openEditor(e)
	return e.focusCurrent()
}

// durationPhrase describes durationWire(raw), the value the grant payload
// will send. `indefinite` is "until revoked" and `until-midnight` is
// "until midnight". Other wire values are "for X", including a millisecond
// count. Aliases such as INDEFINITE are not rewritten: the summary would
// otherwise claim a duration the broker will not store.
func durationPhrase(raw string) string {
	w := durationWire(raw)
	s, ok := w.(string)
	if !ok {
		if ms, isMs := w.(int64); isMs {
			return "for " + humanMs(ms)
		}
		return "for " + fmt.Sprint(w)
	}
	s = strings.TrimSpace(cleanLine(s))
	switch s {
	case "indefinite":
		return "until revoked"
	case "until-midnight":
		return "until midnight"
	case "":
		return "for (blank)"
	default:
		return "for " + s
	}
}

// humanMs reads a millisecond duration back as the largest whole unit, so the
// summary says "for 30m" for the 1800000 that is sent.
func humanMs(ms int64) string {
	for _, u := range []struct {
		n    int64
		name string
	}{{86_400_000, "d"}, {3_600_000, "h"}, {60_000, "m"}, {1000, "s"}} {
		if ms >= u.n && ms%u.n == 0 {
			return fmt.Sprintf("%d%s", ms/u.n, u.name)
		}
	}
	return fmt.Sprintf("%dms", ms)
}

// summaryText is the plain-English grant, recomputed from the fields. warn is
// the wildcard callout, empty when the pattern has no `*` or `**`.
func (e *editor) summaryText() (body, warn string) {
	if e == nil || e.kind == kindExtend {
		return "", ""
	}
	pattern := cleanLine(e.pattern())
	if pattern == "" {
		pattern = "(blank)"
	}
	warn = wildcardCallout(pattern)
	creds, profile, aws := e.summaryContext()
	body = "Auto-approve `" + pattern + "` from " + e.summaryScope() +
		" with " + creds + ", " + profile + ", " + aws + ", " + e.expiryPhrase() + "."
	if e.kind == kindFromPending {
		body += " Then approve " + cmp.Or(e.idLabel, fmt.Sprintf("#%d", e.requestID)) + "."
	}
	return body, warn
}

func (e *editor) expiryPhrase() string {
	if e.kind == kindEdit {
		return "expiry unchanged"
	}
	return durationPhrase(e.duration())
}

func (e *editor) summaryScope() string {
	if e.kind == kindEdit && e.grant != nil {
		return grantScopePhrase(*e.grant)
	}
	if e.kind != kindFromPending || !e.scopeThis || e.scopeFixed {
		return "all sessions"
	}
	id := ""
	mismatch := ""
	if e.contextFrom != nil && e.contextFrom.Session != nil {
		id = cleanLine(e.contextFrom.Session.ID)
		if e.contextFrom.Session.Status == "mismatch" {
			mismatch = " ID mismatch"
		}
	}
	if id == "" {
		return "this session" + mismatch
	}
	return "this session " + id + mismatch
}

func (e *editor) summaryContext() (creds, profile, aws string) {
	var list []string
	var prof, awsLine string
	if e.kind == kindFromPending && e.contextFrom != nil {
		r := e.contextFrom
		for _, c := range r.Credentials {
			if s := cleanLine(c); s != "" {
				list = append(list, s)
			}
		}
		prof = cleanLine(r.Profile)
		if r.AWS != nil {
			var parts []string
			for _, p := range []string{cleanLine(r.AWS.Profile), cleanLine(r.AWS.AccountID), cleanLine(r.AWS.RoleName)} {
				if p != "" {
					parts = append(parts, p)
				}
			}
			if len(parts) > 0 {
				awsLine = strings.Join(parts, " ")
			}
		}
	} else if e.kind == kindEdit && e.grant != nil {
		g := e.grant
		for _, c := range g.Creds {
			if s := cleanLine(c); s != "" {
				list = append(list, s)
			}
		}
		prof = cleanLine(g.Profile)
		var parts []string
		for _, p := range []string{cleanLine(g.AWSProfile), cleanLine(g.AWSAccountID), cleanLine(g.AWSRoleName)} {
			if p != "" {
				parts = append(parts, p)
			}
		}
		awsLine = strings.Join(parts, " ")
	} else {
		for _, part := range strings.Split(e.inputs[fieldCreds].Value(), ",") {
			if s := cleanLine(strings.TrimSpace(part)); s != "" {
				list = append(list, s)
			}
		}
		prof = cleanLine(strings.TrimSpace(e.inputs[fieldProfile].Value()))
		if a := cleanLine(strings.TrimSpace(e.inputs[fieldAWS].Value())); a != "" {
			awsLine = a
		}
	}
	creds = "no creds"
	if len(list) > 0 {
		creds = strings.Join(list, ", ")
	}
	profile = "no profile"
	if prof != "" {
		profile = "profile " + prof
	}
	aws = "no AWS"
	if awsLine != "" {
		aws = "AWS " + awsLine
	}
	return creds, profile, aws
}

// submitEditor sends the pattern exactly as typed. It does not trim it and it
// does not add `*` or `**`. Duration is the only field rewritten, into a value
// the broker already accepts.
//
// A from-pending grant.create is the approval. paneapproval settles that
// request only after the grant is stored. This function does not send
// approve: doing it first would decide the request with no grant, and doing
// it after a failure would approve a request the broker left pending.
func (m *model) submitEditor() {
	e := m.editor
	if e == nil {
		return
	}
	if m.editorCut() {
		e.err = editorCutRefusal
		return
	}
	if e.prefillBlocked() {
		e.err = e.note
		return
	}
	pattern := e.inputs[fieldPattern].Value()
	dur := durationWire(e.inputs[fieldDuration].Value())
	note := e.inputs[fieldNote].Value()
	if e.kind == kindExtend {
		if _, _, ok := e.newExpiry(clock()); !ok {
			e.err = "not a valid duration"
			return
		}
	}
	e.ref = m.nextRef()
	e.err = ""
	switch e.kind {
	case kindExtend:
		m.writeJSON(map[string]any{
			"type": "grant.extend", "ref": e.ref, "id": e.grantID, "duration": dur,
		})
	case kindEdit:
		m.writeJSON(map[string]any{
			"type": "grant.edit", "ref": e.ref, "id": e.grantID, "match": pattern, "note": note,
		})
	default:
		body := map[string]any{
			"type": "grant.create", "ref": e.ref, "match": pattern, "duration": dur, "note": note,
		}
		if e.kind == kindFromPending {
			body["requestId"] = e.requestID
			body["scope"] = "all"
			if e.scopeThis && !e.scopeFixed {
				body["scope"] = "request"
			}
		} else {
			body["scope"] = "all"
			if p := strings.TrimSpace(e.inputs[fieldProfile].Value()); p != "" {
				body["profile"] = p
			}
			if a := strings.TrimSpace(e.inputs[fieldAWS].Value()); a != "" {
				body["awsProfile"] = a
			}
			if c := strings.TrimSpace(e.inputs[fieldCreds].Value()); c != "" {
				var creds []string
				for _, part := range strings.Split(c, ",") {
					part = strings.TrimSpace(part)
					if part != "" {
						creds = append(creds, part)
					}
				}
				if len(creds) > 0 {
					body["creds"] = creds
				}
			}
		}
		m.writeJSON(body)
	}
}

func (m model) editorKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	e := m.editor
	key := msg.String()
	switch key {
	case "esc":
		m.closeEditor()
		return m, nil
	case "ctrl+s":
		m.submitEditor()
		return m, nil
	case "enter":
		if e.onSubmit() {
			m.submitEditor()
			return m, nil
		}
		return m, e.focusNext(1)
	case "tab":
		return m, e.focusNext(1)
	case "shift+tab":
		return m, e.focusNext(-1)
	}
	if e.onSubmit() {
		return m, nil
	}
	id := e.fields[e.focus]
	if key == "left" || key == "right" {
		delta := 1
		if key == "left" {
			delta = -1
		}
		switch id {
		case fieldDuration:
			e.inputs[fieldDuration].SetValue(grantDurations.step(e.duration(), delta))
			return m, nil
		case fieldScope:
			e.scopeThis = delta < 0
			return m, nil
		}
	}
	if id == fieldScope {
		return m, nil
	}
	var cmd tea.Cmd
	e.inputs[id], cmd = e.inputs[id].Update(msg)
	return m, cmd
}

func untilMidnight(now time.Time) time.Duration {
	y, mo, d := now.Date()
	return time.Date(y, mo, d+1, 0, 0, 0, 0, now.Location()).Sub(now)
}

const maxExpiryMs = int64(math.MaxInt64 / int64(time.Millisecond))

var presetDurations = map[string]time.Duration{"15m": 15 * time.Minute, "1h": time.Hour, "8h": 8 * time.Hour}

func (e *editor) newExpiry(now time.Time) (d time.Duration, label string, ok bool) {
	return expiryOf(e.duration(), now)
}

func expiryOf(raw string, now time.Time) (d time.Duration, label string, ok bool) {
	switch w := durationWire(raw).(type) {
	case int64:
		if w <= 0 || w > maxExpiryMs {
			return 0, "", false
		}
		return time.Duration(w) * time.Millisecond, "", true
	case string:
		switch w {
		case "indefinite":
			return 0, "indefinite", true
		case "until-midnight":
			return untilMidnight(now), "until midnight", true
		}
		if d, preset := presetDurations[w]; preset {
			return d, "", true
		}
	}
	return 0, "", false
}

func (e *editor) expiryChangeLine(now time.Time) string {
	if e.grant == nil {
		return ""
	}
	cur, curLeft := "indefinite", time.Duration(0)
	if e.grant.ExpiresAt != nil {
		curLeft = time.UnixMilli(*e.grant.ExpiresAt).Sub(now)
		cur = humanDur(curLeft) + " left"
		if curLeft <= 0 {
			cur = "expired"
		}
	}
	d, label, ok := e.newExpiry(now)
	if !ok {
		return ink.Render("now "+cur+" → ") + cRed.Render("not a valid duration")
	}
	target := cmp.Or(label, humanDur(d)+" from now")
	shorter := false
	switch {
	case label == "indefinite":
	case e.grant.ExpiresAt == nil:
		shorter = true
	default:
		shorter = d < curLeft
	}
	line := ink.Render("now " + cur + " → " + target)
	if shorter {
		line += " " + cYellow.Render("(shorter)")
	}
	return line
}
