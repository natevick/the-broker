package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"broker/internal/config"
)

func loadConfig(t *testing.T, env map[string]string) *config.Config {
	t.Helper()
	env["BROKER_SITE_CONFIG"] = "/nonexistent/site.json"
	cfg, err := config.Load(func(k string) (string, bool) { v, ok := env[k]; return v, ok }, "/", "/")
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func realTemp(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func TestPinnedCwdOutsideTheBrokerDirectoryIsAccepted(t *testing.T) {
	root := realTemp(t)
	cfg := loadConfig(t, map[string]string{"BROKER_SOCKET": filepath.Join(root, "run", "exec.sock"), "POLICY_PATH": filepath.Join(root, "broker", "policy.yaml")})
	if err := os.MkdirAll(cfg.SocketDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := pinnedCwdFatal(cfg); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestPinnedCwdInsideTheBrokerDirectoryIsFatal(t *testing.T) {
	root := realTemp(t)
	cfg := loadConfig(t, map[string]string{"BROKER_SOCKET": filepath.Join(root, "run", "exec.sock"), "POLICY_PATH": filepath.Join(root, "policy.yaml")})
	if err := os.MkdirAll(cfg.SocketDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pinned := filepath.Join(root, "run", "empty-cwd")
	want := "[cwd] FATAL: the pinned cwd " + pinned + " (resolves to " + pinned + ", derived from BROKER_SOCKET's directory) is inside the broker's guarded tree (" + root + ", the directory of POLICY_PATH), so the boundary guard would refuse every command. Set BROKER_SOCKET to a directory outside it, e.g. BROKER_SOCKET=/run/the-broker/exec.sock."
	if got := pinnedCwdFatal(cfg); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestASocketDirectorySymlinkedIntoTheBrokerDirectoryIsFatal(t *testing.T) {
	root := realTemp(t)
	broker := filepath.Join(root, "linked")
	if err := os.MkdirAll(filepath.Join(broker, "run"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(broker, "run"), filepath.Join(root, "runtime")); err != nil {
		t.Fatal(err)
	}
	cfg := loadConfig(t, map[string]string{"BROKER_SOCKET": filepath.Join(root, "runtime", "exec.sock"), "POLICY_PATH": filepath.Join(broker, "policy.yaml")})
	got := pinnedCwdFatal(cfg)
	if !strings.Contains(got, "resolves to "+filepath.Join(broker, "run", "empty-cwd")) || !strings.HasPrefix(got, "[cwd] FATAL: the pinned cwd") {
		t.Errorf("got %q", got)
	}
	if _, err := os.Stat(filepath.Join(broker, "run", "empty-cwd")); err == nil {
		t.Error("the check must run before the pinned directory is created")
	}
}

func TestAnUnresolvableSocketDirectoryIsFatal(t *testing.T) {
	cfg := loadConfig(t, map[string]string{"BROKER_SOCKET": filepath.Join(realTemp(t), "missing", "exec.sock")})
	if got := pinnedCwdFatal(cfg); !strings.HasPrefix(got, "[cwd] FATAL: cannot resolve the socket directory") {
		t.Errorf("got %q", got)
	}
}

func TestServeStopsBeforeListeningWhenThePinnedCwdIsInsideTheBrokerDirectory(t *testing.T) {
	root := realTemp(t)
	env := map[string]string{
		"BROKER_SOCKET": filepath.Join(root, "run", "exec.sock"),
		"POLICY_PATH":   filepath.Join(root, "policy.yaml"),
		"AUDIT_PATH":    filepath.Join(root, "run", "audit.jsonl"),
		"QUEUE_PATH":    filepath.Join(root, "run", "queue.jsonl"),
	}
	cfg := loadConfig(t, env)
	var stderr strings.Builder
	var stdout strings.Builder
	if rc := serve(cfg, &stdout, &stderr); rc != 1 {
		t.Fatalf("rc %d", rc)
	}
	if !strings.Contains(stderr.String(), "FATAL: the pinned cwd") {
		t.Errorf("stderr %q", stderr.String())
	}
	if _, err := os.Stat(filepath.Join(root, "run", "exec.sock")); err == nil {
		t.Error("the socket must not exist")
	}
	if _, err := os.Stat(filepath.Join(root, "run", "empty-cwd")); err == nil {
		t.Error("the pinned directory must not be created")
	}
}
