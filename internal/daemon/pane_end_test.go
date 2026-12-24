package daemon

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"broker/internal/hostexec"
	"broker/internal/jscompat"
)

func approvalServer(t *testing.T, timeoutMs string) (*Server, *paneConn, string) {
	t.Helper()
	dir := shortDir(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, _ := execServer(t, map[string]string{
		"APPROVE_SOCKET": filepath.Join(dir, "approve.sock"), "BROKER_SOCKET": filepath.Join(dir, "exec.sock"),
		"AUDIT_PATH": filepath.Join(dir, "audit.jsonl"), "QUEUE_PATH": filepath.Join(dir, "queue.jsonl"), "GRANTS_PATH": filepath.Join(dir, "grants.json"),
		"APPROVAL_TIMEOUT_MS": timeoutMs, "WRITE_ALLOW_ROOTS": root,
	})
	s.cfg.PinnedCwd = filepath.Join(repoTempDir(t), "cwd")
	s.host = hostexec.New(s.cfg, s.ops, s.cfg.PinnedCwd)
	if err := os.MkdirAll(s.cfg.PinnedCwd, 0o755); err != nil {
		t.Fatal(err)
	}
	s.pane.start()
	return s, dialPane(t, s), root
}

func dialPane(t *testing.T, s *Server) *paneConn {
	t.Helper()
	conn, err := net.Dial("unix", s.pane.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	awaitPaneClient(t, s)
	return &paneConn{conn: conn, reader: bufio.NewReader(conn)}
}

func decide(t *testing.T, pane *paneConn, frame, decision, end string) {
	t.Helper()
	line := `{"type":"decision","id":` + between(frame, `"requestId":`, `,`) + `,"decision":"` + decision + `"}` + end
	if _, err := io.WriteString(pane.conn, line); err != nil {
		t.Fatal(err)
	}
}

func fakeSudo(t *testing.T, s *Server) func(argv string) bool {
	t.Helper()
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	fake := "#!/bin/sh\ncase \"$*\" in *--check*) echo '[\"/usr/bin/true\"]' ;; *) echo \"$*\" >> '" + calls + "' ;; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "sudo"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	s.cfg.SudoWrapper = filepath.Join(bin, "wrapper")
	if err := os.WriteFile(s.cfg.SudoWrapper, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	s.cfg.Base.Path = bin + ":/usr/bin:/bin"
	return func(argv string) bool {
		raw, _ := os.ReadFile(calls)
		return strings.Contains(string(raw), argv+"\n")
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestAnUnansweredApprovalIsARefusalThatSaysNotToRetry(t *testing.T) {
	s, pane, root := approvalServer(t, "300")
	ran := fakeSudo(t, s)
	written := filepath.Join(root, "write")
	before, _ := os.ReadFile(s.cfg.PolicyPath)
	for _, c := range []struct{ name, body, answer string }{
		{"command", `{"command":"touch","args":["marker"]}`, approvalTimedOut},
		{"write", `{"writeFile":{"path":"` + written + `","content":"x"}}`, approvalTimedOut},
		{"root", `{"sudo":true,"command":"true"}`, approvalTimedOut},
		{"policy", `{"policyWrite":{"content":"default: deny\nrules: []\n"}}`, "Policy approval timed out — the operator did not approve. Do NOT retry"},
	} {
		code, body, _ := do(t, s, "POST", "/exec", c.body)
		if code != 403 || !strings.Contains(body, c.answer) || !strings.Contains(body, "Do NOT retry") {
			t.Errorf("%s: %d %s", c.name, code, body)
		}
		if add, remove := pane.next(t), pane.next(t); !strings.Contains(add, `"type":"add"`) || !strings.Contains(add, `"timeoutMs":300`) || !strings.Contains(remove, `"by":"timeout"`) {
			t.Errorf("%s: the approver saw %s %s", c.name, add, remove)
		}
	}
	if after, _ := os.ReadFile(s.cfg.PolicyPath); !bytes.Equal(before, after) {
		t.Error("the policy changed without an answer")
	}
	if ran("touch marker") || ran("/usr/bin/true") || exists(written) {
		t.Error("something ran or was written without an answer")
	}
	raw, _ := os.ReadFile(s.cfg.AuditPath)
	if got := strings.Count(string(raw), `"decision":"timeout","decisionReason":"`+timeoutReason+`"`); got != 4 {
		t.Errorf("%d timeout lines in the audit log, want 4: %s", got, raw)
	}
}

func TestTheSameRequestsRunWhenTheyAreApproved(t *testing.T) {
	s, pane, _ := approvalServer(t, "20000")
	ran := fakeSudo(t, s)
	for effect, body := range map[string]string{
		"touch marker":  `{"command":"touch","args":["marker"]}`,
		"/usr/bin/true": `{"sudo":true,"command":"true"}`,
	} {
		done := execAsync(t, s, body)
		decide(t, pane, pane.next(t), "approve", "\n")
		if answer := <-done; !ran(effect) {
			t.Errorf("approved, and it did not run: %s %s", body, answer)
		}
		pane.next(t)
	}
}

func TestADecisionCutOffBeforeItsNewlineIsNotADecision(t *testing.T) {
	s, pane, _ := approvalServer(t, "1500")
	ran := fakeSudo(t, s)
	done := execAsync(t, s, `{"command":"touch","args":["marker"]}`)
	decide(t, pane, pane.next(t), "approve", "")
	_ = pane.conn.Close()
	if answer := <-done; !strings.Contains(answer, approvalTimedOut) || ran("touch marker") {
		t.Errorf("an unfinished line approved the command: %s", answer)
	}
}

func TestAClientThatStopsWritingStillGetsItsAnswers(t *testing.T) {
	s, _, _ := approvalServer(t, "1000")
	for i := range 30 {
		pane := dialPane(t, s)
		if _, err := io.WriteString(pane.conn, `{"type":"mode.get","ref":1}`+"\n"); err != nil {
			t.Fatal(err)
		}
		if err := pane.conn.(*net.UnixConn).CloseWrite(); err != nil {
			t.Fatal(err)
		}
		_ = pane.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		raw, err := io.ReadAll(pane.reader)
		if err != nil || !strings.Contains(string(raw), `"type":"mode.result"`) {
			t.Fatalf("connection %d: %q %v", i, raw, err)
		}
	}
}

func TestRepeatAsksIsAnsweredOnTheApprovalSocket(t *testing.T) {
	s, pane, _ := approvalServer(t, "20000")
	fakeSudo(t, s)
	for range 2 {
		done := execAsync(t, s, `{"command":"touch","args":["marker"]}`)
		decide(t, pane, pane.next(t), "approve", "\n")
		<-done
		pane.next(t)
	}
	served := pane.rpc(t, `{"type":"repeat-asks","days":3,"ref":4}`)
	if !strings.Contains(served, `"type":"repeat-asks.result","ref":4,"ok":true,"days":3`) || strings.Count(served, `"latestCommand"`) != 1 || !strings.Contains(served, `"argvCount":2`) {
		t.Errorf("O1: %s", served)
	}
	s.pane.svc.repeatAsks = func(any) (*jscompat.Object, error) { return nil, errors.New("disk gone") }
	if got := pane.rpc(t, `{"type":"repeat-asks","ref":5}`); !strings.Contains(got, `"ref":5,"ok":false,"error":"disk gone"`) {
		t.Errorf("O2: %s", got)
	}
	s.pane.svc.repeatAsks = nil
	if got := pane.rpc(t, `{"type":"repeat-asks","ref":6}`); !strings.Contains(got, `"ref":6,"ok":false`) {
		t.Errorf("O3: %s", got)
	}
}

func TestTheExecServerAnswersOddRequestsAsNodeDoes(t *testing.T) {
	s := newServer(t)
	path := filepath.Join(shortDir(t), "e")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := execHTTPServer(s, nodeTimeouts)
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	for request, want := range map[string]int{
		"OPTIONS * HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n":                                               404,
		"GET /status HTTP/1.1\r\nHost: x\r\nConnection: close\r\nX-A: " + strings.Repeat("a", 20<<10) + "\r\n\r\n": 431,
		"GET /status HTTP/1.1\r\nHost: x\r\nConnection: close\r\nX-A: " + strings.Repeat("a", 15<<10) + "\r\n\r\n": 200,
	} {
		conn, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(conn, request)
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil || resp.StatusCode != want {
			t.Errorf("%.30q: %v %v, want %d", request, resp, err, want)
		}
		conn.Close()
	}
}
