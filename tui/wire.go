package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
)

// clock is the UI clock. Tests pin it so expiry rows are exact.
var clock = time.Now

// patternPrefill is the grant-from-pending pattern: the exact command, each
// token a bare word or a "..." literal, never a `*` or `**`. note is set when
// the broker cannot store that command (a control character, a quoted command
// name, over 500 characters); the field is still filled with the closest text.
var patternEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

func patternPrefill(argv []string) (pattern, note string) {
	if len(argv) == 0 {
		return "", "this request has no command to copy. Type the pattern before creating."
	}
	parts := make([]string, len(argv))
	for i, token := range argv {
		unprintable := tokenHasControlOrFormat(token)
		quoted := unprintable || token == "" || strings.ContainsAny(token, `*"\`) || tokenHasSpace(token)
		parts[i] = token
		if quoted {
			parts[i] = `"` + patternEscaper.Replace(strings.Map(spaceIfHidden, token)) + `"`
		}
		if note == "" {
			note = unwritableTokenNote(i, token, quoted, unprintable)
		}
	}
	pattern = strings.Join(parts, " ")
	if length := patternUnits(pattern); note == "" && length > patternLimit {
		note = fmt.Sprintf("this command is %d characters as a pattern; grant patterns hold at most %d. Shorten it before creating.", length, patternLimit)
	}
	return pattern, note
}

func spaceIfHidden(r rune) rune {
	if tokenHasControlOrFormat(string(r)) {
		return ' '
	}
	return r
}

func patternUnits(pattern string) int {
	return len(utf16.Encode([]rune(pattern)))
}

func unwritableTokenNote(index int, token string, quoted, unprintable bool) string {
	n := index + 1
	switch {
	case index == 0 && quoted:
		return "the command name (token 1) must be plain text with no spaces, quotes, `*`, backslashes or hidden characters, so this exact command can't be a grant pattern. Type the pattern yourself before creating."
	case strings.ContainsAny(token, "\r\n\u2028\u2029"):
		return fmt.Sprintf("token %d has a line break, so this exact command can't be a grant pattern. Edit token %d before creating.", n, n)
	case unprintable:
		return fmt.Sprintf("token %d has a control or invisible character, so this exact command can't be a grant pattern. Edit token %d before creating.", n, n)
	}
	return ""
}

func tokenHasSpace(token string) bool {
	for _, r := range token {
		if unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

var durationRE = regexp.MustCompile(`^([0-9]+)(ms|s|m|h|d)$`)

// durationWire sends a broker duration. Presets and `indefinite` stay strings.
// `30m`, `2h`, `7d` become milliseconds, which the broker already accepts with
// no cap. An empty field is sent as typed, including whitespace-only text.
// Anything else is sent as typed so the broker's error comes back whole.
func durationWire(raw string) any {
	if strings.TrimSpace(raw) == "" {
		return raw
	}
	s := strings.TrimSpace(raw)
	switch s {
	case "15m", "1h", "8h", "until-midnight", "indefinite":
		return s
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
		if n > (1<<63-1)/60_000 {
			return s
		}
		return n * 60_000
	}
	m := durationRE.FindStringSubmatch(s)
	if m == nil {
		return s
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || n <= 0 {
		return s
	}
	var mult int64
	switch m[2] {
	case "ms":
		mult = 1
	case "s":
		mult = 1000
	case "m":
		mult = 60_000
	case "h":
		mult = 3_600_000
	case "d":
		mult = 86_400_000
	default:
		return s
	}
	if n > (1<<63-1)/mult {
		return s
	}
	return n * mult
}

func humanDur(d time.Duration) string {
	s := int64(max(0, int(d/time.Second)))
	pair := func(a int64, ua string, b int64, ub string) string {
		if b == 0 {
			return fmt.Sprintf("%d%s", a, ua)
		}
		return fmt.Sprintf("%d%s%d%s", a, ua, b, ub)
	}
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return pair(s/60, "m", s%60, "s")
	case s < 86400:
		return pair(s/3600, "h", s%3600/60, "m")
	}
	return pair(s/86400, "d", s%86400/3600, "h")
}

// grantExpiry renders a countdown, or "indefinite" when the broker sent null.
func grantExpiry(expires *int64) string {
	if expires == nil {
		return "indefinite"
	}
	return humanDur(time.UnixMilli(*expires).Sub(clock()))
}

func grantContext(g grant) string {
	var parts []string
	if len(g.Creds) > 0 {
		creds := make([]string, len(g.Creds))
		for i, c := range g.Creds {
			creds[i] = cleanLine(c)
		}
		parts = append(parts, "creds "+strings.Join(creds, ","))
	}
	if p := cleanLine(g.Profile); p != "" {
		parts = append(parts, "profile "+p)
	}
	if aws := cleanLine(g.AWSProfile); aws != "" {
		line := "aws " + aws
		if id := cleanLine(g.AWSAccountID); id != "" {
			line += " " + id
		}
		if role := cleanLine(g.AWSRoleName); role != "" {
			line += " " + role
		}
		parts = append(parts, line)
	}
	return strings.Join(parts, " ")
}

// grantSession is the scope stored on a grant. The zero value is every session,
// including a grant saved before session scope existed. A pinned scope that
// cannot be read is ended, so it is never shown as applying to every session.
type grantSession struct {
	Pinned    bool
	PID       int64
	Starttime int64
	Label     string
	Ended     bool
	Mismatch  bool
}

func grantScopePhrase(g grant) string {
	s := g.Session
	if !s.Pinned {
		return "all sessions"
	}
	if s.Ended {
		return "session ended"
	}
	phrase := "session"
	if label := cleanLine(s.Label); label != "" {
		phrase += " " + label
	}
	if s.Mismatch {
		phrase += " ID mismatch"
	}
	return phrase
}

// sessionPhrase is the queue, overlay, and activity line. Empty when the
// request carries no session, so those cards stay the same height.
func sessionPhrase(s *approvalSession) string {
	if s == nil {
		return ""
	}
	var status string
	switch s.Status {
	case "verified":
		status = "verified"
	case "mismatch":
		status = "ID mismatch"
	default:
		status = "unverified"
	}
	phrase := "session"
	if id := cleanLine(s.ID); id != "" {
		phrase += " " + id
	}
	phrase += " " + status
	if claims := cleanLine(s.Claims); claims != "" {
		phrase += " claims " + claims
	}
	if pane := cleanLine(s.HerdrPane); pane != "" {
		phrase += " pane " + pane
	}
	return phrase
}

type grant struct {
	ID           string   `json:"id"`
	Match        string   `json:"match"`
	Profile      string   `json:"profile,omitempty"`
	AWSProfile   string   `json:"awsProfile,omitempty"`
	AWSAccountID string   `json:"awsAccountId,omitempty"`
	AWSRoleName  string   `json:"awsRoleName,omitempty"`
	Creds        []string `json:"creds"`
	ExpiresAt    *int64   `json:"expiresAt"`
	Note         string   `json:"note"`
	CreatedAt    int64    `json:"createdAt"`
	Uses         int      `json:"uses"`
	// Session is filled by UnmarshalJSON. It is not a JSON field of its own:
	// the wire value is either "*", an object, or absent.
	Session grantSession `json:"-"`
}

// UnmarshalJSON reads session without treating a scoped grant as global.
// A defined type is used so this method does not call itself.
func (g *grant) UnmarshalJSON(data []byte) error {
	type alias grant
	var raw struct {
		alias
		Session json.RawMessage `json:"session"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*g = grant(raw.alias)
	g.Session = parseGrantSession(raw.Session)
	return nil
}

func parseGrantSession(raw json.RawMessage) grantSession {
	if len(raw) == 0 || string(raw) == "null" || string(raw) == `"*"` {
		return grantSession{}
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return grantSession{Pinned: true, Ended: true}
	}
	pid, okPID := jsonInt(obj["pid"])
	start, okStart := jsonInt(obj["starttime"])
	if !okPID || !okStart || pid <= 1 || start < 0 {
		return grantSession{Pinned: true, Ended: true}
	}
	s := grantSession{Pinned: true, PID: pid, Starttime: start}
	if lab, ok := obj["label"]; ok {
		var label string
		if json.Unmarshal(lab, &label) != nil {
			return grantSession{Pinned: true, Ended: true}
		}
		s.Label = label
	}
	if rawEnded, ok := obj["ended"]; ok {
		var ended bool
		if json.Unmarshal(rawEnded, &ended) != nil {
			return grantSession{Pinned: true, Ended: true}
		}
		s.Ended = ended
	}
	if rawMismatch, ok := obj["mismatch"]; ok {
		var mismatch bool
		if json.Unmarshal(rawMismatch, &mismatch) != nil {
			return grantSession{Pinned: true, Ended: true}
		}
		s.Mismatch = mismatch
	}
	return s
}

func jsonInt(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var n json.Number
	if json.Unmarshal(raw, &n) != nil {
		return 0, false
	}
	i, err := n.Int64()
	if err != nil {
		return 0, false
	}
	return i, true
}

type (
	activityLineMsg struct{ line string }
	flashMsg        struct{ text string }
	grantResultMsg  struct {
		Op        string
		Ref       int
		OK        bool
		Error     string
		HasGrants bool
		Grants    []grant
	}
	grantsBroadcastMsg struct {
		Op     string
		ID     string
		Grants []grant
	}
	modeStatusMsg struct {
		Mode    string
		Expires *int64
		OK      *bool
		Error   string
	}
)

// decodeWire turns one socket line into a message. Only type "add" is a pending
// request. Grant, activity, and mode frames must not join the queue: an older
// client treated every non-remove line as one, which is why those frames are
// opt-in on the broker.
func decodeWire(line string) any {
	if line == "" {
		return nil
	}
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal([]byte(line), &head) != nil {
		return nil
	}
	switch head.Type {
	case "add":
		var e event
		if json.Unmarshal([]byte(line), &e) != nil {
			return nil
		}
		return addMsg(e)
	case "remove":
		var e event
		if json.Unmarshal([]byte(line), &e) != nil {
			return nil
		}
		return removeMsg{id: e.ID, by: e.By}
	case "grant.result":
		return decodeGrantResult(line)
	case "grants":
		return decodeGrants(line)
	case "activity":
		var m struct {
			Line string `json:"line"`
		}
		if json.Unmarshal([]byte(line), &m) != nil || m.Line == "" {
			return nil
		}
		return activityLineMsg{line: m.Line}
	case "activity.result":
		var m struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		if json.Unmarshal([]byte(line), &m) != nil || m.OK || m.Error == "" {
			return nil
		}
		return flashMsg{text: m.Error}
	case "repeat-asks.result":
		return decodeRepeatsResult(line)
	case "mode", "mode.result":
		return decodeMode(line)
	case "gcp.logins":
		return decodeSignInLinks(line)
	case "gcp.login.result":
		return decodeSignInResult(line)
	default:
		return nil
	}
}

func decodeGrantResult(line string) any {
	var raw struct {
		Op     string          `json:"op"`
		Ref    int             `json:"ref"`
		OK     bool            `json:"ok"`
		Error  string          `json:"error"`
		Grants json.RawMessage `json:"grants"`
	}
	if json.Unmarshal([]byte(line), &raw) != nil {
		return nil
	}
	msg := grantResultMsg{Op: raw.Op, Ref: raw.Ref, OK: raw.OK, Error: raw.Error}
	if len(raw.Grants) > 0 && string(raw.Grants) != "null" {
		msg.HasGrants = true
		_ = json.Unmarshal(raw.Grants, &msg.Grants)
	}
	return msg
}

func decodeGrants(line string) any {
	var raw struct {
		Op     string  `json:"op"`
		ID     string  `json:"id"`
		Grants []grant `json:"grants"`
	}
	if json.Unmarshal([]byte(line), &raw) != nil {
		return nil
	}
	return grantsBroadcastMsg{Op: raw.Op, ID: raw.ID, Grants: raw.Grants}
}

func decodeMode(line string) any {
	var raw struct {
		Mode      string          `json:"mode"`
		ExpiresAt json.RawMessage `json:"expiresAt"`
		OK        *bool           `json:"ok"`
		Error     string          `json:"error"`
	}
	if json.Unmarshal([]byte(line), &raw) != nil {
		return nil
	}
	msg := modeStatusMsg{Mode: raw.Mode, OK: raw.OK, Error: raw.Error}
	if len(raw.ExpiresAt) > 0 && string(raw.ExpiresAt) != "null" {
		var n int64
		if json.Unmarshal(raw.ExpiresAt, &n) == nil {
			msg.Expires = &n
		}
	}
	return msg
}
