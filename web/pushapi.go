package main

import (
	"errors"
	"net/http"
	"time"
)

const testPushCooldown = 10 * time.Second

type pushKeysBody struct {
	P256dh string `json:"p256dh"`
	Auth   string `json:"auth"`
}

func (a *App) pushEnabled() bool { return a.notifier != nil }

func (a *App) handlePushStatus(w http.ResponseWriter, r *http.Request, s Session) {
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":    a.pushEnabled(),
		"publicKey":  a.vapidPublic,
		"subscribed": len(a.pushStore.For(s.CredID, s.NodeID)) > 0,
	})
}

func (a *App) handlePushSubscribe(w http.ResponseWriter, r *http.Request, s Session) {
	if !a.pushEnabled() {
		writeError(w, http.StatusServiceUnavailable, "push notifications are not enabled on the server")
		return
	}
	var body struct {
		Endpoint string       `json:"endpoint"`
		Keys     pushKeysBody `json:"keys"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if !a.creds.Has(s.CredID) {
		writeError(w, http.StatusUnauthorized, "locked")
		return
	}
	err := a.pushStore.Add(s.CredID, s.NodeID, body.Endpoint, body.Keys.P256dh, body.Keys.Auth)
	switch {
	case errors.Is(err, errBadSubscription):
		a.log.Warn("push subscription refused", "node", s.NodeID, "credential", s.CredID)
		writeError(w, http.StatusBadRequest, err.Error())
		return
	case errors.Is(err, errSubscriptionCap), errors.Is(err, errEndpointTaken):
		writeError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		a.log.Error("could not save a push subscription", "err", err)
		writeError(w, http.StatusInternalServerError, "could not save the subscription")
		return
	}
	a.audit(s, "push.subscribe", "node", s.NodeID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *App) handlePushUnsubscribe(w http.ResponseWriter, r *http.Request, s Session) {
	var body struct {
		Endpoint string `json:"endpoint"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	removed, err := a.pushStore.Remove(s.CredID, s.NodeID, body.Endpoint)
	switch {
	case err != nil:
		a.log.Error("could not remove a push subscription", "err", err)
		writeError(w, http.StatusInternalServerError, "could not remove the subscription")
	case !removed:
		writeError(w, http.StatusNotFound, "no such subscription on this device")
	default:
		a.audit(s, "push.unsubscribe", "node", s.NodeID)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

func (a *App) handlePushTest(w http.ResponseWriter, r *http.Request, s Session) {
	if !a.pushEnabled() {
		writeError(w, http.StatusServiceUnavailable, "push notifications are not enabled on the server")
		return
	}
	if !a.testLimit.Allow(s.CredID) {
		writeError(w, http.StatusTooManyRequests, "wait a few seconds before sending another test")
		return
	}
	a.testLimit.Fail(s.CredID)
	subs := a.pushStore.For(s.CredID, s.NodeID)
	if len(subs) == 0 {
		writeError(w, http.StatusNotFound, "this device has no push subscription")
		return
	}
	a.notifier.SendTest(r.Context(), subs)
	a.audit(s, "push.test", "node", s.NodeID)
	writeJSON(w, http.StatusOK, map[string]int{"sent": len(subs)})
}
