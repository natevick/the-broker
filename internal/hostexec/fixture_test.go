package hostexec

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"broker/internal/config"
	"broker/internal/jscompat"
	"broker/internal/op"
)

type clock struct {
	mu sync.Mutex
	ms float64
}

func (c *clock) now() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ms
}

func (c *clock) advance(ms float64) {
	c.mu.Lock()
	c.ms += ms
	c.mu.Unlock()
}

type fixture struct {
	t       *testing.T
	dir     string
	bin     string
	emptyCw string
	etc     string
	opLog   string
	sudoLog string
	gotFile string
	ctrl    string
	fakeOp  string
	state   string
	clock   *clock
	envMu   sync.Mutex
	env     map[string]string
	ops     *op.Manager
	host    *HostExec
}

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(wd, "..", "..")
}

func (f *fixture) lookup(key string) (string, bool) {
	f.envMu.Lock()
	defer f.envMu.Unlock()
	v, ok := f.env[key]
	return v, ok
}

func (f *fixture) set(key, value string) {
	f.envMu.Lock()
	f.env[key] = value
	f.envMu.Unlock()
}

func (f *fixture) setMode(mode string) {
	f.t.Helper()
	if err := os.WriteFile(f.ctrl, []byte(mode), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func write(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func newFixture(t *testing.T, prefix, opScript, sudoScript string, env map[string]string) *fixture {
	t.Helper()
	root, err := os.MkdirTemp(repoRoot(t), prefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	dir, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, dir: dir, bin: filepath.Join(dir, "bin"), emptyCw: filepath.Join(dir, "empty-cwd"), etc: filepath.Join(dir, "etc"),
		opLog: filepath.Join(dir, "op-calls.log"), sudoLog: filepath.Join(dir, "sudo-calls.log"), gotFile: filepath.Join(dir, "child-got.txt"), ctrl: filepath.Join(dir, "mode"),
		state: filepath.Join(dir, "state.json"), clock: &clock{ms: 1_800_000_000_000}}
	f.fakeOp = filepath.Join(f.bin, "op-fake")
	for _, d := range []string{f.bin, f.emptyCw, filepath.Join(f.etc, "curlhome")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	replacer := strings.NewReplacer("%OPLOG%", f.opLog, "%SUDOLOG%", f.sudoLog, "%GOT%", f.gotFile, "%CTRL%", f.ctrl, "%CALLS%", f.opLog)
	write(t, f.fakeOp, replacer.Replace(opScript), 0o755)
	if sudoScript != "" {
		write(t, filepath.Join(f.bin, "sudo"), replacer.Replace(sudoScript), 0o755)
	}
	for _, name := range []string{filepath.Join(f.etc, "curlhome", ".curlrc"), filepath.Join(f.etc, "gitconfig"), filepath.Join(dir, "runner.py"), filepath.Join(dir, "umask-exec")} {
		write(t, name, "x", 0o644)
	}
	f.env = map[string]string{
		"BROKER_SITE_CONFIG":        "/nonexistent/site.json",
		"OP_PATH":                   f.fakeOp,
		"PATH":                      f.bin + ":" + os.Getenv("PATH"),
		"HOME":                      dir,
		"TMPDIR":                    dir,
		"BROKER_HOST_ETC":           f.etc,
		"BROKER_RUNNER_PY":          filepath.Join(dir, "runner.py"),
		"BROKER_UMASK_WRAPPER":      filepath.Join(dir, "umask-exec"),
		"BROKER_HOST_OWNER_UID":     strconv.Itoa(os.Getuid()),
		"OP_READ_STATE_PATH":        f.state,
		"OP_READ_BUDGET_WINDOW_MS":  "600000",
		"OP_RATE_LIMIT_COOLDOWN_MS": "900000",
	}
	for k, v := range env {
		f.env[k] = v
	}
	f.setMode("ok")
	cfg, err := config.Load(f.lookup, dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	f.ops = op.New(cfg, nil, io.Discard)
	f.ops.Now = f.clock.now
	f.host = New(cfg, f.ops, f.emptyCw)
	f.host.Now = f.clock.now
	if trip := f.tripwire(); trip != "" {
		t.Fatalf("HARNESS DEFECT: %s", trip)
	}
	return f
}

func (f *fixture) tripwire() string {
	path, _ := f.lookup("OP_PATH")
	real, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(path) {
		return "OP_PATH is not a usable absolute path: " + path
	}
	if !strings.HasPrefix(real, f.dir+string(filepath.Separator)) {
		return "OP_PATH is outside the test dir: " + path
	}
	return ""
}

func lines(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

func refs(pairs ...string) *jscompat.Object {
	o := jscompat.NewObject()
	for i := 0; i+1 < len(pairs); i += 2 {
		o.Set(pairs[i], pairs[i+1])
	}
	return o
}

func check(t *testing.T, name string, cond bool, detail ...any) {
	t.Helper()
	if !cond {
		t.Errorf("%s %v", name, detail)
	}
}
