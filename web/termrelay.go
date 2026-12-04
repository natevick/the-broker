package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

const (
	termReadLimit   = 32 << 10
	termWriteWait   = 10 * time.Second
	termCloseWait   = 2 * time.Second
	termOutputChunk = 32 << 10
	termStartCols   = 80
	termStartRows   = 24
	termMaxCols     = 500
	termMaxRows     = 200
	termMinSize     = 2
	termControlMax  = 128
	termWheelMax    = 20
	termWheelRate   = 80
)

var (
	errTermEnded       = errors.New("session ended")
	errTermClient      = errors.New("client closed")
	errTermProtocol    = errors.New("protocol error")
	errTermLocked      = errors.New("locked")
	errTermUnlockEnded = errors.New("unlock expired")
	errTermShutdown    = errors.New("server stopping")
	errTermLost        = errors.New("connection lost")
	errTermSlow        = errors.New("client too slow")
)

func closeFor(cause error) (websocket.StatusCode, string) {
	switch {
	case errors.Is(cause, errReplaced):
		return websocket.StatusGoingAway, errReplaced.Error()
	case errors.Is(cause, errTermLocked), errors.Is(cause, errTermUnlockEnded), errors.Is(cause, errTermShutdown):
		return websocket.StatusGoingAway, cause.Error()
	case errors.Is(cause, errTermProtocol):
		return websocket.StatusPolicyViolation, errTermProtocol.Error()
	case errors.Is(cause, errTermEnded), errors.Is(cause, errTermClient):
		return websocket.StatusNormalClosure, cause.Error()
	case errors.Is(cause, errTermSlow), errors.Is(cause, errTermLost):
		return websocket.StatusGoingAway, cause.Error()
	}
	return websocket.StatusInternalError, "session ended"
}

func parseControl(data []byte, kind string, fields ...string) (map[string]json.RawMessage, bool) {
	if len(data) > termControlMax {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		return nil, false
	}
	raw := map[string]json.RawMessage{}
	for dec.More() {
		key, err := dec.Token()
		name, isName := key.(string)
		if err != nil || !isName {
			return nil, false
		}
		var value json.RawMessage
		if _, dup := raw[name]; dup || dec.Decode(&value) != nil {
			return nil, false
		}
		raw[name] = value
	}
	if closing, err := dec.Token(); err != nil || closing != json.Delim('}') {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	var typ string
	if len(raw) != len(fields)+1 || json.Unmarshal(raw["t"], &typ) != nil || typ != kind {
		return nil, false
	}
	for _, f := range fields {
		if _, ok := raw[f]; !ok {
			return nil, false
		}
	}
	return raw, true
}

func intField(raw map[string]json.RawMessage, name string) (int, bool) {
	var n int
	return n, json.Unmarshal(raw[name], &n) == nil
}

func parseResize(data []byte) (cols, rows int, ok bool) {
	raw, ok := parseControl(data, "resize", "cols", "rows")
	if !ok {
		return 0, 0, false
	}
	cols, okCols := intField(raw, "cols")
	rows, okRows := intField(raw, "rows")
	if !okCols || !okRows || cols < termMinSize || cols > termMaxCols || rows < termMinSize || rows > termMaxRows {
		return 0, 0, false
	}
	return cols, rows, true
}

var wheelNotch = map[string]string{
	"up":   "\x1b[<64;1;1M",
	"down": "\x1b[<65;1;1M",
}

func parseWheel(data []byte) ([]byte, bool) {
	raw, ok := parseControl(data, "wheel", "dir", "n")
	if !ok {
		return nil, false
	}
	var dir string
	if json.Unmarshal(raw["dir"], &dir) != nil {
		return nil, false
	}
	n, okN := intField(raw, "n")
	notch, okDir := wheelNotch[dir]
	if !okN || !okDir || n < 1 || n > termWheelMax {
		return nil, false
	}
	return []byte(strings.Repeat(notch, n)), true
}

func (a *App) handleTerminalWS(w http.ResponseWriter, r *http.Request) {
	if !a.terminalsReady() {
		writeError(w, http.StatusServiceUnavailable, "terminals are not available")
		return
	}
	select {
	case <-a.done:
		writeError(w, http.StatusServiceUnavailable, "server is stopping")
		return
	default:
	}
	if !a.sameOriginUpgrade(r) {
		a.refuse(w, r, "terminal upgrade is not same-origin")
		return
	}
	if r.Header.Get("Sec-WebSocket-Protocol") != "" {
		writeError(w, http.StatusBadRequest, "subprotocols are not accepted")
		return
	}
	sess, ok := a.sessionFor(r, true)
	if !ok {
		writeError(w, http.StatusUnauthorized, "locked")
		return
	}
	node := identityFrom(r).StableID
	tk, ok := a.terms.redeem(r.URL.Query().Get("ticket"))
	if !ok {
		a.log.Warn("terminal ticket refused", "node", node, "reason", "missing, expired or reused")
		writeError(w, http.StatusForbidden, "terminal ticket is missing, expired or already used")
		return
	}
	if tk.sessionID != sess.ID || tk.credID != sess.CredID || tk.nodeID != node || tk.nodeID != sess.NodeID || !a.creds.Has(sess.CredID) {
		a.log.Warn("terminal ticket refused", "node", node, "reason", "bound to another session, credential or node")
		writeError(w, http.StatusForbidden, "terminal ticket does not belong to this session")
		return
	}
	if tk.mode == termModeInput && !sess.InputGranted {
		writeError(w, http.StatusForbidden, "typing is not enabled for this session")
		return
	}
	cmd, err := a.herdr.AttachCmd(tk.key.machine, tk.key.pane)
	if err != nil {
		writeError(w, http.StatusBadRequest, "cannot attach to that session")
		return
	}
	originURL, err := url.Parse(a.origin)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "bad server origin")
		return
	}
	ctx, stop := context.WithCancelCause(context.Background())
	defer stop(nil)
	att := &attachment{key: tk.key, sessionID: sess.ID, stop: stop, done: make(chan struct{})}
	a.terms.relays.Add(1)
	defer a.terms.relays.Done()
	if err := a.terms.claim(att, tk.replace); err != nil {
		if errors.Is(err, errOccupied) {
			writeOccupied(w)
		} else {
			writeError(w, http.StatusConflict, err.Error())
		}
		return
	}
	defer a.terms.release(att)
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns:  []string{originURL.Host},
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(termReadLimit)
	a.runRelay(ctx, conn, cmd, sess, tk)
}

func (a *App) sameOriginUpgrade(r *http.Request) bool {
	if r.Header.Get("Origin") != a.origin {
		return false
	}
	site := r.Header.Get("Sec-Fetch-Site")
	return site == "" || site == "same-origin"
}

func (a *App) recordTerminal(sess Session, tk termTicket, event string, extra func(*AuditEntry)) error {
	e := AuditEntry{Event: event, Credential: sess.CredID, Node: sess.NodeID, Machine: tk.key.machine, Pane: tk.key.pane, Mode: tk.mode}
	if extra != nil {
		extra(&e)
	}
	return a.termAudit.Record(e)
}

func (a *App) runRelay(ctx context.Context, conn *websocket.Conn, cmd *exec.Cmd, sess Session, tk termTicket) {
	started := a.clock()
	for _, event := range openEvents(tk.mode) {
		if err := a.recordTerminal(sess, tk, event, nil); err != nil {
			a.log.Error("terminal audit failed; refusing the session", "err", err)
			_ = conn.Close(websocket.StatusInternalError, "audit log unavailable")
			return
		}
	}
	a.audit(sess, "terminal.open", "machine", tk.key.machine, "pane", tk.key.pane, "mode", tk.mode, "build", tk.build)
	proc, err := startPTY(cmd, termStartCols, termStartRows)
	if err != nil {
		a.log.Error("could not start the "+a.herdr.Mux()+" attach", "err", err)
		_ = conn.Close(websocket.StatusInternalError, "could not start the session")
		a.finishAudit(sess, tk, started, errors.New("could not start the session"))
		return
	}
	cause := a.pump(ctx, conn, proc, sess, tk)
	_, text := closeFor(cause)
	a.finishAudit(sess, tk, started, errors.New(text))
}

func openEvents(mode string) []string {
	if mode == termModeInput {
		return []string{auditOpen, auditInputEnable}
	}
	return []string{auditOpen}
}

func (a *App) finishAudit(sess Session, tk termTicket, started time.Time, reason error) {
	elapsed := a.clock().Sub(started).Milliseconds()
	err := a.recordTerminal(sess, tk, auditClose, func(e *AuditEntry) {
		e.DurationMs = &elapsed
		e.Reason = reason.Error()
	})
	if err != nil {
		a.log.Error("terminal audit failed", "err", err)
	}
	a.audit(sess, "terminal.close", "machine", tk.key.machine, "pane", tk.key.pane, "mode", tk.mode, "durationMs", elapsed, "reason", reason.Error())
}

func (a *App) pump(ctx context.Context, conn *websocket.Conn, proc *ptyProc, sess Session, tk termTicket) error {
	pumpCtx, finish := context.WithCancelCause(ctx)
	defer finish(nil)
	var active atomic.Bool
	var wg sync.WaitGroup
	gate := newWheelGate(tk.mode == termModeInput, tk.wheel, 3*a.wheelEvery+wheelProbeTimeout)
	wg.Add(3)
	go func() {
		defer wg.Done()
		a.pumpOutput(pumpCtx, conn, proc, finish)
	}()
	go func() {
		defer wg.Done()
		pumpInput(conn, proc, tk.mode, gate, newLimiter(termWheelRate, time.Second, a.clock), &active, finish)
	}()
	if !gate.always {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.watchWheel(pumpCtx, conn, tk.key, gate)
		}()
	}
	go func() {
		defer wg.Done()
		a.watch(pumpCtx, conn, sess, &active, finish)
	}()
	<-pumpCtx.Done()
	cause := context.Cause(pumpCtx)
	proc.Stop()
	closeCtx, cancel := context.WithTimeout(context.Background(), termCloseWait)
	defer cancel()
	code, text := closeFor(cause)
	done := make(chan struct{})
	go func() {
		_ = conn.Close(code, text)
		close(done)
	}()
	select {
	case <-done:
	case <-closeCtx.Done():
		_ = conn.CloseNow()
	}
	wg.Wait()
	return cause
}

func (a *App) pumpOutput(ctx context.Context, conn *websocket.Conn, proc *ptyProc, finish context.CancelCauseFunc) {
	buf := make([]byte, termOutputChunk)
	for {
		n, err := proc.master.Read(buf)
		if n > 0 {
			if ctx.Err() != nil {
				return
			}
			writeCtx, cancel := context.WithTimeout(context.Background(), termWriteWait)
			werr := conn.Write(writeCtx, websocket.MessageBinary, buf[:n])
			cancel()
			if werr != nil {
				if ctx.Err() == nil {
					finish(errTermSlow)
				}
				return
			}
		}
		if err != nil {
			finish(errTermEnded)
			return
		}
	}
}

func pumpInput(conn *websocket.Conn, proc *ptyProc, mode string, gate *wheelGate, wheelRate *limiter, active *atomic.Bool, finish context.CancelCauseFunc) {
	for {
		typ, data, err := conn.Read(context.Background())
		if err != nil {
			finish(errTermClient)
			return
		}
		active.Store(true)
		switch typ {
		case websocket.MessageText:
			if cols, rows, ok := parseResize(data); ok {
				_ = proc.Resize(cols, rows)
				continue
			}
			wheel, ok := parseWheel(data)
			if !ok {
				finish(errTermProtocol)
				return
			}
			if !gate.allow() || !wheelRate.Reserve("") {
				continue
			}
			if _, err := proc.master.Write(wheel); err != nil {
				finish(errTermEnded)
				return
			}
		case websocket.MessageBinary:
			if mode != termModeInput {
				continue
			}
			if _, err := proc.master.Write(data); err != nil {
				finish(errTermEnded)
				return
			}
		}
	}
}

func (a *App) watch(ctx context.Context, conn *websocket.Conn, sess Session, active *atomic.Bool, finish context.CancelCauseFunc) {
	check := time.NewTicker(a.termWatch)
	ping := time.NewTicker(a.termPing)
	defer check.Stop()
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.done:
			finish(errTermShutdown)
			return
		case <-check.C:
			if _, fault := a.sessions.Get(sess.ID, sess.NodeID, active.Swap(false)); fault == faultExpired {
				finish(errTermUnlockEnded)
				return
			} else if fault != faultNone || !a.creds.Has(sess.CredID) {
				finish(errTermLocked)
				return
			}
		case <-ping.C:
			pingCtx, cancel := context.WithTimeout(ctx, a.termPingGap)
			err := conn.Ping(pingCtx)
			cancel()
			if err != nil && ctx.Err() == nil {
				finish(errTermLost)
				return
			}
		}
	}
}
