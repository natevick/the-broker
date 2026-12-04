package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

type terminalTarget struct {
	Machine string `json:"machine"`
	Pane    string `json:"pane"`
	Mode    string `json:"mode"`
	Replace bool   `json:"replace"`
}

func (a *App) terminalsReady() bool {
	return a.herdr != nil && a.panes != nil && a.termAudit != nil
}

func inputChallenge(nonce []byte, sessionID string) []byte {
	raw, _ := json.Marshal(struct {
		Domain  string `json:"domain"`
		Nonce   []byte `json:"nonce"`
		Action  string `json:"action"`
		Session string `json:"session"`
	}{"broker-web input v1", nonce, inputAction, sessionID})
	sum := sha256.Sum256(raw)
	return sum[:]
}

func (a *App) readTerminalTarget(w http.ResponseWriter, r *http.Request) (terminalTarget, bool) {
	var body terminalTarget
	if !readJSON(w, r, &body) {
		return body, false
	}
	switch {
	case body.Mode != termModeView && body.Mode != termModeInput:
		writeError(w, http.StatusBadRequest, "mode must be view or input")
	case !a.herdr.KnownMachine(body.Machine):
		writeError(w, http.StatusBadRequest, "unknown machine")
	case !validHerdrID(body.Pane):
		writeError(w, http.StatusBadRequest, "invalid pane id")
	default:
		return body, true
	}
	return body, false
}

func writeOccupied(w http.ResponseWriter) {
	writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "occupied": true, "error": "that session is already open in the web app"})
}

func (a *App) handleTerminalTicket(w http.ResponseWriter, r *http.Request, s Session) {
	if !a.terminalsReady() {
		writeError(w, http.StatusServiceUnavailable, "terminals are not available")
		return
	}
	target, ok := a.readTerminalTarget(w, r)
	if !ok {
		return
	}
	key := attachKey{target.Machine, target.Pane}
	if !a.panes.Has(r.Context(), key.machine, key.pane) {
		writeError(w, http.StatusNotFound, "no such session")
		return
	}
	if target.Mode == termModeInput && !s.InputGranted {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "inputRequired": true, "error": "typing needs a Face ID check first"})
		return
	}
	if !target.Replace && a.terms.occupied(key) {
		writeOccupied(w)
		return
	}
	a.issueTicket(w, r, s, key, target.Mode, target.Replace, target.Mode == termModeInput || a.fg.claudeOnly(r.Context(), key))
}

func (a *App) handleInputBegin(w http.ResponseWriter, r *http.Request, s Session) {
	if !a.terminalsReady() {
		writeError(w, http.StatusServiceUnavailable, "terminals are not available")
		return
	}
	if !a.termLimit.Allow(s.NodeID) {
		writeError(w, http.StatusTooManyRequests, "too many failed attempts; wait and retry")
		return
	}
	allowed, ok := a.creds.Descriptor(s.CredID)
	if !ok {
		writeError(w, http.StatusUnauthorized, "locked")
		return
	}
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		writeError(w, http.StatusInternalServerError, "could not start the passkey check")
		return
	}
	assertion, data, err := a.wa.BeginLogin(a.creds.User(),
		webauthn.WithUserVerification(protocol.VerificationRequired),
		webauthn.WithLoginOrigin(a.origin),
		webauthn.WithAllowedCredentials([]protocol.CredentialDescriptor{allowed}),
		webauthn.WithChallenge(inputChallenge(nonce, s.ID)),
	)
	if err != nil {
		a.log.Error("begin input assertion failed", "err", err)
		writeError(w, http.StatusInternalServerError, "could not start the passkey check")
		return
	}
	a.terms.putCeremony(s.ID, inputCeremony{data: *data, nonce: nonce})
	writeJSON(w, http.StatusOK, assertion)
}

func (a *App) handleInputFinish(w http.ResponseWriter, r *http.Request, s Session) {
	if !a.terminalsReady() {
		writeError(w, http.StatusServiceUnavailable, "terminals are not available")
		return
	}
	if !a.termLimit.Allow(s.NodeID) {
		writeError(w, http.StatusTooManyRequests, "too many failed attempts; wait and retry")
		return
	}
	parsed, via, err := parseAssertion(w, r)
	if err != nil {
		a.termLimit.Fail(s.NodeID)
		writeError(w, http.StatusBadRequest, "bad request")
		return
	}
	cer, ok := a.terms.takeCeremony(s.ID, parsed.Response.CollectedClientData.Challenge)
	if !ok {
		writeError(w, http.StatusBadRequest, errCeremonyGone)
		return
	}
	issued := base64.RawURLEncoding.EncodeToString(inputChallenge(cer.nonce, s.ID))
	if issued != cer.data.Challenge {
		a.log.Error("input ceremony does not match its challenge", "node", s.NodeID)
		writeError(w, http.StatusInternalServerError, "could not complete the passkey check")
		return
	}
	cred, err := a.wa.ValidateLogin(a.creds.User(), cer.data, parsed)
	if err != nil || cred.Authenticator.CloneWarning || credID(cred.ID) != s.CredID {
		a.termLimit.Fail(s.NodeID)
		a.log.Warn("input passkey check failed", "node", s.NodeID, "credential", s.CredID)
		writeError(w, http.StatusUnauthorized, "passkey check failed")
		return
	}
	if err := a.creds.RecordUse(cred); err != nil {
		a.log.Error("could not record credential use", "err", err)
		writeError(w, http.StatusInternalServerError, "could not complete the passkey check")
		return
	}
	a.termLimit.Reset(s.NodeID)
	if !a.sessions.GrantInput(s.ID, s.NodeID) {
		writeError(w, http.StatusUnauthorized, "locked")
		return
	}
	a.audit(s, "input.grant", "via", viaLabel(via), "build", requestBuild(r))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *App) issueTicket(w http.ResponseWriter, r *http.Request, s Session, key attachKey, mode string, replace, wheel bool) {
	build := requestBuild(r)
	token, err := a.terms.issue(termTicket{sessionID: s.ID, credID: s.CredID, nodeID: s.NodeID, key: key, mode: mode, replace: replace, wheel: wheel, build: build})
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "could not issue a terminal ticket")
		return
	}
	a.audit(s, "terminal.ticket", "machine", key.machine, "pane", key.pane, "mode", mode, "build", build)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "ticket": token, "mode": mode, "wheel": wheel, "machine": key.machine, "pane": key.pane})
}

func (a *App) handleSessions(w http.ResponseWriter, r *http.Request, s Session) {
	snap := PanesSnapshot{Panes: []PaneView{}, Errors: []MachineError{}}
	if a.panes != nil {
		snap = a.panes.Get(r.Context())
	}
	machines, agents := []string{}, []string{}
	if a.terminalsReady() {
		machines, agents = a.herdr.Machines(), a.agents
	}
	writeJSON(w, http.StatusOK, map[string]any{"panes": snap.Panes, "errors": snap.Errors, "approvalMachines": append([]string{}, a.approvalSrc...), "machines": machines, "agents": agents, "serverNow": a.clock().UnixMilli()})
}
