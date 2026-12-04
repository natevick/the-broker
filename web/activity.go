package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const unreadableAudit = "(unreadable audit entry)"

type ActivityView struct {
	Raw       string `json:"raw,omitempty"`
	Glyph     string `json:"glyph,omitempty"`
	Tone      string `json:"tone,omitempty"`
	Command   string `json:"command,omitempty"`
	Decision  string `json:"decision,omitempty"`
	Tail      string `json:"tail,omitempty"`
	Kind      string `json:"kind,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	Session   string `json:"session,omitempty"`
	Status    string `json:"sessionStatus,omitempty"`
	Failed    bool   `json:"failed,omitempty"`
	GrantID   string `json:"grantId,omitempty"`
	Timestamp string `json:"timestamp,omitempty"`
}

func presentActivity(line string, grants []grant) ActivityView {
	fields, ok := auditFields(line)
	if !ok {
		return undecodableActivity(line)
	}
	action, _ := jsonString(fields["action"])
	decisionRaw, _ := jsonString(fields["decision"])
	if cleanLine(action) == "" && cleanLine(decisionRaw) == "" {
		return undecodableActivity(line)
	}
	reason, _ := jsonString(fields["reason"])
	profile, _ := jsonString(fields["profile"])
	decisionReason, _ := jsonString(fields["decisionReason"])
	grantID, _ := jsonString(fields["grantId"])
	timestamp, _ := jsonString(fields["timestamp"])
	session := auditSession(fields["session"])
	decision := cleanLine(decisionRaw)
	why := cleanLine(decisionReason)
	id := cleanLine(grantID)
	v := ActivityView{Command: cleanLine(action), Kind: decision, GrantID: id, Timestamp: cleanLine(timestamp)}
	if session != nil {
		v.SessionID = cleanLine(session.ID)
		if !strings.HasPrefix(decision, "grant-") {
			v.Session = sessionName(session)
			v.Status = sessionStatus(session)
		}
	}
	if id != "" && strings.HasPrefix(why, "Allowed by grant") {
		v.Glyph = "◆"
		v.Tone = "phos"
		v.Decision = grantAllowedLine(id, session, grants)
	} else {
		v.Glyph = activityGlyph(decision)
		v.Tone = activityTone(decision)
		v.Decision = activityDecision(decision, why, cleanLine(profile), cleanLine(reason), id)
	}
	if exitCode, dur, ok := auditResult(fields["result"]); ok {
		v.Failed = exitCode != 0
		v.Tail = fmt.Sprintf("exit %d", exitCode)
		if dur != nil {
			v.Tail += " · " + formatDurationMs(*dur)
		}
	}
	return v
}

func sessionName(s *approvalSession) string {
	if id := cleanLine(s.ID); id != "" {
		return id
	}
	return cleanLine(s.Claims)
}

func undecodableActivity(line string) ActivityView {
	if !strings.HasPrefix(strings.TrimLeft(line, " \t"), "{") {
		return ActivityView{Raw: cleanLine(line)}
	}
	raw := unreadableAudit
	if ts := auditTimestamp(line); ts != "" {
		raw = ts + " " + unreadableAudit
	}
	return ActivityView{Raw: raw}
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

func grantAllowedLine(id string, session *approvalSession, grants []grant) string {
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

func mmss(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	s := int(d.Seconds())
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

func formatDurationMs(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	if ms < 60_000 {
		s := fmt.Sprintf("%.1f", float64(ms)/1000)
		s = strings.TrimSuffix(s, ".0")
		return s + "s"
	}
	return mmss(time.Duration(ms) * time.Millisecond)
}
