package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

var errNotShownAlert = errors.New("that alert is not in the list you were shown")

var deviceLinkHost = regexp.MustCompile(`^(device\.sso\.[a-z0-9-]+\.amazonaws\.com|[a-z0-9-]+\.awsapps\.com|[a-z0-9-]+\.signin\.aws)$`)

var signInLinkHost = regexp.MustCompile(`^accounts\.google\.com$`)

const (
	kindGcpLogin     = "gcp-login"
	maxSignInCodeLen = 512
)

var errNotShownSignIn = errors.New("that sign-in is no longer waiting")

type alertItem struct {
	ID   string `json:"id"`
	At   string `json:"at"`
	Text string `json:"text"`
	Peer struct {
		ID        string `json:"id"`
		Status    string `json:"status"`
		HerdrPane string `json:"herdrPane"`
	} `json:"peer"`
	Read bool `json:"read"`
}

type deviceCodeItem struct {
	ID              string `json:"id"`
	Session         string `json:"session"`
	VerificationURL string `json:"verificationUrl"`
	UserCode        string `json:"userCode"`
	At              string `json:"at"`
	ExpiresAt       string `json:"expiresAt"`
	Kind            string `json:"kind"`
}

type AlertView struct {
	ID      string `json:"id"`
	At      int64  `json:"at"`
	Text    string `json:"text"`
	Session string `json:"session"`
	Status  string `json:"status"`
	Pane    string `json:"pane"`
	Read    bool   `json:"read"`
}

type AlertsSummary struct {
	Total  int    `json:"total"`
	Unread int    `json:"unread"`
	Rev    uint64 `json:"rev"`
}

type DeviceCodeView struct {
	ID        string `json:"id"`
	Session   string `json:"session"`
	URL       string `json:"url"`
	Link      bool   `json:"link"`
	Code      string `json:"code"`
	ExpiresAt int64  `json:"expiresAt"`
	Kind      string `json:"kind,omitempty"`
}

func millis(raw string) int64 {
	at, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return 0
	}
	return at.UnixMilli()
}

func alertView(a alertItem) AlertView {
	status := cleanLine(a.Peer.Status)
	if status != "verified" && status != "mismatch" {
		status = "unverified"
	}
	return AlertView{
		ID: cleanLine(a.ID), At: millis(a.At), Text: cleanBlock(a.Text), Session: cleanLine(a.Peer.ID),
		Status: status, Pane: cleanLine(a.Peer.HerdrPane), Read: a.Read,
	}
}

func deviceLinkOK(raw string) bool { return httpsHostIn(raw, deviceLinkHost) }

func httpsHostIn(raw string, hosts *regexp.Regexp) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return false
	}
	return hosts.MatchString(strings.ToLower(u.Hostname()))
}

func deviceCodeView(d deviceCodeItem) DeviceCodeView {
	link, kind, hosts := cleanLine(d.VerificationURL), cleanLine(d.Kind), deviceLinkHost
	if kind == kindGcpLogin {
		hosts = signInLinkHost
	}
	return DeviceCodeView{
		ID: cleanLine(d.ID), Session: cleanLine(d.Session), URL: link, Link: httpsHostIn(link, hosts),
		Code: cleanLine(d.UserCode), ExpiresAt: millis(d.ExpiresAt), Kind: kind,
	}
}

func (b *Broker) setAlertsLocked(items, codes json.RawMessage) {
	if len(items) == 0 || string(items) == "null" {
		return
	}
	var rawItems, rawCodes []json.RawMessage
	if json.Unmarshal(items, &rawItems) != nil {
		return
	}
	if len(codes) > 0 && string(codes) != "null" && json.Unmarshal(codes, &rawCodes) != nil {
		return
	}
	parsed := make([]alertItem, 0, len(rawItems))
	for i, raw := range rawItems {
		var a alertItem
		if err := json.Unmarshal(raw, &a); err != nil {
			b.log.Warn("skipped a malformed alert", "index", i, "err", cleanLine(err.Error()))
			continue
		}
		parsed = append(parsed, a)
	}
	parsedCodes := make([]deviceCodeItem, 0, len(rawCodes))
	for i, raw := range rawCodes {
		var d deviceCodeItem
		if err := json.Unmarshal(raw, &d); err != nil {
			b.log.Warn("skipped a malformed device code", "index", i, "err", cleanLine(err.Error()))
			continue
		}
		parsedCodes = append(parsedCodes, d)
	}
	b.alerts = parsed
	b.deviceCodes = parsedCodes
	b.alertsReady = true
	b.alertsRev++
}

func (b *Broker) clearAlertsLocked() {
	b.alerts = nil
	b.deviceCodes = nil
	b.alertsReady = false
	b.alertsRev++
}

func (b *Broker) Alerts() []AlertView {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]AlertView, 0, len(b.alerts))
	for _, a := range b.alerts {
		out = append(out, alertView(a))
	}
	return out
}

func (b *Broker) alertShown(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return id != "" && slices.ContainsFunc(b.alerts, func(a alertItem) bool { return a.ID == id })
}

func (b *Broker) AlertDismiss(ctx context.Context, id string) (reply, error) {
	if !b.alertShown(id) {
		return reply{}, errNotShownAlert
	}
	r, err := b.call(ctx, map[string]any{"type": "alerts.dismiss", "id": id}, 0)
	r.Error = cleanLine(r.Error)
	return r, err
}

func (b *Broker) signInShown(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return id != "" && slices.ContainsFunc(b.deviceCodes, func(d deviceCodeItem) bool { return d.ID == id && d.Kind == kindGcpLogin })
}

func (b *Broker) SignInCode(ctx context.Context, id, code string) (reply, error) {
	if !b.signInShown(id) {
		return reply{}, errNotShownSignIn
	}
	r, err := b.call(ctx, map[string]any{"type": "gcp.login.code", "code": code}, 0)
	r.Error = cleanLine(r.Error)
	return r, err
}

func (a *App) handleSignInCode(w http.ResponseWriter, r *http.Request, s Session) {
	var body struct {
		ID   string `json:"id"`
		Code string `json:"code"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	code := strings.TrimSpace(body.Code)
	if code == "" || len(code) > maxSignInCodeLen {
		writeError(w, http.StatusBadRequest, "paste the verification code Google showed you")
		return
	}
	res, err := a.broker.SignInCode(r.Context(), body.ID, code)
	if err != nil {
		a.brokerFailure(w, err)
		return
	}
	if !res.OK {
		writeError(w, http.StatusUnprocessableEntity, res.Error)
		return
	}
	a.audit(s, "gcp.login.code", "signin", cleanLine(body.ID))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleAlerts(w http.ResponseWriter, r *http.Request, s Session) {
	writeJSON(w, http.StatusOK, map[string]any{"alerts": a.broker.Alerts()})
}

func (a *App) handleAlertDismiss(w http.ResponseWriter, r *http.Request, s Session) {
	var body struct {
		ID string `json:"id"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	res, err := a.broker.AlertDismiss(r.Context(), body.ID)
	if err != nil {
		a.brokerFailure(w, err)
		return
	}
	if !res.OK {
		writeError(w, http.StatusUnprocessableEntity, res.Error)
		return
	}
	a.audit(s, "alerts.dismiss", "alert", cleanLine(body.ID))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
