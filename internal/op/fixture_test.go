package op

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"broker/internal/config"
	"broker/internal/jscompat"
)

const fakeOpScript = `#!/bin/sh
echo "$@" >> "%CALLS%"
mode=$(cat "%CTRL%")
case "$mode" in
  slow) sleep 0.4 ;;
  fail) echo "[ERROR] boom" >&2; exit 1 ;;
  ratelimit) echo "Error: [ERROR] (429) Too Many Requests: You've reached the maximum number of this type of requests this service account is allowed to make. Please retry in 59 minutes or try other requests." >&2; exit 1 ;;
  ratelimit2) echo "rate limit exceeded" >&2; exit 1 ;;
esac
echo "KEY=value-$(wc -l < "%CALLS%" | tr -d ' ')"
`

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
	callLog string
	ctrl    string
	fakeOp  string
	stateOp string
	clock   *clock
	envMu   sync.Mutex
	env     map[string]string
	warned  *lockedBuffer
	mgr     *Manager
}

type lockedBuffer struct {
	mu sync.Mutex
	sb strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sb.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sb.String()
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

func realOp() string {
	path, err := exec.LookPath("op")
	if err != nil {
		return ""
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	return real
}

func (f *fixture) tripwire() string {
	path, _ := f.lookup("OP_PATH")
	if !filepath.IsAbs(path) {
		return "OP_PATH is not an absolute path: " + path
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err.Error()
	}
	root, _ := filepath.EvalSymlinks(f.dir)
	if !strings.HasPrefix(real, root+string(filepath.Separator)) {
		return "OP_PATH is outside the test dir: " + path
	}
	if r := realOp(); r != "" && real == r {
		return "OP_PATH resolves to the real op: " + r
	}
	return ""
}

func newFixture(t *testing.T, profiles map[string]string) *fixture {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, dir: dir, callLog: filepath.Join(dir, "op-calls.log"), ctrl: filepath.Join(dir, "mode"), fakeOp: filepath.Join(dir, "op-bin"), stateOp: filepath.Join(dir, "op-reads.json"), clock: &clock{ms: 1_800_000_000_000}, warned: &lockedBuffer{}}
	script := strings.NewReplacer("%CALLS%", f.callLog, "%CTRL%", f.ctrl).Replace(fakeOpScript)
	if err := os.WriteFile(f.fakeOp, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	f.env = map[string]string{
		"BROKER_SITE_CONFIG":        "/nonexistent/site.json",
		"OP_PATH":                   f.fakeOp,
		"OP_READ_STATE_PATH":        f.stateOp,
		"PATH":                      os.Getenv("PATH"),
		"HOME":                      dir,
		"TMPDIR":                    dir,
		"OP_READ_HOLD_TTL_MS":       "300000",
		"OP_READ_BUDGET":            "1000",
		"OP_READ_BUDGET_WINDOW_MS":  "600000",
		"OP_RATE_LIMIT_COOLDOWN_MS": "900000",
	}
	f.setMode("ok")
	var environ []string
	accounts := map[string]bool{}
	for name, account := range profiles {
		accounts[account] = true
		environ = append(environ, "OP_PROFILE_"+strings.ToUpper(name)+"_ACCOUNT="+account, "OP_PROFILE_"+strings.ToUpper(name)+"_ENV=env-"+name)
	}
	for account := range accounts {
		environ = append(environ, "OP_ACCOUNT_"+strings.ToUpper(account)+"_TOKEN=fake-token")
	}
	cfg, err := config.Load(f.lookup, dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	f.mgr = New(cfg, environ, f.warned)
	f.mgr.Now = f.clock.now
	if trip := f.tripwire(); trip != "" {
		t.Fatalf("HARNESS DEFECT: %s", trip)
	}
	return f
}

func (f *fixture) newManager(statePath string) *Manager {
	f.t.Helper()
	cfg, err := config.Load(func(k string) (string, bool) {
		if k == "OP_READ_STATE_PATH" {
			return statePath, true
		}
		return f.lookup(k)
	}, f.dir, f.dir)
	if err != nil {
		f.t.Fatal(err)
	}
	var environ []string
	for _, name := range f.mgr.ListProfiles() {
		p := f.mgr.registry.Profiles[name]
		environ = append(environ, "OP_PROFILE_"+strings.ToUpper(name)+"_ACCOUNT="+p.Account, "OP_PROFILE_"+strings.ToUpper(name)+"_ENV="+p.EnvID, "OP_ACCOUNT_"+strings.ToUpper(p.Account)+"_TOKEN="+p.Token)
	}
	m := New(cfg, environ, io.Discard)
	m.Now = f.clock.now
	return m
}

func (f *fixture) calls() int {
	data, err := os.ReadFile(f.callLog)
	if err != nil {
		return 0
	}
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line != "" {
			n++
		}
	}
	return n
}

func (f *fixture) read(name string) (*jscompat.Object, error) {
	p, ok := f.mgr.GetProfile(name)
	if !ok {
		f.t.Fatalf("profile %s is not registered", name)
	}
	return f.mgr.ReadEnvironment(p)
}

func (f *fixture) fails(name string) string {
	_, err := f.read(name)
	if err == nil {
		return ""
	}
	if _, isOp := err.(*Error); !isOp {
		return "not an OpError: " + err.Error()
	}
	return err.Error()
}

func (f *fixture) delta(fn func()) int {
	before := f.calls()
	fn()
	return f.calls() - before
}

func (f *fixture) heldRead(name string) bool {
	failure := "unset"
	d := f.delta(func() { failure = f.fails(name) })
	return d == 0 && failure == ""
}

func runtimeYield() { time.Sleep(5 * time.Millisecond) }
