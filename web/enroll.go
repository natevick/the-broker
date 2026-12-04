package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	enrollTTL      = 10 * time.Minute
	enrollAlphabet = "ABCDEFGHJKMNPQRSTVWXYZ23456789"
	enrollLength   = 10
)

type EnrollCodes struct {
	mu      sync.Mutex
	clock   func() time.Time
	code    string
	expires time.Time
}

func newEnrollCodes(clock func() time.Time) *EnrollCodes {
	return &EnrollCodes{clock: clock}
}

func normalizeCode(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	return strings.NewReplacer("-", "", " ", "").Replace(s)
}

func randomCodeChars(n int, entropy io.Reader) (string, error) {
	limit := byte(256 - 256%len(enrollAlphabet))
	out := make([]byte, 0, n)
	buf := make([]byte, n*2)
	for len(out) < n {
		if _, err := io.ReadFull(entropy, buf); err != nil {
			return "", err
		}
		for _, v := range buf {
			if v < limit && len(out) < n {
				out = append(out, enrollAlphabet[int(v)%len(enrollAlphabet)])
			}
		}
	}
	return string(out), nil
}

func (e *EnrollCodes) Issue() (code string, expires time.Time, err error) {
	chars, err := randomCodeChars(enrollLength, rand.Reader)
	if err != nil {
		return "", time.Time{}, err
	}
	code = chars[:enrollLength/2] + "-" + chars[enrollLength/2:]
	e.mu.Lock()
	defer e.mu.Unlock()
	e.code = normalizeCode(code)
	e.expires = e.clock().Add(enrollTTL)
	return code, e.expires, nil
}

func (e *EnrollCodes) matchLocked(code string) bool {
	if e.code == "" || e.clock().After(e.expires) {
		return false
	}
	got := normalizeCode(code)
	return subtle.ConstantTimeCompare([]byte(got), []byte(e.code)) == 1
}

func (e *EnrollCodes) Valid(code string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.matchLocked(code)
}

func (e *EnrollCodes) Consume(code string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.matchLocked(code) {
		return false
	}
	e.code = ""
	return true
}

type adminAPI struct {
	codes    *EnrollCodes
	creds    *CredStore
	sessions *Sessions
	terms    *Terminals
	push     *PushStore
	devices  *DeviceStore
	nodeAsks *nodeRequests
	origin   string
	log      *slog.Logger
}

func (a *adminAPI) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /enroll", func(w http.ResponseWriter, r *http.Request) {
		code, expires, err := a.codes.Issue()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not issue a code"})
			return
		}
		a.log.Info("enrollment code issued", "expires", expires.Format(time.RFC3339))
		writeJSON(w, http.StatusOK, map[string]any{"code": code, "expires": expires, "url": a.origin + "/enroll"})
	})
	mux.HandleFunc("GET /credentials", func(w http.ResponseWriter, r *http.Request) {
		type row struct {
			ID       string    `json:"id"`
			Label    string    `json:"label"`
			Created  time.Time `json:"created"`
			LastUsed time.Time `json:"lastUsed"`
		}
		rows := []row{}
		for _, c := range a.creds.List() {
			rows = append(rows, row{c.ID, c.Label, c.Created, c.LastUsed})
		}
		writeJSON(w, http.StatusOK, rows)
	})
	mux.HandleFunc("POST /credentials/revoke", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID string `json:"id"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body) != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		id, err := a.creds.Revoke(body.ID)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		for _, sessionID := range a.sessions.RevokeCredential(id) {
			a.terms.closeSession(sessionID, errTermLocked)
		}
		dropped, err := a.push.RemoveCredential(id)
		if err != nil {
			a.log.Error("credential revoked but its push subscriptions could not be removed", "credential", id, "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "credential " + id + " is revoked, but its push subscriptions could not be removed: " + cleanLine(err.Error())})
			return
		}
		a.log.Info("credential revoked", "credential", id, "push_subscriptions_removed", dropped)
		writeJSON(w, http.StatusOK, map[string]string{"revoked": id})
	})
	if a.devices == nil {
		return mux
	}
	mux.HandleFunc("GET /devices", func(w http.ResponseWriter, r *http.Request) {
		rows := []deviceRow{}
		for _, d := range a.devices.List() {
			rows = append(rows, deviceRow{d.ID, d.Label, d.NodeID, d.nodes(), d.PushToken != "", d.Created})
		}
		writeJSON(w, http.StatusOK, rows)
	})
	mux.HandleFunc("POST /devices/revoke", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID string `json:"id"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body) != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		id, err := a.devices.Revoke(body.ID)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		for _, sessionID := range a.sessions.RevokeCredential(deviceCred(id)) {
			a.terms.closeSession(sessionID, errTermLocked)
		}
		if a.nodeAsks != nil {
			a.nodeAsks.drop(id)
		}
		a.log.Info("device revoked", "device", id)
		writeJSON(w, http.StatusOK, map[string]string{"revoked": id})
	})
	if a.nodeAsks == nil {
		return mux
	}
	mux.HandleFunc("GET /devices/nodes", func(w http.ResponseWriter, r *http.Request) {
		rows := []nodeRequest{}
		for _, ask := range a.nodeAsks.list() {
			// An approve that raced the ask has bound it already.
			if d, ok := a.devices.Get(ask.Device); ok && !d.hasNode(ask.Node) {
				rows = append(rows, ask)
			}
		}
		writeJSON(w, http.StatusOK, rows)
	})
	mux.HandleFunc("POST /devices/nodes/approve", a.approveNode)
	return mux
}

type deviceRow struct {
	ID      string    `json:"id"`
	Label   string    `json:"label"`
	Node    string    `json:"node"`
	Nodes   []string  `json:"nodes"`
	Push    bool      `json:"push"`
	Created time.Time `json:"created"`
}

func peerAllowed(peerUID, serverUID uint32) bool { return peerUID == serverUID }

type peerCheckedListener struct {
	net.Listener
	uid uint32
	log *slog.Logger
}

func (l peerCheckedListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if err := checkPeer(conn, l.uid); err != nil {
			l.log.Warn("admin socket peer refused", "err", err.Error())
			conn.Close()
			continue
		}
		return conn, nil
	}
}

const maxSocketPath = 100

func serveAdmin(ctx context.Context, path string, api *adminAPI) error {
	if len(path) > maxSocketPath {
		return fmt.Errorf("admin socket path is %d bytes; unix sockets allow about %d. Use a shorter BROKER_WEB_STATE", len(path), maxSocketPath)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return err
	}
	srv := &http.Server{Handler: api.handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		srv.Close()
		os.Remove(path)
	}()
	go func() {
		if err := srv.Serve(peerCheckedListener{Listener: ln, uid: uint32(os.Getuid()), log: api.log}); err != nil && !errors.Is(err, http.ErrServerClosed) {
			api.log.Error("admin socket stopped", "err", err)
		}
	}()
	return nil
}

func adminClient(path string) *http.Client {
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		}},
	}
}

func adminCall(path, method, route string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = strings.NewReader(string(raw))
	}
	req, err := http.NewRequest(method, "http://admin"+route, body)
	if err != nil {
		return err
	}
	resp, err := adminClient(path).Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach the running broker-web at %s: %w", path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		return fmt.Errorf("broker-web refused: %s", cleanLine(e.Error))
	}
	return json.Unmarshal(raw, out)
}
