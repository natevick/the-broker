package daemon

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"broker/internal/platform"
	"broker/internal/session"
)

type scriptedListener struct {
	net.Listener
	errs  []error
	conns chan net.Conn
}

func (l *scriptedListener) Accept() (net.Conn, error) {
	if len(l.errs) > 0 {
		err := l.errs[0]
		l.errs = l.errs[1:]
		return nil, err
	}
	conn, ok := <-l.conns
	if !ok {
		return nil, net.ErrClosed
	}
	return conn, nil
}

func TestTheApprovalListenerSurvivesAFailedAccept(t *testing.T) {
	ours, theirs := net.Pipe()
	defer theirs.Close()
	ln := &scriptedListener{errs: []error{syscall.EMFILE, syscall.ECONNABORTED}, conns: make(chan net.Conn, 1)}
	ln.conns <- ours
	served, ended := make(chan net.Conn, 1), make(chan struct{})
	log := &bytes.Buffer{}
	go func() {
		acceptAll(ln, log, func(c net.Conn) { served <- c })
		close(ended)
	}()
	select {
	case got := <-served:
		if got != ours {
			t.Error("another connection was served")
		}
	case <-ended:
		t.Fatal("the listener ended on a passing error")
	case <-time.After(10 * time.Second):
		t.Fatal("the connection after the errors was never served")
	}
	close(ln.conns)
	<-ended
	if got := strings.Count(log.String(), "accept failed"); got != 2 {
		t.Errorf("%d lines in the log, want 2: %s", got, log)
	}
}

func TestTheExecServerHasTheTimeoutsNodeHas(t *testing.T) {
	srv := execHTTPServer(http.NotFoundHandler(), nodeTimeouts)
	if srv.ReadHeaderTimeout != time.Minute || srv.IdleTimeout != 5*time.Second || srv.WriteTimeout != 0 || srv.ReadTimeout != 0 {
		t.Errorf("header %v idle %v write %v read %v", srv.ReadHeaderTimeout, srv.IdleTimeout, srv.WriteTimeout, srv.ReadTimeout)
	}
}

func TestAnIdentityIsJudgedByWhenItsConnectionWasAccepted(t *testing.T) {
	for _, c := range []struct {
		acceptedAt float64
		status     string
	}{{30, "verified"}, {15, "unverified"}} {
		s, _ := execServer(t, map[string]string{"AUDIT_PATH": filepath.Join(t.TempDir(), "audit.jsonl")})
		s.sessions = trackerOver(os.Getpid())
		peer := platform.Peer{PID: os.Getpid(), UID: uint32(os.Getuid())}
		client := serveOverUnix(t, fakeSystem{peer: peer, arrival: session.FixedTicks(c.acceptedAt)}, s.ServeHTTP)
		resp, err := client.Post("http://unix/exec", "application/json", strings.NewReader(`{"command":"echo"}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		raw, _ := os.ReadFile(s.cfg.AuditPath)
		if !strings.Contains(string(raw), `"status":"`+c.status+`"`) {
			t.Errorf("a peer process started at 20, connection accepted at %v: want %s in %s", c.acceptedAt, c.status, raw)
		}
	}
}

func serveExecSocket(t *testing.T, handler http.Handler, limit timeouts) string {
	t.Helper()
	path := filepath.Join(shortDir(t), "e")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := execHTTPServer(handler, limit)
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return path
}

func TestARequestWhoseBodyNeverArrivesIsAnsweredAndClosed(t *testing.T) {
	path := serveExecSocket(t, newServer(t), timeouts{header: time.Minute, body: 400 * time.Millisecond, idle: 200 * time.Millisecond})
	for _, c := range []struct {
		request string
		status  int
		waits   bool
	}{
		{"POST /exec", 408, true}, {"POST /notify", 408, true}, {"POST /nope", 404, false}, {"POST /grants", 403, false}, {"GET /status", 200, false},
	} {
		conn, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
		started := time.Now()
		_, _ = io.WriteString(conn, c.request+" HTTP/1.1\r\nHost: x\r\nContent-Length: 5\r\n\r\n")
		reader := bufio.NewReader(conn)
		resp, err := http.ReadResponse(reader, nil)
		if err != nil || resp.StatusCode != c.status {
			t.Errorf("%s: %v %v, want %d", c.request, resp, err, c.status)
			conn.Close()
			continue
		}
		if waited := time.Since(started) >= 400*time.Millisecond; waited != c.waits {
			t.Errorf("%s: answered after %v", c.request, time.Since(started))
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		if _, err := reader.ReadByte(); err != io.EOF {
			t.Errorf("%s: the connection stays open: %v", c.request, err)
		}
		conn.Close()
	}
}

func TestTheBodyLimitEndsWithTheBody(t *testing.T) {
	limit := timeouts{header: time.Minute, body: 200 * time.Millisecond, idle: time.Minute}
	path := serveExecSocket(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, err := readBody(w, req, maxBody)
		time.Sleep(3 * limit.body)
		if err != nil || string(raw) != "hello" || req.Context().Err() != nil {
			t.Errorf("a slow answer was cut off: %q %v %v", raw, err, req.Context().Err())
		}
		_, _ = io.WriteString(w, "ok")
	}), limit)
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	reader := bufio.NewReader(conn)
	for i := range 2 {
		_, _ = io.WriteString(conn, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 5\r\n\r\nhello")
		resp, err := http.ReadResponse(reader, nil)
		if err != nil {
			t.Fatalf("request %d on one connection: %v", i, err)
		}
		if raw, _ := io.ReadAll(resp.Body); string(raw) != "ok" {
			t.Errorf("request %d: %q", i, raw)
		}
	}
}
