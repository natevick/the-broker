package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	devicePrefix      = "/api/device/"
	deviceHeader      = "X-Broker-Device"
	deviceTimeHeader  = "X-Broker-Time"
	deviceNonceHeader = "X-Broker-Nonce"
	deviceSigHeader   = "X-Broker-Signature"

	quickCommandLimit = 8192
	deviceReasonLimit = 300
	tailLines         = 40
	tailLimit         = 4000
	tailReadLimit     = 300
	tailReadSpan      = time.Hour
	auditDeviceTail   = "device.session"
)

var (
	errQuickOff = errors.New("this request cannot be approved from the notification; open the app")
	csiRE       = regexp.MustCompile("\x1b\\[[0-9;:]*[A-Za-z]")
)

type DeviceRequestView struct {
	PendingView
	Command  string `json:"command"`
	Quick    bool   `json:"quick"`
	QuickOff string `json:"quickOff"`
}

// quickRefusal says why a request may not be approved with the quick key, or
// "". Everything the approval covers has to be on the card, exactly. Assent's
// card fetches the whole request and scrolls, so the limit is generous; it
// stays because a very tall UILabel can render blank. Details keep their line
// breaks on the card (cleanBlock), so a newline there is allowed. Anywhere
// else a newline would be shown as a space (argv) or dropped (cleanLine), so
// it refuses.
func quickRefusal(e event) string {
	switch {
	case e.Root:
		return "root request"
	case len(e.Argv) == 0:
		return "not a plain command"
	}
	covered := append(slices.Clone(e.Argv), e.Profile, e.Cwd)
	covered = append(covered, e.Credentials...)
	if e.AWS != nil {
		covered = append(covered, e.AWS.Profile, e.AWS.AccountID, e.AWS.RoleName)
	}
	covered = append(covered, strings.Split(e.Details, "\n")...)
	size := len(quoteArgv(e.Argv))
	for i, text := range covered {
		if !printableASCII(text) {
			return "holds characters that could mislead on screen"
		}
		if i >= len(e.Argv) {
			size += len(text)
		}
	}
	if size > quickCommandLimit {
		return "too long to show in full"
	}
	return ""
}

// printableASCII also rules out right-to-left letters, look-alikes and blanks,
// which are ordinary letters to Unicode but can disguise a command.
func printableASCII(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func deviceRequestView(p PendingView, e event) DeviceRequestView {
	off := quickRefusal(e)
	command := p.Action
	if len(e.Argv) > 0 {
		command = quoteArgv(e.Argv)
	}
	if r := []rune(p.Reason); len(r) > deviceReasonLimit {
		p.Reason = string(r[:deviceReasonLimit]) + "…"
	}
	return DeviceRequestView{PendingView: p, Command: command, Quick: off == "", QuickOff: off}
}

type deviceCaller struct {
	Device Device
	Key    deviceKey
	Body   []byte
	Node   string // the node this request came from, one the device is bound to unless the route takes any
}

// device admits a request signed by one of the enrolled device's keys, from
// a tailnet node the device is bound to, inside the clock window, once.
func (a *App) device(h func(http.ResponseWriter, *http.Request, deviceCaller)) http.HandlerFunc {
	return a.deviceFrom(false, h)
}

// deviceFromAnyNode also admits a node the device is not bound to; the gate
// has still checked it. Only the request to add a node uses it.
func (a *App) deviceFromAnyNode(h func(http.ResponseWriter, *http.Request, deviceCaller)) http.HandlerFunc {
	return a.deviceFrom(true, h)
}

func (a *App) deviceFrom(anyNode bool, h func(http.ResponseWriter, *http.Request, deviceCaller)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		node := identityFrom(r).StableID
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad request")
			return
		}
		caller, why := a.verifyDevice(r, node, body, anyNode)
		if why != "" {
			// Signatures cannot be guessed, so a refusal never blocks the next
			// request; the limiter only keeps the log readable.
			if a.deviceLog.Reserve(node) {
				a.log.Warn("device request refused", "reason", why, "node", node, "path", r.URL.Path)
			}
			out := map[string]any{"ok": false, "error": "device refused"}
			switch why {
			case whyClock:
				// Only for a bound node: it alone can do something about it.
				out["code"] = "clock"
			case whyNode:
				// Only after a good signature: the app can ask to add this node.
				out["code"] = "unknown_node"
			}
			writeJSON(w, http.StatusUnauthorized, out)
			return
		}
		h(w, r, caller)
	}
}

const whyClock = "timestamp outside the window"

func (a *App) verifyDevice(r *http.Request, node string, body []byte, anyNode bool) (deviceCaller, string) {
	d, ok := a.devices.Get(r.Header.Get(deviceHeader))
	if !ok {
		return deviceCaller{}, "unknown device"
	}
	bound := d.hasNode(node)
	ts, nonce := r.Header.Get(deviceTimeHeader), r.Header.Get(deviceNonceHeader)
	if !freshTimestamp(ts, a.clock(), a.started) {
		if !bound {
			return deviceCaller{}, "device presented from another node"
		}
		return deviceCaller{}, whyClock
	}
	if !deviceNonceRE.MatchString(nonce) {
		return deviceCaller{}, "bad nonce"
	}
	msg := requestMessage(a.origin, d.ID, r.Method, r.URL.RequestURI(), ts, nonce, body)
	sig := r.Header.Get(deviceSigHeader)
	for _, name := range deviceKeys {
		if verifyDeviceSig(d.Keys[name], sig, msg) {
			if !a.nonces.use(d.ID, nonce) {
				return deviceCaller{}, "nonce already used"
			}
			if !bound && !anyNode {
				return deviceCaller{}, whyNode
			}
			return deviceCaller{Device: d, Key: name, Body: body, Node: node}, ""
		}
	}
	return deviceCaller{}, "bad signature"
}

func decodeStrict(raw []byte, v any) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil {
		return false
	}
	_, err := dec.Token()
	return err == io.EOF
}

func (a *App) auditDevice(c deviceCaller, action string, kv ...any) {
	a.log.Info("action", append([]any{"action", action, "device", c.Device.ID, "key", string(c.Key), "node", c.Node}, kv...)...)
}

func (a *App) handleDeviceEnroll(w http.ResponseWriter, r *http.Request) {
	node := identityFrom(r).StableID
	if !a.enrollLimit.Allow(node) {
		writeError(w, http.StatusTooManyRequests, "too many failed attempts; wait and retry")
		return
	}
	var body struct {
		Code   string               `json:"code"`
		Label  string               `json:"label"`
		Keys   map[deviceKey]string `json:"keys"`
		Proofs map[deviceKey]string `json:"proofs"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if !a.codes.Valid(body.Code) {
		a.enrollLimit.Fail(node)
		a.log.Warn("device enrollment code refused", "node", node)
		writeError(w, http.StatusForbidden, "invalid or expired enrollment code")
		return
	}
	msg := enrollMessage(a.origin, body.Code, body.Keys)
	for _, name := range deviceKeys {
		if !verifyDeviceSig(body.Keys[name], body.Proofs[name], msg) {
			a.enrollLimit.Fail(node)
			writeError(w, http.StatusBadRequest, errBadDevice.Error())
			return
		}
	}
	if err := a.devices.Check(node, body.Keys); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if !a.codes.Consume(body.Code) {
		a.enrollLimit.Fail(node)
		writeError(w, http.StatusForbidden, "invalid or expired enrollment code")
		return
	}
	d, err := a.devices.Add(node, body.Label, body.Keys)
	switch {
	case errors.Is(err, errBadDevice), errors.Is(err, errDeviceCap):
		writeError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		a.log.Error("could not save a device", "err", err)
		writeError(w, http.StatusInternalServerError, "could not save the device")
		return
	}
	a.log.Info("device enrolled", "device", d.ID, "node", node)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": d.ID})
}

func (a *App) handleDevicePush(w http.ResponseWriter, r *http.Request, c deviceCaller) {
	var body struct {
		Token string `json:"token"`
		Env   string `json:"env"`
	}
	if !decodeStrict(c.Body, &body) {
		writeError(w, http.StatusBadRequest, "bad request")
		return
	}
	switch err := a.devices.SetPush(c.Device.ID, body.Token, body.Env); {
	case errors.Is(err, errBadDevice), errors.Is(err, errNoDevice):
		writeError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		a.log.Error("could not save a device token", "err", err)
		writeError(w, http.StatusInternalServerError, "could not save the push token")
	default:
		a.auditDevice(c, "device.push", "env", body.Env)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

func (a *App) deviceViews() []DeviceRequestView {
	out := []DeviceRequestView{}
	for _, p := range a.snapshot().Pending {
		// The fingerprint ties the raw event to the view, so a request
		// replaced between the two reads is left out, not mixed.
		if e, err := a.broker.PendingChecked(p.ID, p.Fingerprint); err == nil {
			out = append(out, deviceRequestView(p, e))
		}
	}
	return out
}

func (a *App) handleDevicePending(w http.ResponseWriter, r *http.Request, c deviceCaller) {
	writeJSON(w, http.StatusOK, map[string]any{"connected": a.broker.Snapshot().Connected, "pending": a.deviceViews(), "serverNow": a.clock().UnixMilli()})
}

func (a *App) deviceRequest(w http.ResponseWriter, r *http.Request) (DeviceRequestView, bool) {
	id, err := strconv.Atoi(r.URL.Query().Get("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad request")
		return DeviceRequestView{}, false
	}
	for _, v := range a.deviceViews() {
		if v.ID == id {
			return v, true
		}
	}
	if !a.broker.settled() {
		writeError(w, http.StatusServiceUnavailable, errBrokerDown.Error())
		return DeviceRequestView{}, false
	}
	writeError(w, http.StatusNotFound, errNotPending.Error())
	return DeviceRequestView{}, false
}

func (a *App) handleDeviceRequest(w http.ResponseWriter, r *http.Request, c deviceCaller) {
	if v, ok := a.deviceRequest(w, r); ok {
		if a.devicePush != nil {
			a.devicePush.Ack(c.Device.nodes(), pushApproval, strconv.Itoa(v.ID))
		}
		writeJSON(w, http.StatusOK, v)
	}
}

// handleDeviceReceipt records that the app got an alert or device code push. An
// approval has no receipt here: its receipt is fetching the request.
func (a *App) handleDeviceReceipt(w http.ResponseWriter, r *http.Request, c deviceCaller) {
	var body struct {
		Type string `json:"t"`
		ID   string `json:"id"`
	}
	if !decodeStrict(c.Body, &body) || (body.Type != pushAlert && body.Type != pushDeviceCode) || opaqueID(body.ID) == "" {
		writeError(w, http.StatusBadRequest, "bad request")
		return
	}
	if a.devicePush == nil || !a.devicePush.Ack(c.Device.nodes(), body.Type, body.ID) {
		writeError(w, http.StatusNotFound, "no such notification")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func plainTail(raw []byte) string {
	text := csiRE.ReplaceAllString(string(stripEscapes(raw)), "")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if at := strings.LastIndexByte(strings.TrimRight(l, "\r"), '\r'); at >= 0 {
			l = l[at+1:]
		}
		lines[i] = strings.TrimRight(cleanLine(l), " ")
	}
	lines = slices.CompactFunc(lines, func(x, y string) bool { return x == "" && y == "" })
	text = strings.Trim(strings.Join(lines, "\n"), "\n")
	if lines = strings.Split(text, "\n"); len(lines) > tailLines {
		lines = lines[len(lines)-tailLines:]
	}
	text = strings.Join(lines, "\n")
	if r := []rune(text); len(r) > tailLimit {
		text = string(r[len(r)-tailLimit:])
	}
	return text
}

// handleDeviceSession reads recent output of the pane the request claims to
// come from. The pane is the requester's claim, so it is context, not evidence.
func (a *App) handleDeviceSession(w http.ResponseWriter, r *http.Request, c deviceCaller) {
	v, ok := a.deviceRequest(w, r)
	if !ok {
		return
	}
	if !a.terminalsReady() || v.Session == nil || v.Session.Pane == "" {
		writeError(w, http.StatusNotFound, "no session is known for this request")
		return
	}
	a.panes.Get(r.Context())
	pane, ok := a.panes.ClaimedPane(a.approvalSrc, v.Session.Pane)
	if !ok {
		writeError(w, http.StatusNotFound, "no session is known for this request")
		return
	}
	if !a.tailLimit.Reserve(c.Device.ID) {
		writeError(w, http.StatusTooManyRequests, "too many session reads; wait and retry")
		return
	}
	lines := historyMinLines
	raw, err := a.herdr.PaneHistory(r.Context(), pane.Machine, pane.Pane, lines)
	if err != nil {
		a.log.Warn("device session read failed", "machine", pane.Machine, "pane", pane.Pane, "err", err)
		writeError(w, http.StatusBadGateway, "could not read the session")
		return
	}
	tail := plainTail(raw)
	size := len(tail)
	if err := a.termAudit.Record(AuditEntry{Event: auditDeviceTail, Credential: "device:" + c.Device.ID, Node: c.Node, Machine: pane.Machine, Pane: pane.Pane, Lines: &lines, Bytes: &size}); err != nil {
		a.log.Error("terminal audit failed", "err", err)
	}
	a.auditDevice(c, auditDeviceTail, "machine", pane.Machine, "pane", pane.Pane, "bytes", size)
	writeJSON(w, http.StatusOK, map[string]any{"id": v.ID, "name": cleanLine(pane.Workspace), "agent": cleanLine(pane.Agent), "state": cleanLine(pane.State), "pane": pane.Pane, "tail": tail})
}

func (a *App) handleDeviceDecide(w http.ResponseWriter, r *http.Request, c deviceCaller) {
	var body struct {
		ID          int    `json:"id"`
		Fingerprint string `json:"fingerprint"`
		Decision    string `json:"decision"`
	}
	if !decodeStrict(c.Body, &body) || (body.Decision != "approve" && body.Decision != "deny") {
		writeError(w, http.StatusBadRequest, "bad request")
		return
	}
	if body.Decision == "approve" {
		switch c.Key {
		case keyFull:
		case keyQuick:
			e, err := a.broker.PendingChecked(body.ID, body.Fingerprint)
			if err != nil {
				a.brokerFailure(w, err)
				return
			}
			if why := quickRefusal(e); why != "" {
				a.auditDevice(c, "device.quick-refused", "request", body.ID, "reason", why)
				writeError(w, http.StatusForbidden, errQuickOff.Error())
				return
			}
		default:
			a.log.Warn("a device tried to approve with its read key", "device", c.Device.ID)
			writeError(w, http.StatusForbidden, "that key cannot approve")
			return
		}
	}
	// Decide re-checks the fingerprint, which covers everything quickRefusal read.
	if err := a.broker.Decide(body.ID, body.Fingerprint, body.Decision); err != nil {
		a.brokerFailure(w, err)
		return
	}
	a.auditDevice(c, "device."+body.Decision, "request", body.ID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleDeviceNewSession starts a session from an alert the broker still lists.
// The full key signs the exact text, so Face ID covers what was on screen.
func (a *App) handleDeviceNewSession(w http.ResponseWriter, r *http.Request, c deviceCaller) {
	if c.Key != keyFull {
		a.log.Warn("a device tried to start a session without its full key", "device", c.Device.ID, "key", string(c.Key))
		writeError(w, http.StatusForbidden, "that key cannot start a session")
		return
	}
	if !a.terminalsReady() {
		writeError(w, http.StatusServiceUnavailable, "terminals are not available")
		return
	}
	var body struct {
		Alert string `json:"alert"`
		newSessionBody
	}
	if !decodeStrict(c.Body, &body) {
		writeError(w, http.StatusBadRequest, "bad request")
		return
	}
	if !a.broker.alertShown(body.Alert) {
		writeError(w, http.StatusConflict, errNotShownAlert.Error())
		return
	}
	status, out, at := a.createSession(r, Session{CredID: deviceCred(c.Device.ID), NodeID: c.Node}, body.newSessionBody)
	a.auditDevice(c, "device.session-new", "alert", cleanLine(body.Alert), "status", status)
	if machine, ok := out["machine"].(string); ok {
		a.recent.add(c.Device.ID, machine, at)
	}
	writeJSON(w, status, out)
}
