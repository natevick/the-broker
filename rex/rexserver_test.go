package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
)

var rexBinary = cmp.Or(os.Getenv("BROKER_REXLIVE_REX"), "/usr/bin/rex")

type rexServer struct {
	t    *testing.T
	dir  string
	sock string
	home string
	cmd  *exec.Cmd
	log  bytes.Buffer
}

func startRex(t *testing.T) *rexServer {
	t.Helper()
	if _, err := os.Stat(rexBinary); err != nil {
		if os.Getenv("BROKER_REXLIVE_REX") != "" {
			t.Fatalf("BROKER_REXLIVE_REX: %v", err)
		}
		t.Skip("rex is not installed")
	}
	base := os.Getenv("BROKER_REX_TEST_DIR")
	if base == "" {
		base = "/var/tmp"
	}
	dir, err := os.MkdirTemp(base, "brx")
	if err != nil {
		t.Fatal(err)
	}
	s := &rexServer{t: t, dir: dir, sock: filepath.Join(dir, "s.sock"), home: filepath.Join(dir, "home")}
	for _, d := range []string{s.home, filepath.Join(dir, "state")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	initLua := filepath.Join(dir, "init.lua")
	if err := os.WriteFile(initLua, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.cmd = exec.Command(rexBinary, "server", "run",
		"--listen", "unix://"+s.sock,
		"--state-dir", filepath.Join(dir, "state"),
		"--restore=false",
		"--config", initLua)
	s.cmd.Env = isolatedEnv(s.home)
	s.cmd.Stdout, s.cmd.Stderr = &s.log, &s.log
	s.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.stop)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(s.sock); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			c, err := Dial(ctx, s.sock)
			cancel()
			if err == nil {
				c.Close()
				return s
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("rex server did not come up: %s", s.log.String())
	return nil
}

func isolatedEnv(home string) []string {
	return []string{
		"HOME=" + home,
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"LANG=C.UTF-8",
		"USER=" + os.Getenv("USER"),
	}
}

func (s *rexServer) stop() {
	if s.cmd.Process != nil {
		_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGTERM)
		done := make(chan struct{})
		go func() { _ = s.cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
			<-done
		}
	}
	_ = os.RemoveAll(s.dir)
}

func (s *rexServer) client(t *testing.T) (*Client, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	c, err := Dial(ctx, s.sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	if err := c.attachAll(ctx); err != nil {
		t.Fatal(err)
	}
	return c, ctx
}

type createdBlock struct {
	Session string
	Window  string
	Block   string
}

func (s *rexServer) newBlock(t *testing.T, label, cwd string) createdBlock {
	t.Helper()
	return s.newBlockWithShell(t, label, cwd, "/bin/sh")
}

func (s *rexServer) newBlockWithShell(t *testing.T, label, cwd, shell string) createdBlock {
	t.Helper()
	c, ctx := s.client(t)
	var out struct {
		SessionID      string `json:"session_id"`
		InitialWindows []struct {
			WindowID string   `json:"window_id"`
			BlockIDs []string `json:"block_ids"`
		} `json:"initial_windows"`
	}
	opts := map[string]any{"shell": shell, "login": false}
	if cwd != "" {
		opts["cwd"] = cwd
	}
	err := c.Call(ctx, "session.create", map[string]any{
		"label": label,
		"initial_windows": []any{map[string]any{"layout": map[string]any{"block": map[string]any{
			"flavor": terminalFlavor, "options": opts,
		}}}},
	}, &out)
	if err != nil {
		t.Fatal(err)
	}
	return createdBlock{out.SessionID, out.InitialWindows[0].WindowID, out.InitialWindows[0].BlockIDs[0]}
}

func (s *rexServer) setEnv(t *testing.T) {
	t.Helper()
	t.Setenv("BROKER_REX_SOCKET", s.sock)
	t.Setenv("BROKER_REX_CONFIG", filepath.Join(s.dir, "none.json"))
	t.Setenv("REX_SERVER", "")
}

func runCLI(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errb bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	code = run(ctx, args, streams{stdin: bytes.NewReader(nil), stdout: &out, stderr: &errb})
	return out.String(), errb.String(), code
}

func decodeJSON(t *testing.T, raw string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(raw), v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, raw)
	}
}

func (s *rexServer) writeConfig(t *testing.T, cfg map[string]any) {
	t.Helper()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.dir, "config.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BROKER_REX_CONFIG", path)
}

type performRequest struct {
	Action    string
	SessionID string
	WindowID  string
	BlockID   string
}

type fakeApp struct {
	mu       sync.Mutex
	requests []performRequest
	refuse   bool
}

func (a *fakeApp) performed() []performRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]performRequest(nil), a.requests...)
}

func (s *rexServer) startFakeApp(t *testing.T, refuse bool, sessions ...string) *fakeApp {
	t.Helper()
	return s.startFakeAppOn(t, "macos", refuse, sessions...)
}

func (s *rexServer) startFakeAppOn(t *testing.T, platform string, refuse bool, sessions ...string) *fakeApp {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ws, err := dialSocket(ctx, s.sock, "/api/control", controlProto)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); ws.CloseNow() })
	hello := `{"type":"hello","api_revision":16,"api_min_revision":16,"client":{"kind":"app","platform":"` + platform + `","name":"FakeApp","version":"0"}}`
	if err := ws.Write(ctx, websocket.MessageText, []byte(hello)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ws.Read(ctx); err != nil {
		t.Fatal(err)
	}
	app := &fakeApp{refuse: refuse}
	var id atomic.Int64
	send := func(method string, payload any) {
		body, _ := json.Marshal(map[string]any{"type": "request", "id": strconv.FormatInt(id.Add(1), 10), "method": method, "payload": payload})
		_ = ws.Write(ctx, websocket.MessageText, body)
	}
	send("session.attach_all", map[string]string{"event_scope": "session"})
	for _, session := range sessions {
		send("session.attach", map[string]string{"session_id": session})
	}
	go func() {
		for {
			_, raw, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var m struct {
				Type    string `json:"type"`
				Payload struct {
					Type    string `json:"type"`
					Payload struct {
						CallID    string `json:"call_id"`
						Action    string `json:"action"`
						SessionID string `json:"session_id"`
						BlockID   string `json:"block_id"`
						Args      struct {
							SessionID string `json:"session_id"`
							WindowID  string `json:"window_id"`
						} `json:"args"`
					} `json:"payload"`
				} `json:"payload"`
			}
			if json.Unmarshal(raw, &m) != nil || m.Payload.Type != "client_perform_requested" {
				continue
			}
			p := m.Payload.Payload
			app.mu.Lock()
			app.requests = append(app.requests, performRequest{Action: p.Action, SessionID: p.Args.SessionID, WindowID: p.Args.WindowID, BlockID: p.BlockID})
			app.mu.Unlock()
			if app.refuse {
				send("client.reply", map[string]any{"call_id": p.CallID, "error": map[string]string{"code": "refused", "message": "Remote Control is off"}})
			} else {
				send("client.reply", map[string]any{"call_id": p.CallID, "result": nil})
			}
		}
	}()
	waitFor(t, 5*time.Second, "the fake app to register", func() bool {
		c, cctx := s.client(t)
		var out struct {
			Clients []struct {
				Info struct {
					Name string `json:"name"`
				} `json:"info"`
			} `json:"clients"`
		}
		if c.Call(cctx, "client.list", nil, &out) != nil {
			return false
		}
		for _, cl := range out.Clients {
			if cl.Info.Name == "FakeApp" {
				return true
			}
		}
		return false
	})
	return app
}
