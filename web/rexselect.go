package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"
)

const (
	rexSelectTimeout = 15 * time.Second
	rexSelectWait    = 60 * time.Second
	rexSelectEvery   = 2 * time.Second
	recentSessionTTL = 15 * time.Minute
	maxRecentSession = 64
	maxUnanswered    = 3
	showLimit        = 10
	showSpan         = time.Minute

	showDone      = "done"
	showNoClient  = "no-client"
	showAmbiguous = "ambiguous"
	showRefused   = "refused"
	showUnknown   = "unknown"
	showStopped   = "stopped"
	showNoAdapter = "unsupported"

	rexDropped = "rex_client_unavailable"
)

type recentSession struct {
	device  string
	machine string
	session string
	window  string
	at      time.Time
	busy    bool
}

// recentSessions remembers sessions a device started, so it can ask Rex to show
// those and nothing else. It is in memory: a restart forgets them.
type recentSessions struct {
	mu    sync.Mutex
	clock func() time.Time
	list  []*recentSession
}

func newRecentSessions(clock func() time.Time) *recentSessions {
	return &recentSessions{clock: clock}
}

func (b *recentSessions) add(device, machine string, at startedPane) {
	if at.Session == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.list = append(b.list, &recentSession{device: device, machine: machine, session: at.Session, window: at.Window, at: b.clock()})
	if len(b.list) > maxRecentSession {
		b.list = b.list[1:]
	}
}

// claim returns the session if this device started it recently, marked busy
// until release. A device can have one request to Rex waiting at a time.
func (b *recentSessions) claim(device, session string) (found *recentSession, busy bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range b.list {
		if s.device != device {
			continue
		}
		busy = busy || s.busy
		if s.session == session && b.clock().Sub(s.at) < recentSessionTTL {
			found = s
		}
	}
	if found != nil && !busy {
		found.busy = true
	}
	return found, busy
}

func (b *recentSessions) release(s *recentSession) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s.busy = false
}

// rexPassing are failures that a phone coming to the front can cure. After the
// ones in rexUnsure, Rex may have the request and act on it later: the adapter
// skips a reconnecting client, so an unavailable one left after it was asked,
// and ssh fails the same way before the ask as after it. A client that was
// unavailable is asked for the whole wait, the time its user has to switch to
// Rex. It too may act later, perhaps more than once, always on the same session.
var (
	rexPassing = []string{"no_ios_client", "other_ios_client", "rex_not_found"}
	rexUnsure  = []string{"", "rex_timeout", "ios_unanswered", "machine_timeout", "machine_unreachable"}
)

// showOnIOS waits for Rex on the requesting device, on the session's own rex
// server. Selecting a session twice is harmless, so anything that may pass is
// tried again until the wait is over. Each attempt has its own limit, so the
// end of the wait never cuts one short.
func (a *App) showOnIOS(ctx context.Context, s *recentSession, node string) (result, code string) {
	args := []string{"ios", "select", "--session", s.session, "--node", node}
	if s.window != "" {
		args = append(args, "--window", s.window)
	}
	if node == "" {
		return showRefused, "no-device-name"
	}
	wait := time.NewTimer(a.showWait)
	defer wait.Stop()
	unsure, dropped, ran := 0, false, false
	// After an unanswered ask, only Rex's yes settles it.
	defer func() {
		if (unsure > 0 || dropped) && result != showDone {
			result = showUnknown
		}
	}()
	for {
		if _, ok := a.devices.Get(s.device); !ok {
			return showRefused, "revoked"
		}
		_, stderr, err := a.herdr.exec(ctx, rexSelectTimeout, s.machine, args...)
		notRun := errors.Is(err, errMuxNotRun)
		if !notRun {
			ran, code = true, herdrCode(stderr)
		} else if !ran {
			code = "adapter_not_run"
		}
		switch {
		case err == nil:
			return showDone, ""
		case errors.Is(err, errMuxMissing):
			return showNoAdapter, "adapter_missing"
		case notRun:
			// The host may be short of processes or files for a moment.
		case code == rexDropped:
			dropped = true
		case code == "ambiguous_ios_client":
			return showAmbiguous, code
		case code == "usage":
			return showNoAdapter, code
		case slices.Contains(rexUnsure, code):
			// Each unanswered ask may switch Rex late, so there are few.
			if unsure++; unsure == maxUnanswered {
				return showUnknown, code
			}
		case !slices.Contains(rexPassing, code):
			return showRefused, code
		}
		select {
		case <-wait.C:
			if result = showNoClient; !ran {
				result = showNoAdapter
			}
		case <-a.done:
			result = showStopped
		case <-time.After(a.showEvery):
			continue
		}
		return result, code
	}
}

var showStatus = map[string]int{
	showDone: http.StatusOK, showNoClient: http.StatusGatewayTimeout, showAmbiguous: http.StatusConflict,
	showUnknown: http.StatusGatewayTimeout, showStopped: http.StatusServiceUnavailable,
	showRefused: http.StatusBadGateway, showNoAdapter: http.StatusServiceUnavailable,
}

func serverName(machine string) string {
	if machine == "" {
		return "this machine"
	}
	return machine
}

var showText = map[string]string{
	showAmbiguous: "more than one Rex app on this device is connected",
	showUnknown:   "Rex did not answer, and may still open the session",
	showStopped:   "broker-web is restarting",
	showRefused:   "Rex did not open the session",
	showNoAdapter: "broker-rex could not do this; reinstall it if this repeats",
}

func (a *App) handleDeviceShowSession(w http.ResponseWriter, r *http.Request, c deviceCaller) {
	if c.Key != keyFull {
		a.log.Warn("a device tried to steer Rex without its full key", "device", c.Device.ID, "key", string(c.Key))
		writeError(w, http.StatusForbidden, "that key cannot open a session in Rex")
		return
	}
	if !a.terminalsReady() || a.herdr.Mux() != muxRex || a.herdr.disabled != nil {
		writeError(w, http.StatusServiceUnavailable, "Rex is not in use here")
		return
	}
	var body struct {
		Session string `json:"session"`
	}
	if !decodeStrict(c.Body, &body) {
		writeError(w, http.StatusBadRequest, "bad request")
		return
	}
	s, busy := a.recent.claim(c.Device.ID, body.Session)
	switch {
	case s == nil:
		writeError(w, http.StatusNotFound, "this device did not start that session recently")
		return
	case busy:
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "error": "already waiting for Rex", "code": "waiting"})
		return
	}
	defer a.recent.release(s)
	if !a.showLimit.Reserve(c.Device.ID) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "error": "too many requests to show a session", "code": "limited"})
		return
	}
	// The app is suspended when its user switches to Rex, so the wait must not
	// end with its connection.
	result, code := a.showOnIOS(context.WithoutCancel(r.Context()), s, identityFrom(r).Name)
	a.auditDevice(c, "device.session-show", "machine", s.machine, "session", s.session, "result", result, "code", code)
	out := map[string]any{"ok": result == showDone, "result": result, "code": code}
	out["machine"] = s.machine
	switch text := showText[result]; {
	case result == showNoClient:
		if code == "other_ios_client" {
			out["error"] = "Rex is connected to " + serverName(s.machine) + "'s Rex server from another device, not this one"
			break
		}
		out["error"] = "Rex on this device is not connected to " + serverName(s.machine) + "'s Rex server"
	case text != "":
		out["error"] = text
	}
	writeJSON(w, showStatus[result], out)
}
