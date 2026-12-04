//go:build rexlive

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var sessionByBlock = map[string]string{}

func (r *rexLive) addMachine(name, ssh, bin string) {
	r.t.Helper()
	var cfg map[string]any
	raw, err := os.ReadFile(r.config)
	if err != nil || json.Unmarshal(raw, &cfg) != nil {
		r.t.Fatalf("config: %v", err)
	}
	cfg["machines"] = map[string]any{name: map[string]string{"ssh": ssh, "bin": bin}}
	raw, _ = json.Marshal(cfg)
	if err := os.WriteFile(r.config, raw, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rexLive) runHelper(block, mode, dir string) {
	r.t.Helper()
	exe, err := os.Executable()
	if err != nil {
		r.t.Fatal(err)
	}
	named := filepath.Join(dir, "broker-approve")
	if err := os.Symlink(exe, named); err != nil {
		r.t.Fatal(err)
	}
	line := []string{"env", helperEnv + "=" + mode, helperDirEnv + "=" + dir, "TMPDIR=" + dir, "BROKER_REX_BIN=" + r.adapter,
		"BROKER_REX_SOCKET=" + r.sock, "XDG_RUNTIME_DIR=" + r.quiet, "BROKER_REX_CONFIG=" + r.config, named}
	r.send(block, strings.Join(line, " ")+"\r")
}

func (r *rexLive) adapterRun(args ...string) (string, string, error) {
	r.t.Helper()
	r.assertIsolatedEnv(r.env())
	cmd := exec.Command(r.adapter, args...)
	cmd.Env = append([]string{"HOME=" + r.home, "PATH=/usr/bin:/bin"}, r.env()...)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func (r *rexLive) mustAdapter(args ...string) string {
	r.t.Helper()
	out, stderr, err := r.adapterRun(args...)
	if err != nil {
		r.t.Fatalf("broker-rex %v: %v\n%s", args, err, stderr)
	}
	return out
}

func (r *rexLive) useAdapterEnv(t *testing.T) {
	t.Helper()
	r.assertIsolatedEnv(r.env())
	for _, kv := range r.env() {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	t.Setenv("BROKER_REX_BIN", r.adapter)
}

func (r *rexLive) newShell(label, cwd string) string {
	r.t.Helper()
	var wrap struct {
		Result struct {
			RootPane struct {
				PaneID      string `json:"pane_id"`
				WorkspaceID string `json:"workspace_id"`
			} `json:"root_pane"`
		} `json:"result"`
	}
	out := r.mustAdapter("workspace", "create", "--cwd", cwd, "--label", label, "--no-focus")
	if json.Unmarshal([]byte(out), &wrap) != nil || wrap.Result.RootPane.PaneID == "" {
		r.t.Fatalf("workspace create named no pane: %s", out)
	}
	sessionByBlock[wrap.Result.RootPane.PaneID] = wrap.Result.RootPane.WorkspaceID
	return wrap.Result.RootPane.PaneID
}

func (r *rexLive) newAgent(label, cwd string) string {
	r.t.Helper()
	pane := r.newShell(label, cwd)
	r.mustAdapter("agent", "start", "agent-"+label, "--kind", "claude", "--pane", pane, "--timeout", "20000")
	return pane
}
