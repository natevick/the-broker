package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

type PendingSession struct {
	Name       string `json:"name"`
	NameSource string `json:"nameSource"`
	Status     string `json:"status"`
	ID         string `json:"id"`
	Claims     string `json:"claims"`
	Pane       string `json:"pane"`
	Phrase     string `json:"phrase"`
}

type PendingAWS struct {
	Profile string `json:"profile"`
	Account string `json:"account"`
	Role    string `json:"role"`
	STS     bool   `json:"sts"`
}

type PendingView struct {
	ID               int             `json:"id"`
	Fingerprint      string          `json:"fingerprint"`
	Kind             string          `json:"kind"`
	Action           string          `json:"action"`
	Details          string          `json:"details"`
	Context          string          `json:"context"`
	Argv             []string        `json:"argv"`
	Session          *PendingSession `json:"session"`
	Profile          string          `json:"profile"`
	Creds            []string        `json:"creds"`
	AWS              *PendingAWS     `json:"aws"`
	Cwd              string          `json:"cwd"`
	Reason           string          `json:"reason"`
	ExpiresAt        int64           `json:"expiresAt"`
	TimeoutMs        int64           `json:"timeoutMs"`
	Grantable        bool            `json:"grantable"`
	Root             bool            `json:"root"`
	Prefill          string          `json:"prefill"`
	PrefillNote      string          `json:"prefillNote"`
	ScopeThisAllowed bool            `json:"scopeThisAllowed"`
	AllowAlways      bool            `json:"allowAlways"`
	AllowAlwaysRule  string          `json:"allowAlwaysRule"`
	AllowAlwaysNote  string          `json:"allowAlwaysNote"`
}

type GrantView struct {
	ID        string   `json:"id"`
	Match     string   `json:"match"`
	Context   string   `json:"context"`
	Creds     []string `json:"creds"`
	Profile   string   `json:"profile"`
	Scope     string   `json:"scope"`
	ExpiresAt *int64   `json:"expiresAt"`
	Note      string   `json:"note"`
	Uses      int      `json:"uses"`
	CreatedAt int64    `json:"createdAt"`
	Ended     bool     `json:"ended"`
	Pinned    bool     `json:"pinned"`
	Label     string   `json:"sessionLabel"`
}

type ModeView struct {
	Mode      string `json:"mode"`
	ExpiresAt *int64 `json:"expiresAt"`
}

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

const (
	kindCommand  = "command"
	kindWrite    = "write"
	kindAWSLogin = "aws-login"

	writeFilePrefix = "\U0001F4DD write file: "
	awsLoginPrefix  = "Refresh AWS SSO session "
	rootPrefix      = "ROOT "
	shellMeta       = "'\"`\\$&|;<>()*?[]{}!#~"
)

func quoteArgvToken(token string) string {
	t := cleanLine(strings.ReplaceAll(token, "\n", " "))
	if t != "" && !strings.ContainsAny(t, shellMeta) && !tokenHasSpace(t) {
		return t
	}
	return "'" + strings.ReplaceAll(t, "'", `'\''`) + "'"
}

func quoteArgv(argv []string) string {
	parts := make([]string, len(argv))
	for i, token := range argv {
		parts[i] = quoteArgvToken(token)
	}
	return strings.Join(parts, " ")
}

func requestKind(e event) string {
	if len(e.Argv) > 0 || e.Grantable {
		return kindCommand
	}
	switch {
	case strings.HasPrefix(e.Action, writeFilePrefix):
		return kindWrite
	case strings.HasPrefix(e.Action, awsLoginPrefix):
		return kindAWSLogin
	default:
		return kindCommand
	}
}

func displayAction(e event) string {
	action := e.Action
	switch requestKind(e) {
	case kindWrite:
		return cleanLine(strings.TrimPrefix(action, writeFilePrefix))
	case kindCommand:
		var argv []string
		if e.Root && strings.HasPrefix(action, rootPrefix) && json.Unmarshal([]byte(strings.TrimPrefix(action, rootPrefix)), &argv) == nil && len(argv) > 0 {
			return quoteArgv(argv)
		}
	}
	return cleanLine(action)
}

func sessionStatus(s *approvalSession) string {
	switch s.Status {
	case "verified", "mismatch":
		return s.Status
	default:
		return "unverified"
	}
}

func pendingSession(s *approvalSession) *PendingSession {
	if s == nil {
		return nil
	}
	view := &PendingSession{Status: sessionStatus(s), ID: cleanLine(s.ID), Claims: cleanLine(s.Claims), Pane: cleanLine(s.HerdrPane), Phrase: sessionPhrase(s)}
	switch {
	case view.ID != "":
		view.Name, view.NameSource = view.ID, "session"
	case view.Claims != "":
		view.Name, view.NameSource = view.Claims, "claims"
	}
	return view
}

func nonEmpty(in []string) []string {
	out := []string{}
	for _, s := range in {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func scopeThisAllowed(r *event) bool {
	return r != nil && r.Session != nil && (r.Session.Status == "verified" || r.Session.Status == "mismatch")
}

func offersAllowAlways(e event) bool {
	return !e.Root && len(e.Credentials) == 0 && e.AWS == nil
}

func allowAlwaysOffered(e event) bool {
	return offersAllowAlways(e) && (cleanLine(e.AllowAlwaysRule) != "" || cleanLine(e.AllowAlwaysNote) != "")
}

func pendingAWS(a *awsID) *PendingAWS {
	if a == nil {
		return nil
	}
	return &PendingAWS{Profile: cleanLine(a.Profile), Account: cleanLine(a.AccountID), Role: cleanLine(a.RoleName), STS: a.STSMinted}
}

func pendingView(e event, fingerprint string) PendingView {
	prefill, note := patternPrefill(e.Argv)
	return PendingView{
		ID:               e.RequestID,
		Fingerprint:      fingerprint,
		Kind:             requestKind(e),
		Action:           displayAction(e),
		Details:          cleanBlock(e.Details),
		Context:          cleanLine(e.Context),
		Argv:             cleanLines(e.Argv),
		Session:          pendingSession(e.Session),
		Profile:          cleanLine(e.Profile),
		Creds:            nonEmpty(cleanLines(e.Credentials)),
		AWS:              pendingAWS(e.AWS),
		Cwd:              cleanLine(e.Cwd),
		Reason:           cleanLine(e.Reason),
		ExpiresAt:        e.ExpiresAt,
		TimeoutMs:        e.TimeoutMs,
		Grantable:        e.Grantable,
		Root:             e.Root,
		Prefill:          cleanLine(prefill),
		PrefillNote:      note,
		ScopeThisAllowed: scopeThisAllowed(&e),
		AllowAlways:      allowAlwaysOffered(e),
		AllowAlwaysRule:  cleanLine(e.AllowAlwaysRule),
		AllowAlwaysNote:  cleanLine(e.AllowAlwaysNote),
	}
}

func grantContext(g grant) string {
	var parts []string
	if len(g.Creds) > 0 {
		parts = append(parts, "creds "+strings.Join(cleanLines(g.Creds), ","))
	}
	if p := cleanLine(g.Profile); p != "" {
		parts = append(parts, "1P "+p)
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

func grantView(g grant) GrantView {
	return GrantView{
		ID:        cleanLine(g.ID),
		Match:     cleanLine(g.Match),
		Context:   grantContext(g),
		Creds:     nonEmpty(cleanLines(g.Creds)),
		Profile:   cleanLine(g.Profile),
		Scope:     grantScopePhrase(g),
		ExpiresAt: g.ExpiresAt,
		Note:      cleanLine(g.Note),
		Uses:      g.Uses,
		CreatedAt: g.CreatedAt,
		Ended:     g.Session.Pinned && g.Session.Ended,
		Pinned:    g.Session.Pinned,
		Label:     cleanLine(g.Session.Label),
	}
}

type grantDraft struct {
	Request   event
	Pattern   string
	Duration  string
	Note      string
	ScopeThis bool
}

func (d grantDraft) summary() (body, warn string) {
	pattern := cleanLine(d.Pattern)
	if pattern == "" {
		pattern = "(blank)"
	}
	if hasWildcard(pattern) {
		warn = "matches any argument here"
	}
	creds, profile, aws := d.summaryContext()
	body = "Auto-approve `" + pattern + "` from " + d.summaryScope() +
		" with " + creds + ", " + profile + ", " + aws + ", " + durationPhrase(d.Duration) + "."
	body += fmt.Sprintf(" Then approve #%d.", d.Request.RequestID)
	return body, warn
}

func (d grantDraft) fullSummary() (body, warn string) {
	body, warn = d.summary()
	cmd := cleanLine(d.Request.Action)
	if cmd == "" {
		cmd = "(no command text)"
	}
	if cleanLine(d.Pattern) == cmd {
		return strings.TrimSuffix(body, ".") + " (the same command).", warn
	}
	return strings.TrimSuffix(body, ".") + ": `" + cmd + "`.", warn
}

func (d grantDraft) summaryScope() string {
	if !d.ScopeThis || !scopeThisAllowed(&d.Request) {
		return "all sessions"
	}
	id := cleanLine(d.Request.Session.ID)
	mismatch := ""
	if d.Request.Session.Status == "mismatch" {
		mismatch = " ID mismatch"
	}
	if id == "" {
		return "this session" + mismatch
	}
	return "this session " + id + mismatch
}

func (d grantDraft) summaryContext() (creds, profile, aws string) {
	r := d.Request
	list := nonEmpty(cleanLines(r.Credentials))
	creds = "no creds"
	if len(list) > 0 {
		creds = strings.Join(list, ", ")
	}
	profile = "no profile"
	if p := cleanLine(r.Profile); p != "" {
		profile = "profile " + p
	}
	aws = "no AWS"
	if r.AWS != nil {
		parts := nonEmpty([]string{cleanLine(r.AWS.Profile), cleanLine(r.AWS.AccountID), cleanLine(r.AWS.RoleName)})
		if len(parts) > 0 {
			aws = "AWS " + strings.Join(parts, " ")
		}
	}
	return creds, profile, aws
}

func (d grantDraft) scopeLine() string {
	if !scopeThisAllowed(&d.Request) {
		return "Scope: all sessions (request unverified)"
	}
	if !d.ScopeThis {
		return "Scope: all sessions"
	}
	s := d.Request.Session
	mismatch, claims := "", ""
	if s.Status == "mismatch" {
		mismatch = " ID mismatch"
	}
	if c := cleanLine(s.Claims); c != "" {
		claims = " claims " + c
	}
	if id := cleanLine(s.ID); id != "" {
		return "Scope: this session (" + id + ")" + mismatch + claims
	}
	return "Scope: this session" + mismatch + claims
}

func (d grantDraft) contextLines() []string {
	r := d.Request
	var lines []string
	if len(r.Credentials) > 0 {
		lines = append(lines, "creds "+strings.Join(cleanLines(r.Credentials), ","))
	}
	if profile := cleanLine(r.Profile); profile != "" {
		lines = append(lines, "1P "+profile)
	}
	if r.AWS != nil {
		lines = append(lines, "aws "+cleanLine(r.AWS.Profile)+" "+cleanLine(r.AWS.AccountID)+" "+cleanLine(r.AWS.RoleName))
	}
	return lines
}

func (d grantDraft) frame(ref int) map[string]any {
	scope := "all"
	if d.ScopeThis && scopeThisAllowed(&d.Request) {
		scope = "request"
	}
	return map[string]any{
		"type":      "grant.create",
		"ref":       ref,
		"match":     d.Pattern,
		"duration":  durationWire(d.Duration),
		"note":      d.Note,
		"requestId": d.Request.RequestID,
		"scope":     scope,
	}
}
