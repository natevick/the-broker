package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
)

const (
	patternLimit        = 500
	defaultGrantMinutes = "15m"
)

type awsID struct {
	Profile   string `json:"profile"`
	AccountID string `json:"accountId"`
	RoleName  string `json:"roleName"`
	STSMinted bool   `json:"stsMinted,omitempty"`
}

type approvalSession struct {
	ID        string `json:"id,omitempty"`
	Status    string `json:"status"`
	HerdrPane string `json:"herdrPane,omitempty"`
	Claims    string `json:"claims,omitempty"`
}

type event struct {
	Type            string           `json:"type"`
	RequestID       int              `json:"requestId"`
	Action          string           `json:"action"`
	Reason          string           `json:"reason"`
	Details         string           `json:"details"`
	Credentials     []string         `json:"credentials"`
	Context         string           `json:"context"`
	Profile         string           `json:"profile"`
	Cwd             string           `json:"cwd"`
	AWS             *awsID           `json:"aws"`
	ExpiresAt       int64            `json:"expiresAt"`
	TimeoutMs       int64            `json:"timeoutMs"`
	ID              int              `json:"id"`
	By              string           `json:"by"`
	Argv            []string         `json:"argv"`
	Grantable       bool             `json:"grantable"`
	Root            bool             `json:"root"`
	Session         *approvalSession `json:"session,omitempty"`
	AllowAlwaysNote string           `json:"allowAlwaysNote"`
	AllowAlwaysRule string           `json:"allowAlwaysRule"`
}

type grantSession struct {
	Pinned    bool
	PID       int64
	Starttime int64
	Label     string
	Ended     bool
	Mismatch  bool
}

type grant struct {
	ID           string       `json:"id"`
	Match        string       `json:"match"`
	Profile      string       `json:"profile,omitempty"`
	AWSProfile   string       `json:"awsProfile,omitempty"`
	AWSAccountID string       `json:"awsAccountId,omitempty"`
	AWSRoleName  string       `json:"awsRoleName,omitempty"`
	Creds        []string     `json:"creds"`
	ExpiresAt    *int64       `json:"expiresAt"`
	Note         string       `json:"note"`
	CreatedAt    int64        `json:"createdAt"`
	Uses         int          `json:"uses"`
	Session      grantSession `json:"-"`
}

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
		if json.Unmarshal(lab, &s.Label) != nil {
			return grantSession{Pinned: true, Ended: true}
		}
	}
	if rawEnded, ok := obj["ended"]; ok {
		if json.Unmarshal(rawEnded, &s.Ended) != nil {
			return grantSession{Pinned: true, Ended: true}
		}
	}
	if rawMismatch, ok := obj["mismatch"]; ok {
		if json.Unmarshal(rawMismatch, &s.Mismatch) != nil {
			return grantSession{Pinned: true, Ended: true}
		}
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

func hasWildcard(pattern string) bool {
	tokens, ok := patternTokens(pattern)
	if !ok {
		return strings.Contains(pattern, "*")
	}
	for _, token := range tokens {
		if !token.quoted && strings.Contains(token.text, "*") {
			return true
		}
	}
	return false
}

var durationRE = regexp.MustCompile(`^([0-9]+)(ms|s|m|h|d)$`)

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
		return n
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
