package main

import (
	"net/http"
	"slices"
	"strings"
)

const deviceCredPrefix = "device:"

func deviceCred(id string) string { return deviceCredPrefix + id }

// The app is a companion to Rex, which owns terminals. Anything that reaches a
// terminal, types into one or starts a session by hand is left off this list.
var nativeRoutes = []string{
	"/api/state", "/api/events", "/api/lock", "/api/ping", "/api/about", "/api/sessions", "/api/mode",
	"/api/approve", "/api/deny", "/api/always", "/api/deny-batch",
	"/api/queue/approve", "/api/queue/deny", "/api/queue/deny-batch",
	"/api/asks/approve", "/api/asks/deny", "/api/alerts", "/api/alerts/dismiss",
	"/api/grant/preview", "/api/grant/create", "/api/grant/new", "/api/grant/new/preview",
	"/api/grant/edit", "/api/grant/extend", "/api/grant/revoke",
	"/api/repeat-asks", "/api/repeat-asks/advise",
	"/api/chat", "/api/chat/new", "/api/chat/messages", "/api/chat/send", "/api/chat/upload",
	"/api/chat/events", "/api/chat/stop", "/api/chat/delete",
}

func nativeRoute(path string) bool { return slices.Contains(nativeRoutes, path) }

// bearerToken returns the native session a request presents. A request that
// also looks like a browser's (cookie, Origin, Sec-Fetch-Site) has none.
func bearerToken(r *http.Request) string {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !nativeRoute(r.URL.Path) || r.Header.Get("Cookie") != "" || r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
		return ""
	}
	return token
}

// nativeRequest reports whether the request carries a live native session.
// Browsers cannot send one cross-site: it is never a cookie, and Authorization
// forces a preflight this server refuses.
func (a *App) nativeRequest(r *http.Request) bool {
	token := bearerToken(r)
	if token == "" {
		return false
	}
	s, fault := a.sessions.Get(token, identityFrom(r).StableID, false)
	if fault == faultWrongNode {
		a.log.Warn("native session presented from another node", "node", identityFrom(r).StableID)
	}
	return fault == faultNone && s.Native
}

// deviceLive reports whether the device behind a native session is still
// enrolled, so a session made while it was being revoked is worth nothing.
func (a *App) deviceLive(s Session) bool {
	id, ok := strings.CutPrefix(s.CredID, deviceCredPrefix)
	if !ok || a.devices == nil {
		return false
	}
	_, ok = a.devices.Get(id)
	return ok
}

// handleDeviceUnlock trades a full-key signature (Face ID) for a session that
// works on nativeRoutes, with the same idle and maximum times as a passkey's.
func (a *App) handleDeviceUnlock(w http.ResponseWriter, r *http.Request, c deviceCaller) {
	if c.Key != keyFull {
		writeError(w, http.StatusForbidden, "that key cannot unlock")
		return
	}
	a.sessions.RevokeCredential(deviceCred(c.Device.ID))
	s, err := a.sessions.CreateNative(deviceCred(c.Device.ID), c.Node)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not complete unlock")
		return
	}
	a.auditDevice(c, "device.unlock")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "session": s.ID})
}
