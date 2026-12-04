package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type termFixture struct {
	*fixture
	dir       *fakeHerdrDir
	herdr     *Herdr
	src       *fakePaneSource
	audit     *TerminalAudit
	auditPath string
	auth      *softAuthenticator
	cookie    string
	cred      string
	server    *httptest.Server

	lingerAfterOutput time.Duration
}

type lingerConn struct {
	net.Conn
	linger time.Duration
}

func (c lingerConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if bytes.Contains(p, []byte(fakeOutput)) {
		time.Sleep(c.linger)
	}
	return n, err
}

type lingerWriter struct {
	http.ResponseWriter
	linger time.Duration
}

func (w lingerWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	slow := lingerConn{conn, w.linger}
	return slow, bufio.NewReadWriter(rw.Reader, bufio.NewWriter(slow)), nil
}

func defaultPanes() *fakePaneSource {
	src := newFakePaneSource("agent")
	src.set("", pane("w1:p1", "claude", "working"), pane("w1:p2", "grok", "idle"))
	src.set("agent", pane("w1:p1", "claude", "blocked"))
	return src
}

func newTermFixtureWith(t *testing.T, src *fakePaneSource) *termFixture {
	t.Helper()
	if src == nil {
		src = defaultPanes()
	}
	tf := &termFixture{dir: newFakeHerdrDir(t), src: src}
	killLeftovers(t, tf.dir)
	tf.herdr = tf.dir.herdr("agent")
	tf.auditPath = filepath.Join(shortTempDir(t), "terminal-audit.jsonl")
	tf.fixture = newFixtureWith(t, func(fx *fixture, d *AppDeps) {
		var err error
		tf.audit, err = openTerminalAudit(tf.auditPath, fx.clock.Now)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { tf.audit.Close() })
		d.Herdr = tf.herdr
		d.Panes = newPanes(src, fx.clock.Now, slog.New(slog.NewTextHandler(&syncBuffer{}, nil)), nil)
		d.Audit = tf.audit
		d.Ask = AskConfig{Machine: "agent", Cwd: "/home/agent", Agent: "claude"}
	})
	tf.auth = tf.enrolled(phoneAddr)
	_, finish := tf.unlock(tf.auth, phoneAddr, flagUV)
	tf.cookie = cookieNamed(finish, sessionCookie).Value
	tf.cred = credID(tf.auth.credID)
	t.Cleanup(tf.app.Close)
	return tf
}

func newTermFixture(t *testing.T) *termFixture { return newTermFixtureWith(t, nil) }

func (tf *termFixture) target(machine, pane, mode string, replace bool) map[string]any {
	return map[string]any{"machine": machine, "pane": pane, "mode": mode, "replace": replace}
}

func (tf *termFixture) inputStepUp(flags byte, opts ...reqOpt) (begin, finish *httptest.ResponseRecorder) {
	tf.t.Helper()
	opts = append([]reqOpt{withCookie(tf.cookie)}, opts...)
	begin = tf.post("/api/input/begin", map[string]any{}, opts...)
	if begin.Code != http.StatusOK {
		return begin, nil
	}
	return begin, tf.post("/api/input/finish", tf.auth.assert(tf.t, begin.Body.Bytes(), flags|flagUP, testOrigin), opts...)
}

func (tf *termFixture) grantInput() {
	tf.t.Helper()
	begin, finish := tf.inputStepUp(flagUV)
	if finish == nil || finish.Code != http.StatusOK {
		tf.t.Fatalf("input step-up failed: begin %d %s finish %v", begin.Code, begin.Body, finish)
	}
}

func (tf *termFixture) requestTicket(machine, pane, mode string, replace bool) *httptest.ResponseRecorder {
	tf.t.Helper()
	return tf.post("/api/terminal/ticket", tf.target(machine, pane, mode, replace), withCookie(tf.cookie))
}

func (tf *termFixture) ticket(machine, pane, mode string, replace bool) string {
	tf.t.Helper()
	if mode == termModeInput && !tf.sessionOf(tf.cookie).InputGranted {
		tf.grantInput()
	}
	rec := tf.requestTicket(machine, pane, mode, replace)
	if rec.Code != http.StatusOK {
		tf.t.Fatalf("ticket for %s %s:%s failed: %d %s", mode, machine, pane, rec.Code, rec.Body)
	}
	body := decodeBody(tf.t, rec)
	if body["mode"] != mode {
		tf.t.Fatalf("ticket mode %v, want %s", body["mode"], mode)
	}
	return body["ticket"].(string)
}

func (tf *termFixture) sessionOf(cookie string) Session {
	tf.t.Helper()
	s, fault := tf.sessions.Get(cookie, "nPHONE", false)
	if fault != faultNone {
		tf.t.Fatal(fault)
	}
	return s
}

func (tf *termFixture) reunlock() string {
	tf.t.Helper()
	_, finish := tf.unlock(tf.auth, phoneAddr, flagUV)
	return cookieNamed(finish, sessionCookie).Value
}

func (tf *termFixture) liveCeremonies(sessionID string) []inputCeremony {
	var out []inputCeremony
	for _, held := range tf.app.terms.ceremonies.live[sessionID] {
		out = append(out, held.value)
	}
	return out
}

func (tf *termFixture) wsServer() *httptest.Server {
	if tf.server == nil {
		tf.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if v := r.Header.Get("X-Test-Remote"); v != "" {
				r.RemoteAddr = v
			}
			if tf.lingerAfterOutput > 0 {
				w = lingerWriter{w, tf.lingerAfterOutput}
			}
			tf.handler.ServeHTTP(w, r)
		}))
		tf.t.Cleanup(tf.server.Close)
	}
	return tf.server
}

func (tf *termFixture) dial(ticket string, overrides map[string]string) (*websocket.Conn, *http.Response, error) {
	tf.t.Helper()
	srv := tf.wsServer()
	header := http.Header{}
	header.Set("Origin", testOrigin)
	header.Set("Sec-Fetch-Site", "same-origin")
	header.Set("Cookie", sessionCookie+"="+tf.cookie)
	header.Set("X-Test-Remote", phoneAddr)
	for k, v := range overrides {
		if v == "" {
			header.Del(k)
		} else {
			header.Set(k, v)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/terminal"
	if ticket != "" {
		url += "?ticket=" + ticket
	}
	return websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: header})
}

func (tf *termFixture) mustDial(ticket string) *websocket.Conn {
	tf.t.Helper()
	conn, resp, err := tf.dial(ticket, nil)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		tf.t.Fatalf("dial: %v (status %d)", err, status)
	}
	tf.t.Cleanup(func() { conn.CloseNow() })
	return conn
}

func (tf *termFixture) refusedStatus(ticket string, overrides map[string]string) int {
	tf.t.Helper()
	conn, resp, err := tf.dial(ticket, overrides)
	if err == nil {
		conn.CloseNow()
		tf.t.Fatalf("the upgrade was accepted (overrides %v)", overrides)
	}
	if resp == nil {
		tf.t.Fatalf("no response: %v", err)
	}
	return resp.StatusCode
}

func readUntil(t *testing.T, conn *websocket.Conn, want string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var got strings.Builder
	for !strings.Contains(got.String(), want) {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for %q, read %q: %v", want, got.String(), err)
		}
		got.Write(data)
	}
	return got.String()
}

func closedWith(t *testing.T, conn *websocket.Conn) (websocket.StatusCode, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	for {
		_, _, err := conn.Read(ctx)
		if err == nil {
			continue
		}
		var ce websocket.CloseError
		if errors.As(err, &ce) {
			return ce.Code, ce.Reason
		}
		t.Fatalf("the connection ended without a close frame: %v", err)
	}
}

func send(t *testing.T, conn *websocket.Conn, typ websocket.MessageType, data string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := conn.Write(ctx, typ, []byte(data)); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func (tf *termFixture) auditLines() []map[string]any {
	raw, err := os.ReadFile(tf.auditPath)
	if err != nil {
		tf.t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			tf.t.Fatalf("audit line %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}
