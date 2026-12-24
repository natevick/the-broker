package daemon

import (
	"bufio"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"broker/internal/approval"
	"broker/internal/session"
)

type paneConn struct {
	conn   net.Conn
	reader *bufio.Reader
}

func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "pn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func paneServer(t *testing.T) (*Server, *paneConn) {
	t.Helper()
	dir := shortDir(t)
	s, _ := execServer(t, map[string]string{
		"APPROVE_SOCKET": filepath.Join(dir, "approve.sock"),
		"BROKER_SOCKET":  filepath.Join(dir, "exec.sock"),
		"AUDIT_PATH":     filepath.Join(dir, "audit.jsonl"),
		"QUEUE_PATH":     filepath.Join(dir, "queue.jsonl"),
		"GRANTS_PATH":    filepath.Join(dir, "grants.json"),
	})
	s.pane.start()
	conn, err := net.Dial("unix", filepath.Join(dir, "approve.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	awaitPaneClient(t, s)
	return s, &paneConn{conn: conn, reader: bufio.NewReader(conn)}
}

func awaitPaneClient(t *testing.T, s *Server) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !s.pane.connected() {
		if time.Now().After(deadline) {
			t.Fatal("the approval client was never registered")
		}
		time.Sleep(time.Millisecond)
	}
}

func (p *paneConn) send(t *testing.T, line string) {
	t.Helper()
	if _, err := p.conn.Write([]byte(line + "\n")); err != nil {
		t.Fatal(err)
	}
}

func (p *paneConn) next(t *testing.T) string {
	t.Helper()
	_ = p.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, err := p.reader.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(line, "\n")
}

func (p *paneConn) rpc(t *testing.T, line string) string {
	t.Helper()
	p.send(t, line)
	return p.next(t)
}

func execAsync(t *testing.T, s *Server, body string) <-chan string {
	out := make(chan string, 1)
	go func() {
		_, text, _ := do(t, s, "POST", "/exec", body)
		out <- text
	}()
	return out
}

func TestAnExecApprovalFrameHasTheKeysInTheOrderTypeScriptSends(t *testing.T) {
	s, pane := paneServer(t)
	done := execAsync(t, s, `{"command":"echo","args":["hi"],"reason":"why"}`)
	frame := pane.next(t)
	want := `{"type":"add","requestId":`
	if !strings.HasPrefix(frame, want) {
		t.Fatalf("got %s", frame)
	}
	order := []string{`"action":"echo hi"`, `"argv":["echo","hi"]`, `"reason":"why"`, `"session":{"status":"unverified"}`, `"expiresAt":`, `"timeoutMs":`}
	at := 0
	for _, key := range order {
		i := strings.Index(frame[at:], key)
		if i < 0 {
			t.Fatalf("%s missing or out of order in %s", key, frame)
		}
		at += i
	}
	pane.send(t, `{"type":"decision","id":`+between(frame, `"requestId":`, `,`)+`,"decision":"deny"}`)
	if got := <-done; !strings.Contains(got, "Denied") {
		t.Errorf("the denial did not reach the caller: %s", got)
	}
}

func TestACreateFromPendingGrantOverThePaneNeedsAVerifiedSessionOrAnExplicitScope(t *testing.T) {
	s, pane := paneServer(t)
	done := execAsync(t, s, `{"command":"echo","args":["x"]}`)
	frame := pane.next(t)
	id := between(frame, `"requestId":`, `,`)
	refused := pane.rpc(t, `{"type":"grant.create","requestId":`+id+`,"ref":1}`)
	if !strings.Contains(refused, `"ok":false`) || !strings.Contains(refused, `requesting session is unverified; choose all sessions explicitly`) {
		t.Errorf("got %s", refused)
	}
	all := pane.rpc(t, `{"type":"grant.create","requestId":`+id+`,"scope":"all","ref":2}`)
	if !strings.Contains(all, `"ok":true`) || !strings.Contains(all, `"session":"*"`) {
		t.Errorf("got %s", all)
	}
	pane.send(t, `{"type":"decision","id":`+id+`,"decision":"deny"}`)
	<-done
}

func TestAMalformedPaneLineGetsAnErrorFrameAndNullDoesNotCrashTheServer(t *testing.T) {
	_, pane := paneServer(t)
	if got := pane.rpc(t, `null`); got != `{"ok":false,"error":"Cannot read properties of null (reading 'type')"}` {
		t.Errorf("got %s", got)
	}
	if got := pane.rpc(t, `{"type":"mode.get","ref":3}`); !strings.Contains(got, `"mode":"normal"`) {
		t.Errorf("the pane did not survive: %s", got)
	}
}

func between(text, from, to string) string {
	i := strings.Index(text, from) + len(from)
	j := strings.Index(text[i:], to)
	return text[i : i+j]
}

func TestAVerifiedPendingRequestIsPinnedByTheGrantTheWireFrameCarriesOnlyTheLabel(t *testing.T) {
	s, pane := paneServer(t)
	label := &session.Label{ID: "abcd1234", Status: session.Verified, HerdrPane: "w1:p1", Identity: &session.Identity{Pid: 8, Starttime: 50, BootID: "0a1b2c3d-1111-4222-8333-444455556666"}}
	s.pane.requestApproval(approvalReq{
		Request: approval.Request{RequestID: 7, Action: "echo hi", Argv: []string{"echo", "hi"}, Grantable: true, Session: label},
		order:   orderExec,
	}, 60000)
	frame := pane.next(t)
	for _, key := range []string{`"session":{"status":"verified","id":"abcd1234","herdrPane":"w1:p1"}`} {
		if !strings.Contains(frame, key) {
			t.Errorf("%s missing from %s", key, frame)
		}
	}
	if strings.Contains(frame, `"pid"`) || strings.Contains(frame, `"starttime"`) || strings.Contains(frame, "0a1b2c3d-1111-4222-8333-444455556666") {
		t.Errorf("the frame leaks the identity: %s", frame)
	}
	made := pane.rpc(t, `{"type":"grant.create","requestId":7,"ref":1}`)
	for _, want := range []string{`"ok":true`, `"pid":8`, `"starttime":50`, `"bootId":"0a1b2c3d-1111-4222-8333-444455556666"`, `"label":"abcd1234"`} {
		if !strings.Contains(made, want) {
			t.Errorf("%s missing from %s", want, made)
		}
	}
}
