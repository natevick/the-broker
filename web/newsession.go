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
	newSessionLimit    = 10
	newSessionSpan     = time.Hour
	newSessionAfter    = 3 * time.Minute
	labelMax           = 48
	cwdMax             = 256
	promptMax          = 4000
	auditSessionCreate = "session.create"
)

var promptWhitespace = strings.NewReplacer("\n", "", "\t", "")

var defaultSessionAgents = []string{"claude", "codex"}

const localMachine = "local"

type newSessionBody struct {
	Machine *string `json:"machine"`
	Label   string  `json:"label"`
	Cwd     string  `json:"cwd"`
	Kind    string  `json:"kind"`
	Prompt  string  `json:"prompt"`
}

func validLabel(label string) error {
	switch n := utf8.RuneCountInString(label); {
	case !utf8.ValidString(label) || tokenHasControlOrFormat(label):
		return errors.New("name has a control or format character")
	case label != strings.TrimSpace(label):
		return errors.New("name has leading or trailing space")
	case n < 1:
		return errors.New("name is required")
	case n > labelMax:
		return errors.New("name is longer than 48 characters")
	case strings.HasPrefix(label, "-"):
		return errors.New("name cannot start with -")
	}
	return nil
}

func validCwd(cwd string) error {
	switch {
	case !utf8.ValidString(cwd) || tokenHasControlOrFormat(cwd):
		return errors.New("directory has a control or format character")
	case !strings.HasPrefix(cwd, "/"):
		return errors.New("directory must be an absolute path")
	case utf8.RuneCountInString(cwd) > cwdMax:
		return errors.New("directory is longer than 256 characters")
	case slices.Contains(strings.Split(cwd, "/"), ".."):
		return errors.New("directory cannot contain a .. segment")
	}
	return nil
}

func validPrompt(prompt string) error {
	visible := promptWhitespace.Replace(prompt)
	switch {
	case !utf8.ValidString(prompt) || tokenHasControlOrFormat(visible):
		return errors.New("first message has a control or format character")
	case utf8.RuneCountInString(prompt) > promptMax:
		return errors.New("first message is longer than 4000 characters")
	}
	return nil
}

func (a *App) validateNewSession(b newSessionBody) (SessionSpec, error) {
	b.Prompt = strings.TrimSpace(b.Prompt)
	machine := ""
	switch {
	case b.Machine == nil:
		return SessionSpec{}, errors.New("machine is required")
	case *b.Machine != localMachine:
		machine = *b.Machine
		if machine == "" || !a.herdr.KnownMachine(machine) {
			return SessionSpec{}, errors.New("unknown machine")
		}
	}
	if !slices.Contains(a.agents, b.Kind) {
		return SessionSpec{}, errors.New("agent is not allowed")
	}
	for _, err := range []error{validLabel(b.Label), validCwd(b.Cwd), validPrompt(b.Prompt)} {
		if err != nil {
			return SessionSpec{}, err
		}
	}
	return SessionSpec{Machine: machine, Label: b.Label, Cwd: b.Cwd, Kind: b.Kind, Prompt: b.Prompt}, nil
}

func (a *App) handleNewSession(w http.ResponseWriter, r *http.Request, s Session) {
	if !a.terminalsReady() {
		writeError(w, http.StatusServiceUnavailable, "terminals are not available")
		return
	}
	if !s.InputGranted {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "inputRequired": true, "error": "starting a session needs a Face ID check first"})
		return
	}
	var body newSessionBody
	if !readJSON(w, r, &body) {
		return
	}
	status, out, _ := a.createSession(r, s, body)
	delete(out, "session")
	delete(out, "window")
	writeJSON(w, status, out)
}

// createSession validates, limits, starts and records a new session. The caller
// has already checked that its user may start one.
func (a *App) createSession(r *http.Request, s Session, body newSessionBody) (int, map[string]any, startedPane) {
	refuse := func(status int, text string) (int, map[string]any, startedPane) {
		return status, map[string]any{"ok": false, "error": cleanLine(text)}, startedPane{}
	}
	spec, err := a.validateNewSession(body)
	if err != nil {
		return refuse(http.StatusBadRequest, err.Error())
	}
	if !a.newLimit.Reserve(s.CredID) {
		return refuse(http.StatusTooManyRequests, "too many new sessions; wait and retry")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), newSessionAfter)
	defer cancel()
	at, runErr := a.herdr.startSession(ctx, spec, a.revokedGate(s))
	a.panes.Invalidate()
	a.recordNewSession(s, spec, at.Pane, runErr, requestBuild(r))
	out := map[string]any{"ok": true, "machine": spec.Machine, "pane": at.Pane, "label": spec.Label, "session": at.Session, "window": at.Window}
	var step *stepError
	if errors.As(runErr, &step) {
		out["ok"], out["error"], out["step"], out["code"], out["pane"] = false, cleanLine(failureText(step)), step.Step, step.Code, step.Pane
		return http.StatusBadGateway, out, at
	}
	return http.StatusOK, out, at
}

// revokedGate stops a start between steps once the device that asked for it is
// revoked. Other callers have no gate.
func (a *App) revokedGate(s Session) func(string) error {
	if !strings.HasPrefix(s.CredID, deviceCredPrefix) {
		return nil
	}
	return func(string) error {
		if !a.deviceLive(s) {
			return errors.New("the device was revoked")
		}
		return nil
	}
}

func failureText(e *stepError) string {
	switch e.Step {
	case stepWorkspace:
		if e.Pane != "" {
			return "the workspace was created and left open, but " + e.Detail
		}
		return "could not create the workspace: " + e.Detail
	case stepAgent:
		return "the workspace was created and left open, but the agent did not start: " + e.Detail
	default:
		return "the agent is running, but the first message was not sent: " + e.Detail
	}
}

func (a *App) recordNewSession(s Session, spec SessionSpec, pane string, runErr error, build string) {
	result, reason := "ok", ""
	var step *stepError
	if errors.As(runErr, &step) {
		result, reason = "failed:"+step.Step, step.Detail
	}
	promptLen := utf8.RuneCountInString(spec.Prompt)
	err := a.termAudit.Record(AuditEntry{Event: auditSessionCreate, Credential: s.CredID, Node: s.NodeID, Machine: spec.Machine, Pane: pane, Label: spec.Label, Cwd: spec.Cwd, Kind: spec.Kind, PromptLen: &promptLen, Result: result, Reason: reason})
	if err != nil {
		a.log.Error("terminal audit failed", "err", err)
	}
	a.audit(s, auditSessionCreate, "machine", spec.Machine, "pane", pane, "label", spec.Label, "cwd", spec.Cwd, "kind", spec.Kind, "promptLength", promptLen, "result", result, "build", build)
}

func agentsOrDefault(agents []string) []string {
	if len(agents) == 0 {
		return slices.Clone(defaultSessionAgents)
	}
	return slices.Clone(agents)
}
