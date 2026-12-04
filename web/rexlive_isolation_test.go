//go:build rexlive

package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

var rexCLI = cmp.Or(os.Getenv("BROKER_REXLIVE_REX"), "/usr/bin/rex")

type rexLive struct {
	t       *testing.T
	dir     string
	sock    string
	home    string
	quiet   string
	config  string
	tools   string
	adapter string
	agent   string
	cmd     *exec.Cmd
	log     bytes.Buffer
}

func startRexLive(t *testing.T) *rexLive {
	t.Helper()
	if _, err := os.Stat(rexCLI); err != nil {
		if os.Getenv("BROKER_REXLIVE_REX") != "" {
			t.Fatalf("BROKER_REXLIVE_REX: %v", err)
		}
		t.Skip("rex is not installed")
	}
	dir, err := os.MkdirTemp("/var/tmp", "brl")
	if err != nil {
		t.Fatal(err)
	}
	r := &rexLive{t: t, dir: dir, sock: filepath.Join(dir, "s.sock"), home: filepath.Join(dir, "home"), quiet: filepath.Join(dir, "xdg"), config: filepath.Join(dir, "broker-rex.json"), tools: filepath.Join(dir, "bin")}
	t.Cleanup(r.stop)
	for _, d := range []string{r.home, r.quiet, r.tools, filepath.Join(dir, "state")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	initLua := filepath.Join(dir, "init.lua")
	if err := os.WriteFile(initLua, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.cmd = exec.Command(rexCLI, "server", "run", "--listen", "unix://"+r.sock, "--state-dir", filepath.Join(dir, "state"), "--restore=false", "--config", initLua)
	r.cmd.Env = []string{"HOME=" + r.home, "PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8", "USER=" + os.Getenv("USER")}
	r.cmd.Stdout, r.cmd.Stderr = &r.log, &r.log
	r.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := r.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := r.rexOut("server", "status", "--json"); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	r.proveIsolated()
	r.adapter = r.buildAdapter()
	r.agent = filepath.Join(r.tools, "claude")
	r.build(r.agent, "test/fixtures/fakeagent/main.go")
	if err := os.Symlink(r.agent, filepath.Join(r.tools, "codex")); err != nil {
		t.Fatal(err)
	}
	r.setAgent("ready")
	return r
}

func (r *rexLive) build(out string, args ...string) {
	r.t.Helper()
	root, err := filepath.Abs("..")
	if err != nil {
		r.t.Fatal(err)
	}
	cmd := exec.Command("go", append([]string{"build", "-o", out}, args...)...)
	cmd.Dir = root
	if args[len(args)-1] == "." {
		cmd.Dir = filepath.Join(root, "rex")
	}
	if raw, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("go build %v: %v\n%s", args, err, raw)
	}
}

func (r *rexLive) buildAdapter() string {
	r.t.Helper()
	out := filepath.Join(r.tools, "broker-rex")
	if prebuilt := os.Getenv("BROKER_REXLIVE_ADAPTER"); prebuilt != "" {
		raw, err := os.ReadFile(prebuilt)
		if err != nil {
			r.t.Fatal(err)
		}
		if err := os.WriteFile(out, raw, 0o755); err != nil {
			r.t.Fatal(err)
		}
	} else {
		r.build(out, ".")
	}
	if err := os.Chmod(out, 0o755); err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *rexLive) liveSocket() string {
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return filepath.Join(dir, "rex", "server.sock")
	}
	return fmt.Sprintf("/run/user/%d/rex/server.sock", os.Getuid())
}

func instanceID(raw string) string {
	var st struct {
		InstanceID string `json:"instance_id"`
	}
	_ = json.Unmarshal([]byte(raw), &st)
	return st.InstanceID
}

func (r *rexLive) proveIsolated() {
	r.t.Helper()
	own, err := r.rexOut("server", "status", "--json")
	if err != nil || instanceID(own) == "" {
		r.t.Fatalf("the isolated rex server did not come up: %v\n%s", err, r.log.String())
	}
	if filepath.Clean(r.sock) == filepath.Clean(r.liveSocket()) {
		r.t.Fatalf("the isolated socket %s is the live socket", r.sock)
	}
	live := exec.Command(rexCLI, "--autostart=false", "server", "status", "--json")
	if raw, err := live.Output(); err == nil && instanceID(string(raw)) == instanceID(own) {
		r.t.Fatalf("the isolated server has the live server's instance id %s", instanceID(own))
	}
	listing, err := r.rexOut("ls", "--json")
	var sessions struct {
		Sessions []json.RawMessage `json:"sessions"`
	}
	if err != nil || json.Unmarshal([]byte(listing), &sessions) != nil || len(sessions.Sessions) != 0 {
		r.t.Fatalf("the isolated server is not empty: %v %s", err, listing)
	}
}

func (r *rexLive) env() []string {
	return []string{"BROKER_REX_SOCKET=" + r.sock, "REX_SERVER=unix://" + r.sock, "XDG_RUNTIME_DIR=" + r.quiet, "BROKER_REX_CONFIG=" + r.config}
}

func effectiveEnv(env []string) map[string]string {
	out := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		out[k] = v
	}
	return out
}

func (r *rexLive) assertIsolatedEnv(env []string) {
	r.t.Helper()
	got := effectiveEnv(env)
	if got["BROKER_REX_SOCKET"] != r.sock {
		r.t.Fatalf("the adapter would resolve %q, not the isolated socket", got["BROKER_REX_SOCKET"])
	}
	if got["XDG_RUNTIME_DIR"] != r.quiet {
		r.t.Fatalf("XDG_RUNTIME_DIR %q can fall back to a live socket", got["XDG_RUNTIME_DIR"])
	}
	if v, ok := got["REX_SERVER"]; ok && v != "unix://"+r.sock {
		r.t.Fatalf("REX_SERVER %q points away from the isolated server", v)
	}
	if got["BROKER_REX_CONFIG"] != r.config {
		r.t.Fatalf("BROKER_REX_CONFIG %q is not the test config", got["BROKER_REX_CONFIG"])
	}
}

func (r *rexLive) rexOut(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, rexCLI, append([]string{"--autostart=false", "-S", "unix://" + r.sock}, args...)...)
	cmd.Env = []string{"HOME=" + r.home, "PATH=/usr/bin:/bin", "LANG=C.UTF-8"}
	raw, err := cmd.CombinedOutput()
	return string(raw), err
}

func (r *rexLive) mustRex(args ...string) string {
	r.t.Helper()
	out, err := r.rexOut(args...)
	if err != nil {
		r.t.Fatalf("rex %v: %v\n%s", args, err, out)
	}
	return out
}

func (r *rexLive) sessionCount() int {
	r.t.Helper()
	var listing struct {
		Sessions []json.RawMessage `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(r.mustRex("ls", "--json")), &listing); err != nil {
		r.t.Fatal(err)
	}
	return len(listing.Sessions)
}

func (r *rexLive) send(block, text string) {
	r.t.Helper()
	r.mustRex("send", "-b", block, text)
}

func (r *rexLive) capture(block string) string {
	r.t.Helper()
	return r.mustRex("capture", "-b", block)
}

func (r *rexLive) setAgent(mode string, extra ...string) {
	r.t.Helper()
	parts := append([]string{"REXFAKE_MODE=" + mode, "REXFAKE_LOG=" + r.agentLog()}, extra...)
	command := func(kind string) string { return strings.Join(append(parts, filepath.Join(r.tools, kind)), " ") }
	cfg := map[string]any{"shell": "/bin/sh", "agent_commands": map[string]string{"claude": command("claude"), "codex": command("codex")}}
	raw, err := json.Marshal(cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(r.config, raw, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rexLive) agentLog() string { return filepath.Join(r.dir, "submitted.log") }

func (r *rexLive) submitted() []string {
	raw, _ := os.ReadFile(r.agentLog())
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if dec, err := base64.StdEncoding.DecodeString(line); err == nil && line != "" {
			out = append(out, string(dec))
		}
	}
	return out
}

func waitRex(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (r *rexLive) stop() {
	if r.cmd != nil && r.cmd.Process != nil {
		stop := exec.Command(rexCLI, "--autostart=false", "-S", "unix://"+r.sock, "server", "stop")
		stop.Env = []string{"HOME=" + r.home, "PATH=/usr/bin:/bin"}
		_ = stop.Run()
		done := make(chan struct{})
		go func() { _ = r.cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = syscall.Kill(-r.cmd.Process.Pid, syscall.SIGKILL)
			<-done
		}
	}
	_ = os.RemoveAll(r.dir)
}

func (r *rexLive) blockOwner(block string) string {
	r.t.Helper()
	var listing struct {
		Blocks []struct {
			ID    string `json:"block_id"`
			Owner string `json:"owner"`
		} `json:"blocks"`
	}
	if err := json.Unmarshal([]byte(r.mustRex("block", "ls", "--json")), &listing); err != nil {
		r.t.Fatal(err)
	}
	for _, b := range listing.Blocks {
		if b.ID == block {
			return b.Owner
		}
	}
	r.t.Fatalf("no block %s", block)
	return ""
}
