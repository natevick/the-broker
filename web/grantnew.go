package main

import (
	"net/http"
	"strings"
	"unicode/utf8"
)

const (
	newGrantMaxCreds = 16
	newGrantMaxName  = 64
)

type newGrantRequest struct {
	Pattern    string   `json:"pattern"`
	Duration   string   `json:"duration"`
	Note       string   `json:"note"`
	Profile    string   `json:"profile"`
	AWSProfile string   `json:"awsProfile"`
	Creds      []string `json:"creds"`
	Summary    string   `json:"summary"`
}

func (g newGrantRequest) validate() string {
	if msg := (grantRequest{Pattern: g.Pattern, Duration: g.Duration, Note: g.Note}).validate(); msg != "" {
		return msg
	}
	switch {
	case strings.TrimSpace(g.Pattern) == "":
		return "type the pattern"
	case cleanLine(g.Pattern) != g.Pattern:
		return "the pattern contains a control or invisible character"
	case len(g.Creds) > newGrantMaxCreds:
		return "too many credentials"
	}
	for _, name := range append([]string{g.Profile, g.AWSProfile}, g.Creds...) {
		if utf8.RuneCountInString(name) > newGrantMaxName || cleanLine(name) != name || strings.ContainsAny(name, " ,") {
			return "a profile, AWS profile or credential name is not valid"
		}
	}
	return ""
}

func (g newGrantRequest) summary() (body, warn string) {
	pattern := cleanLine(g.Pattern)
	if pattern == "" {
		pattern = "(blank)"
	}
	if hasWildcard(pattern) {
		warn = "matches any argument here"
	}
	creds, profile, aws := "no creds", "no profile", "no AWS"
	if len(g.Creds) > 0 {
		creds = strings.Join(g.Creds, ", ")
	}
	if g.Profile != "" {
		profile = "profile " + g.Profile
	}
	if g.AWSProfile != "" {
		aws = "AWS " + g.AWSProfile
	}
	return "Auto-approve `" + pattern + "` from all sessions with " + creds + ", " + profile + ", " + aws + ", " + durationPhrase(g.Duration) + ".", warn
}

func (g newGrantRequest) frame() map[string]any {
	frame := map[string]any{
		"type":     "grant.create",
		"match":    g.Pattern,
		"duration": durationWire(g.Duration),
		"note":     g.Note,
		"scope":    "all",
	}
	if g.Profile != "" {
		frame["profile"] = g.Profile
	}
	if g.AWSProfile != "" {
		frame["awsProfile"] = g.AWSProfile
	}
	if len(g.Creds) > 0 {
		frame["creds"] = g.Creds
	}
	return frame
}

func (a *App) handleGrantNewPreview(w http.ResponseWriter, r *http.Request, s Session) {
	var body newGrantRequest
	if !readJSON(w, r, &body) {
		return
	}
	if msg := body.validate(); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	summary, warn := body.summary()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "summary": summary, "warn": warn})
}

func (a *App) handleGrantNew(w http.ResponseWriter, r *http.Request, s Session) {
	var body newGrantRequest
	if !readJSON(w, r, &body) {
		return
	}
	if msg := body.validate(); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if summary, _ := body.summary(); summary != body.Summary {
		writeError(w, http.StatusConflict, "the grant summary changed; review it and submit again")
		return
	}
	res, err := a.broker.GrantOp(r.Context(), body.frame())
	if err != nil {
		a.brokerFailure(w, err)
		return
	}
	if !res.OK {
		writeError(w, http.StatusUnprocessableEntity, res.Error)
		return
	}
	a.audit(s, "grant.create", "pattern", cleanLine(body.Pattern), "scope", "all")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
