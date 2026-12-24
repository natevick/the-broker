package daemon

import (
	"bytes"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"broker/internal/platform"
)

const approverFrameLimit = 16 << 20

func TestAnOversizedRequestIsRefusedAndLeavesNoAuditLine(t *testing.T) {
	s, _ := paneServer(t)
	big := strings.Repeat("x", 1<<20)
	for name, c := range map[string][2]string{
		"command": {"/exec", `{"command":"` + big + `"}`},
		"reason":  {"/exec", `{"command":"echo","reason":"` + big[:70<<10] + `"}`},
		"path":    {"/exec", `{"writeFile":{"path":"/` + big[:5000] + `","content":"x"}}`},
		"content": {"/exec", `{"writeFile":{"path":"/tmp/x","content":"` + strings.Repeat(big, 8) + `"}}`},
		"notify":  {"/notify", `{"text":"` + big + `"}`},
	} {
		code, body, _ := do(t, s, "POST", c[0], c[1])
		if code != 413 || !strings.Contains(body, "NOT processed.") {
			t.Errorf("%s: %d %.200s", name, code, body)
		}
	}
	if raw, _ := os.ReadFile(s.cfg.AuditPath); len(raw) != 0 {
		t.Errorf("a refused oversized request was audited with its content: %d bytes", len(raw))
	}
}

func TestAnOversizedAskIsRefused(t *testing.T) {
	s, _ := paneServer(t)
	client := serveOverUnix(t, platform.Current(), s.ServeHTTP)
	resp, err := client.Post("http://unix/ask", "application/json", strings.NewReader(`{"title":"`+strings.Repeat("x", 1<<20)+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == 403 && strings.Contains(string(raw), "could not identify the caller") {
		t.Skip("this test process has no filer identity here")
	}
	if resp.StatusCode != 413 {
		t.Errorf("%d %s", resp.StatusCode, raw)
	}
}

func TestALargePolicyWriteStillReachesThePolicyLimit(t *testing.T) {
	s, _ := paneServer(t)
	code, body, _ := do(t, s, "POST", "/exec", `{"policyWrite":{"content":"`+strings.Repeat(`\u0061`, 1<<20+1)+`"}}`)
	if code != 400 || !strings.Contains(body, "Candidate policy too large (1048577 > 1048576 bytes)") {
		t.Errorf("%d %.200s", code, body)
	}
}

func (p *paneConn) framesOf(t *testing.T, s *Server, body string) []string {
	t.Helper()
	done := execAsync(t, s, body)
	marker := `{"type":"mode.get","ref":77}`
	frames, asked := []string{}, false
	for {
		select {
		case <-done:
			p.send(t, marker)
			done, asked = nil, true
		case <-time.After(20 * time.Millisecond):
		}
		_ = p.conn.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
		if _, err := p.reader.Peek(1); err != nil {
			continue
		}
		_ = p.conn.SetReadDeadline(time.Now().Add(20 * time.Second))
		frame := p.next(t)
		if asked && strings.Contains(frame[:min(len(frame), 200)], `"type":"mode.result"`) {
			return frames
		}
		frames = append(frames, frame)
		if strings.HasPrefix(frame, `{"type":"add"`) {
			decide(t, p, frame, "deny", "\n")
		}
	}
}

func TestNoRequestMakesAFrameTheApproverCannotRead(t *testing.T) {
	s, pane := paneServer(t)
	pane.rpc(t, `{"type":"activity.subscribe","ref":1}`)
	fill := func(filler string, size int) string { return strings.Repeat(filler, size/len(filler)) }
	const huge, allowed = 7 << 20, 1<<20 - 80<<10
	for name, body := range map[string]string{
		"a null file and a huge command":         `{"writeFile":null,"command":"` + fill("x", huge) + `"}`,
		"a null file and bytes that are no text": `{"writeFile":null,"command":"` + fill("\xff", huge) + `"}`,
		"a false policy and a huge command":      `{"policyWrite":false,"command":"` + fill("x", huge) + `"}`,
		"a real file and a huge command":         `{"writeFile":{"path":"/x","content":"x"},"command":"` + fill("\x7f", huge) + `"}`,
		"a huge argument list":                   `{"command":"x","args":["` + fill(`x","`, huge) + `"]}`,
		"the largest command":                    `{"command":"` + fill("x", allowed) + `"}`,
		"the largest command of quotes":          `{"command":"` + fill(`\"`, allowed) + `"}`,
		"the largest refused command":            `{"command":"` + fill("\x7f", allowed) + `"}`,
		"the largest command of odd bytes":       `{"command":"` + fill("\xff", allowed/3) + `"}`,
		"the largest reason":                     `{"command":"x","reason":"` + fill("\x7f", maxReasonBytes) + `"}`,
		"the largest profile name":               `{"command":"x","awsProfile":"` + fill("\x7f", allowed) + `"}`,
		"the largest session name":               `{"awsLogin":"` + fill("\x7f", allowed) + `"}`,
		"the largest gcloud profile name":        `{"command":"x","gcpProfile":"` + fill("\x7f", allowed) + `"}`,
	} {
		for _, frame := range pane.framesOf(t, s, body) {
			if len(frame) >= approverFrameLimit {
				t.Errorf("%s: a frame of %d bytes makes broker-web drop its connection: %.60s", name, len(frame), frame)
			}
		}
	}
}

func TestAFullQueueFitsInOneApproverFrame(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, _ := execServer(t, map[string]string{"WRITE_ALLOW_ROOTS": root})
	content := strings.Repeat("x", 3<<20)
	codes := []int{}
	last := ""
	for _, name := range []string{"a", "b", "c"} {
		code, body, _ := do(t, s, "POST", "/exec", `{"autonomous":true,"writeFile":{"path":"`+filepath.Join(root, name)+`","content":"`+content+`"}}`)
		codes, last = append(codes, code), body
	}
	if codes[0] != 202 || codes[1] != 202 || codes[2] != 429 || !strings.Contains(last, "2 pending; together they may hold 8388608 bytes") {
		t.Fatalf("%v %s", codes, last)
	}
	items, err := s.stores.Queue.List()
	if err != nil || len(items) != 2 {
		t.Fatalf("%d items, %v", len(items), err)
	}
	if frame := encodeFrame(object("type", "queue", "items", itemsOf(items))); len(frame) >= approverFrameLimit {
		t.Errorf("queue frame of %d bytes", len(frame))
	}
}

func allocated(run func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	run()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

func TestAHugeFileInTheWayIsNotReadBeforeTheApproval(t *testing.T) {
	s, out, _ := writeServer(t)
	s.modes.Revert()
	huge := filepath.Join(out, "huge")
	if err := os.WriteFile(huge, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(huge, 64<<20); err != nil {
		t.Fatal(err)
	}
	if used := allocated(func() { postWrite(t, s, huge, "x") }); used > 8<<20 {
		t.Errorf("a refused write allocated %d bytes", used)
	}
}

func TestTheApproverIsToldWhatALargeOrUnreadableFileIsReplacedWith(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, pane := paneServer(t)
	s.cfg.WriteRoots = []string{root}
	large, closed := filepath.Join(root, "large"), filepath.Join(root, "closed")
	for _, path := range []string{large, closed} {
		if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Truncate(large, maxDiffedFile+1); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(closed, 0); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{large: `(replaces a file of 8388609 bytes, too large to compare)\n+new`}
	if os.Getuid() != 0 {
		cases[closed] = `(replaces a file the broker cannot read)\n+new`
	}
	for path, want := range cases {
		done := execAsync(t, s, `{"writeFile":{"path":"`+path+`","content":"new"}}`)
		frame := pane.next(t)
		if !strings.Contains(frame, want) || strings.Contains(frame, "new file") {
			t.Errorf("%s: %s", path, frame)
		}
		pane.send(t, `{"type":"decision","id":`+between(frame, `"requestId":`, `,`)+`,"decision":"deny"}`)
		<-done
		pane.next(t)
	}
}

func TestAWriteOntoSomethingThatIsNotARegularFileIsRefusedAtOnce(t *testing.T) {
	s, out, _ := writeServer(t)
	fifo := filepath.Join(out, "fifo")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(shortDir(t), "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if real, err := filepath.EvalSymlinks(filepath.Dir(socket)); err == nil {
		s.cfg.WriteRoots = append(s.cfg.WriteRoots, real)
	}
	for _, path := range []string{fifo, socket} {
		answer := make(chan string, 1)
		go func() {
			_, body := postWrite(t, s, path, "x")
			answer <- body
		}()
		select {
		case body := <-answer:
			if !strings.Contains(body, "not a regular file. NOT written.") {
				t.Errorf("%s: %s", path, body)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: the request hangs", path)
		}
		if info, err := os.Lstat(path); err != nil || info.Mode().IsRegular() {
			t.Errorf("%s was replaced: %v %v", path, info, err)
		}
	}
}

func TestAWritePathWithControlCharactersIsRefused(t *testing.T) {
	s, out, _ := writeServer(t)
	odd := filepath.Join(out, "a\nb")
	if err := os.Mkdir(odd, 0o755); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(out, "plain")
	if err := os.Symlink(odd, plain); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(out, "x\u202ey"), filepath.Join(plain, "f")} {
		if code, body := postWrite(t, s, path, "x"); code != 400 || !strings.Contains(body, controlCharsInPath) {
			t.Errorf("%q: %d %s", path, code, body)
		}
	}
}

func awaitPending(t *testing.T, s *Server, done <-chan string) {
	t.Helper()
	for {
		select {
		case answer := <-done:
			t.Fatalf("answered without asking: %s", answer)
		case <-time.After(time.Millisecond):
		}
		s.pane.mu.Lock()
		waiting := len(s.pane.pending) > 0
		s.pane.mu.Unlock()
		if waiting {
			return
		}
	}
}

func approveDuringLockdown(t *testing.T, s *Server, pane *paneConn, body string) string {
	t.Helper()
	done := execAsync(t, s, body)
	awaitPending(t, s, done)
	frame := pane.next(t)
	s.modes.Lockdown()
	defer s.modes.Revert()
	pane.send(t, `{"type":"decision","id":`+between(frame, `"requestId":`, `,`)+`,"decision":"approve"}`)
	answer := <-done
	pane.next(t)
	return answer
}

func TestAnApprovalGivenAfterLockdownDoesNothing(t *testing.T) {
	bin := t.TempDir()
	ran := filepath.Join(bin, "ran")
	fake := "#!/bin/sh\ncase \"$*\" in *--check*) echo '[\"/usr/bin/true\"]' ;; *) touch '" + ran + "' ;; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "sudo"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, pane := paneServer(t)
	s.cfg.WriteRoots = []string{root}
	s.cfg.SudoWrapper = filepath.Join(bin, "sudo")
	s.cfg.Base.Path = bin + ":/usr/bin:/bin"
	target := filepath.Join(root, "f")
	before, _ := os.ReadFile(s.cfg.PolicyPath)

	for name, c := range map[string][2]string{
		"write":  {`{"writeFile":{"path":"` + target + `","content":"x"}}`, "NOT written"},
		"policy": {`{"policyWrite":{"content":"default: deny\nrules: []\n"}}`, "NOT written"},
		"root":   {`{"sudo":true,"command":"true"}`, "NOT executed"},
	} {
		answer := approveDuringLockdown(t, s, pane, c[0])
		if !strings.Contains(answer, lockdownWhileWaiting+". "+c[1]) {
			t.Errorf("%s: %s", name, answer)
		}
	}
	if _, err := os.Lstat(target); err == nil {
		t.Error("the file was written during lockdown")
	}
	if after, _ := os.ReadFile(s.cfg.PolicyPath); !bytes.Equal(before, after) {
		t.Error("the policy was changed during lockdown")
	}
	if _, err := os.Lstat(ran); err == nil {
		t.Error("the root command ran during lockdown")
	}
	raw, _ := os.ReadFile(s.cfg.AuditPath)
	if got := strings.Count(string(raw), `"decision":"lockdown","decisionReason":"`+lockdownWhileWaiting+`","mode":"lockdown"`); got != 3 {
		t.Errorf("%d lockdown lines in the audit log, want 3: %s", got, raw)
	}
}

func TestALoginApprovedAfterLockdownDoesNotStart(t *testing.T) {
	bin := repoTempDir(t)
	ran := filepath.Join(bin, "ran")
	config := filepath.Join(bin, "aws-config")
	if err := os.WriteFile(filepath.Join(bin, "login"), []byte("#!/bin/sh\necho \"$*\" >> '"+ran+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("[sso-session ops]\nsso_start_url = https://example.invalid/start\nsso_region = us-east-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newGcpFixture(t, gcpTestPolicy, true, map[string]string{
		"AWS_CONFIG_FILE": config, "AWS_BIN": filepath.Join(bin, "login"), "GCP_BIN": filepath.Join(bin, "login"),
	})
	f.pane.rpc(t, `{"type":"alerts.subscribe","ref":9}`)
	for _, body := range []string{`{"awsLogin":"ops"}`, `{"gcpLogin":true}`} {
		if answer := approveDuringLockdown(t, f.s, f.pane, body); !strings.Contains(answer, lockdownWhileWaiting+". NOT started.") {
			t.Errorf("%s: %s", body, answer)
		}
	}
	if raw, err := os.ReadFile(ran); err == nil {
		t.Errorf("a login started during lockdown: %s", raw)
	}
}
