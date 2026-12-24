package gcp

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	operatorToken = "ya29.operator-token-ABCDEFGHIJKLMNOPQRSTUV"
	minted        = "ya29.minted-token-abcdefghijklmnopqrstuvwxyz"
	loginCode     = "4/0AFakeAuthCode-abcdefghijklmnop_QRSTUV"
	loginURL      = "https://accounts.google.com/o/oauth2/auth?response_type=code&client_id=fake&state=fakestate"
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

type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

const fakeGcloud = `#!/bin/sh
dir="@DIR@"
echo "$*" >> "$dir/calls.log"
env | sort > "$dir/env-$$.txt"
case "$1 $2" in
  "auth print-access-token")
    case "$(cat "$dir/print-mode")" in
      ok) printf '%s\n' "$(cat "$dir/operator-token")" ;;
      fail) echo "ERROR: (gcloud.auth.print-access-token) no active account; token $(cat "$dir/operator-token") and AQoDYXdzEJr1234567890abcdefghijklmnop" >&2; exit 1 ;;
      garbage) printf 'two words here\n' ;;
      huge) head -c 9000 /dev/zero | tr '\0' 'a'; echo ;;
      empty) ;;
      slow) sleep 0.4; printf '%s\n' "$(cat "$dir/operator-token")" ;;
      hang) exec sleep 60 ;;
    esac ;;
  "auth login")
    echo $$ >> "$dir/login-pids"
    case "$(cat "$dir/login-mode")" in
      ok)
        echo "Go to the following link in your browser:" >&2
        echo "" >&2
        echo "    $(cat "$dir/login-url")" >&2
        echo "" >&2
        printf 'Enter authorization code: ' >&2
        read code
        printf '%s' "$code" > "$dir/got-code"
        echo ok > "$dir/print-mode" ;;
      failexit)
        echo "Go to the following link in your browser: $(cat "$dir/login-url")" >&2
        read code
        echo "ERROR: invalid code $code at $(cat "$dir/login-url") token=ya29.leaky-token-abcdefghijklmnopqrstuvwx" >&2
        exit 1 ;;
      nosave)
        echo "Go to the following link in your browser: $(cat "$dir/login-url")" >&2
        read code
        exit 0 ;;
      hang)
        echo "Go to the following link in your browser: $(cat "$dir/login-url")" >&2
        exec sleep 60 ;;
      silent) exec sleep 60 ;;
    esac ;;
  *) exit 9 ;;
esac
`

type env struct {
	t      *testing.T
	dir    string
	conf   string
	clock  *clock
	stderr *lockedBuffer
	m      *Manager

	mu       sync.Mutex
	requests []recorded
	iam      *httptest.Server
	handler  func(w http.ResponseWriter, r *http.Request)
}

type recorded struct {
	method string
	path   string
	auth   string
	ctype  string
	body   string
	query  string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	e := &env{t: t, dir: dir, conf: filepath.Join(dir, "gcloud-config"), clock: &clock{ms: 1_800_000_000_000}, stderr: &lockedBuffer{}}
	for _, d := range []string{e.conf, filepath.Join(dir, "bin"), filepath.Join(dir, "shm")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(dir, "bin", "gcloud")
	e.write(bin, strings.ReplaceAll(fakeGcloud, "@DIR@", dir), 0o755)
	e.write(filepath.Join(dir, "operator-token"), operatorToken, 0o600)
	e.write(filepath.Join(dir, "login-url"), loginURL, 0o600)
	e.setMode("print-mode", "ok")
	e.setMode("login-mode", "ok")
	e.write(filepath.Join(dir, "bin", "sudo"), "#!/bin/sh\necho \"$*\" >> \""+dir+"/sudo.log\"\nshift 4\nexec \"$@\"\n", 0o755)

	e.iam = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		e.mu.Lock()
		e.requests = append(e.requests, recorded{method: r.Method, path: r.URL.EscapedPath(), auth: r.Header.Get("Authorization"), ctype: r.Header.Get("Content-Type"), body: string(body), query: r.URL.RawQuery})
		h := e.handler
		e.mu.Unlock()
		if h != nil {
			h(w, r)
			return
		}
		e.ok(w, 3600)
	}))
	t.Cleanup(e.iam.Close)

	e.m = New(Options{
		Bin:            bin,
		ConfigDir:      e.conf,
		IAMURL:         e.iam.URL,
		TokenBase:      filepath.Join(dir, "shm"),
		RunnerUser:     "runner",
		Sudo:           filepath.Join(dir, "bin", "sudo"),
		TimeoutMs:      5000,
		LoginTimeoutMs: 30000,
		Getenv:         func(k string) string { return map[string]string{"PATH": "/usr/bin:/bin"}[k] },
		Home:           func() string { return dir },
		Now:            e.clock.now,
		Stderr:         e.stderr,
	})
	return e
}

func (e *env) write(path, text string, mode os.FileMode) {
	e.t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		e.t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) setMode(name, mode string) { e.write(filepath.Join(e.dir, name), mode, 0o600) }

func (e *env) respond(h func(w http.ResponseWriter, r *http.Request)) {
	e.mu.Lock()
	e.handler = h
	e.mu.Unlock()
}

func (e *env) ok(w http.ResponseWriter, seconds float64) {
	at := time.UnixMilli(int64(e.clock.now() + seconds*1000)).UTC().Format("2006-01-02T15:04:05Z")
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"accessToken":"`+minted+`","expireTime":"`+at+`"}`)
}

func (e *env) calls() []recorded {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]recorded{}, e.requests...)
}

func (e *env) gcloudCalls(prefix string) int {
	data, _ := os.ReadFile(filepath.Join(e.dir, "calls.log"))
	n := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

func (e *env) envFiles() []string {
	files, _ := filepath.Glob(filepath.Join(e.dir, "env-*.txt"))
	out := []string{}
	for _, f := range files {
		data, _ := os.ReadFile(f)
		out = append(out, string(data))
	}
	return out
}

func profile() Profile {
	return Profile{Name: "prod-ro", ServiceAccount: "reader@my-project-1.iam.gserviceaccount.com", Project: "my-project-1"}
}

func mustNotContain(t *testing.T, what, text string, secrets ...string) {
	t.Helper()
	for _, s := range secrets {
		if s != "" && strings.Contains(text, s) {
			t.Errorf("%s contains %q: %s", what, s, text)
		}
	}
}
