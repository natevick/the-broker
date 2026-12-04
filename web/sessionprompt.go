package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	promptSessionLimit = 20
	promptSessionSpan  = time.Hour
	alertIDMax         = 64
	auditSessionPrompt = "session.prompt"
)

type promptSessionBody struct {
	Machine *string `json:"machine"`
	Pane    string  `json:"pane"`
	Prompt  string  `json:"prompt"`
	AlertID string  `json:"alertId"`
}

type promptRequest struct {
	machine string
	pane    string
	prompt  string
	alertID string
}

func (a *App) validatePromptSession(b promptSessionBody) (promptRequest, error) {
	req := promptRequest{pane: b.Pane, prompt: strings.TrimSpace(b.Prompt), alertID: b.AlertID}
	switch {
	case b.Machine == nil:
		return req, errors.New("machine is required")
	case *b.Machine != localMachine && *b.Machine != "":
		req.machine = *b.Machine
		if !a.herdr.KnownMachine(req.machine) {
			return req, errors.New("unknown machine")
		}
	}
	switch {
	case !validHerdrID(req.pane):
		return req, errors.New("invalid pane id")
	case req.prompt == "":
		return req, errors.New("message is empty")
	case utf8.RuneCountInString(req.alertID) > alertIDMax || !utf8.ValidString(req.alertID) || tokenHasControlOrFormat(req.alertID):
		return req, errors.New("invalid alert id")
	}
	return req, validPrompt(req.prompt)
}

func (a *App) promptTarget(ctx context.Context, machine, pane string) (int, string) {
	a.panes.Invalidate()
	for _, v := range a.panes.Get(ctx).Panes {
		if v.Machine != machine || v.Pane != pane {
			continue
		}
		switch {
		case !slices.Contains(a.agents, v.Agent):
			return http.StatusUnprocessableEntity, "that pane is not an agent session"
		case v.State == "blocked":
			return http.StatusUnprocessableEntity, "that agent is waiting for you; answer it in its terminal first"
		case v.State == "unknown":
			return http.StatusUnprocessableEntity, "that agent's state is unknown"
		}
		return http.StatusOK, ""
	}
	return http.StatusNotFound, "no such session"
}

func (a *App) handlePromptSession(w http.ResponseWriter, r *http.Request, s Session) {
	if !a.terminalsReady() {
		writeError(w, http.StatusServiceUnavailable, "terminals are not available")
		return
	}
	if !s.InputGranted {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "inputRequired": true, "error": "sending a message needs a Face ID check first"})
		return
	}
	var body promptSessionBody
	if !readJSON(w, r, &body) {
		return
	}
	req, err := a.validatePromptSession(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !a.promptLimit.Reserve(s.CredID) {
		writeError(w, http.StatusTooManyRequests, "too many messages; wait and retry")
		return
	}
	if status, reason := a.promptTarget(r.Context(), req.machine, req.pane); status != http.StatusOK {
		writeError(w, status, reason)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), herdrPromptTimeout)
	defer cancel()
	runErr := a.herdr.PromptAgent(ctx, req.machine, req.pane, req.prompt)
	a.recordPromptSession(s, req, runErr, requestBuild(r))
	var step *stepError
	if errors.As(runErr, &step) {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": cleanLine("the message was not sent: " + step.Detail), "step": step.Step, "machine": req.machine, "pane": req.pane})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "machine": req.machine, "pane": req.pane})
}

func (a *App) recordPromptSession(s Session, req promptRequest, runErr error, build string) {
	result, reason := "ok", ""
	var step *stepError
	if errors.As(runErr, &step) {
		result, reason = "failed:"+step.Step, step.Detail
	}
	promptLen := utf8.RuneCountInString(req.prompt)
	err := a.termAudit.Record(AuditEntry{Event: auditSessionPrompt, Credential: s.CredID, Node: s.NodeID, Machine: req.machine, Pane: req.pane, AlertID: cleanLine(req.alertID), PromptLen: &promptLen, Result: result, Reason: reason})
	if err != nil {
		a.log.Error("terminal audit failed", "err", err)
	}
	a.audit(s, auditSessionPrompt, "machine", req.machine, "pane", req.pane, "alertId", cleanLine(req.alertID), "promptLength", promptLen, "result", result, "build", build)
}
