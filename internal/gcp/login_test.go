package gcp

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type loginRun struct {
	result chan LoginResult
	urls   chan string
}

func startLogin(e *env, deliver func(string) error) *loginRun {
	r := &loginRun{result: make(chan LoginResult, 1), urls: make(chan string, 4)}
	go func() {
		r.result <- e.m.Login(func(u string) error {
			r.urls <- u
			if deliver != nil {
				return deliver(u)
			}
			return nil
		})
	}()
	return r
}

func (r *loginRun) waitURL(t *testing.T) string {
	t.Helper()
	select {
	case u := <-r.urls:
		return u
	case <-time.After(15 * time.Second):
		t.Fatal("the login URL was never delivered")
		return ""
	}
}

func (r *loginRun) wait(t *testing.T) LoginResult {
	t.Helper()
	select {
	case res := <-r.result:
		return res
	case <-time.After(20 * time.Second):
		t.Fatal("the login never finished")
		return LoginResult{}
	}
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func pidsOf(t *testing.T, e *env) []int {
	t.Helper()
	data, _ := os.ReadFile(e.dir + "/login-pids")
	out := []int{}
	for _, f := range strings.Fields(string(data)) {
		n, err := strconv.Atoi(f)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

func waitGone(pid int) bool {
	for i := 0; i < 100; i++ {
		if !alive(pid) {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

func TestLoginPushesTheURLOnceTakesTheCodeOnStdinAndReportsNeitherInTheResult(t *testing.T) {
	e := newEnv(t)
	e.setMode("print-mode", "fail")
	run := startLogin(e, nil)
	if got := run.waitURL(t); got != loginURL {
		t.Errorf("the URL as printed: %q", got)
	}
	if err := e.m.SubmitCode(loginCode); err != nil {
		t.Fatal(err)
	}
	res := run.wait(t)
	if !res.OK || res.ExitCode != 0 || res.Message != "gcloud login refreshed." {
		t.Errorf("%+v", res)
	}
	mustNotContain(t, "the result", res.Message, loginURL, loginCode, "accounts.google.com")
	if data, _ := os.ReadFile(e.dir + "/got-code"); string(data) != loginCode {
		t.Errorf("gcloud read the code from stdin: %q", data)
	}
	calls, _ := os.ReadFile(e.dir + "/calls.log")
	if !strings.HasPrefix(string(calls), "auth login --no-launch-browser\n") {
		t.Errorf("the login command: %q", calls)
	}
	mustNotContain(t, "gcloud argv", string(calls), loginCode, loginURL)
	mustNotContain(t, "the daemon log", e.stderr.String(), loginCode, loginURL)
	if len(run.urls) != 0 {
		t.Error("the URL was pushed more than once")
	}
	if e.m.LoginActive() {
		t.Error("the login is over")
	}
	envText := strings.Join(e.envFiles(), "")
	if !strings.Contains(envText, "CLOUDSDK_CONFIG="+e.conf+"\n") {
		t.Errorf("the login runs against the operator's own config dir")
	}
}

func TestACodeIsRefusedUntilTheLinkWasSentAndOnlyOnce(t *testing.T) {
	e := newEnv(t)
	if err := e.m.SubmitCode(loginCode); !errors.Is(err, ErrNoLogin) {
		t.Errorf("no login: %v", err)
	}
	e.setMode("login-mode", "silent")
	run := startLogin(e, nil)
	for i := 0; i < 100 && !e.m.LoginActive(); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if err := e.m.SubmitCode(loginCode); !errors.Is(err, ErrCodeNotReady) {
		t.Errorf("before the link: %v", err)
	}
	pids := []int{}
	for i := 0; i < 100 && len(pids) == 0; i++ {
		pids = pidsOf(t, e)
		time.Sleep(20 * time.Millisecond)
	}
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	run.wait(t)

	e2 := newEnv(t)
	run2 := startLogin(e2, nil)
	run2.waitURL(t)
	if err := e2.m.SubmitCode(loginCode); err != nil {
		t.Fatal(err)
	}
	if err := e2.m.SubmitCode(loginCode); !errors.Is(err, ErrCodeSent) {
		t.Errorf("a second code: %v", err)
	}
	run2.wait(t)
	if err := e2.m.SubmitCode(loginCode); !errors.Is(err, ErrNoLogin) {
		t.Errorf("after the login ended: %v", err)
	}
}

func TestOnlyAPlainSingleLineCodeIsAccepted(t *testing.T) {
	e := newEnv(t)
	run := startLogin(e, nil)
	run.waitURL(t)
	for _, bad := range []string{"", " ", "a b", "a\nb", "a\r", "a\x00b", "\n", "4/abc\n; rm -rf /", strings.Repeat("a", 513), "é", "a\tb", "'; echo", "$(id)", "`id`"} {
		if err := e.m.SubmitCode(bad); !errors.Is(err, ErrBadCode) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if err := e.m.SubmitCode(strings.Repeat("a", 512)); err != nil {
		t.Errorf("512 characters is the limit and is accepted: %v", err)
	}
	run.wait(t)
}

func TestOnlyOneLoginRunsAtATime(t *testing.T) {
	e := newEnv(t)
	run := startLogin(e, nil)
	run.waitURL(t)
	second := e.m.Login(func(string) error { t.Error("the second login pushed a URL"); return nil })
	if second.OK || !strings.Contains(second.Message, "already in progress") {
		t.Errorf("%+v", second)
	}
	if n := len(pidsOf(t, e)); n != 1 {
		t.Errorf("one gcloud login child: %d", n)
	}
	if err := e.m.SubmitCode(loginCode); err != nil {
		t.Fatal(err)
	}
	run.wait(t)
}

func TestOnlyAGoogleSignInLinkIsEverPushed(t *testing.T) {
	good := []string{loginURL, "https://accounts.google.com/o/oauth2/auth", "https://accounts.google.com/"}
	bad := []string{
		"https://accounts.google.com.evil.example/o/oauth2/auth", "https://accounts.google.com@evil.example/", "https://evil.example/accounts.google.com/",
		"http://accounts.google.com/o/oauth2/auth", "https://accounts.google.com", "https://accounts.google.com:443/x", "https://ACCOUNTS.google.com/x",
		"https://accounts.google.com\\@evil.example/", "https://accounts.google.com/x y", "https://accounts.google.com/x\n", "https://accounts.google.com.:443/", "https://accounts.google.co/x",
		"https://xaccounts.google.com/", "ftp://accounts.google.com/", "", "//accounts.google.com/",
	}
	for _, u := range good {
		if !ValidAuthURL(u) {
			t.Errorf("%q should be accepted", u)
		}
	}
	for _, u := range bad {
		if ValidAuthURL(u) {
			t.Errorf("%q must be refused", u)
		}
	}

	e := newEnv(t)
	e.write(e.dir+"/login-url", "https://evil.example/accounts.google.com/o/oauth2/auth", 0o600)
	e.setMode("login-mode", "hang")
	e.m.opts.LoginTimeoutMs = 700
	var mu sync.Mutex
	pushed := 0
	res := e.m.Login(func(string) error {
		mu.Lock()
		pushed++
		mu.Unlock()
		return nil
	})
	if pushed != 0 || res.OK || !strings.Contains(res.Message, "timed out") {
		t.Errorf("a foreign link is never pushed: %d %+v", pushed, res)
	}
	mustNotContain(t, "the result", res.Message, "evil.example")
}

func TestADeliveryFailureKillsTheLoginAndNamesNeitherURLNorCode(t *testing.T) {
	e := newEnv(t)
	run := startLogin(e, func(string) error { return errors.New("broker-web is not connected") })
	run.waitURL(t)
	res := run.wait(t)
	if res.OK || !strings.Contains(res.Message, "could not be delivered: broker-web is not connected") {
		t.Errorf("%+v", res)
	}
	mustNotContain(t, "the result", res.Message, loginURL, "accounts.google.com")
	pids := pidsOf(t, e)
	if len(pids) != 1 || !waitGone(pids[0]) {
		t.Errorf("the login child is gone: %v", pids)
	}
}

func TestALoginThatNeverEndsIsKilledAtTheTimeout(t *testing.T) {
	e := newEnv(t)
	e.setMode("login-mode", "hang")
	e.m.opts.LoginTimeoutMs = 1500
	started := time.Now()
	run := startLogin(e, nil)
	run.waitURL(t)
	res := run.wait(t)
	if res.OK || !strings.Contains(res.Message, "timed out after") {
		t.Errorf("%+v", res)
	}
	if time.Since(started) > 15*time.Second {
		t.Errorf("the limit came from the setting: %s", time.Since(started))
	}
	pids := pidsOf(t, e)
	if len(pids) != 1 || !waitGone(pids[0]) {
		t.Errorf("the login child is gone: %v", pids)
	}
	mustNotContain(t, "the result", res.Message, loginURL)
}

func TestAFailedLoginReportsAnExitCodeAndARedactedTail(t *testing.T) {
	e := newEnv(t)
	e.setMode("login-mode", "failexit")
	run := startLogin(e, nil)
	run.waitURL(t)
	if err := e.m.SubmitCode(loginCode); err != nil {
		t.Fatal(err)
	}
	res := run.wait(t)
	if res.OK || res.ExitCode != 1 || !strings.Contains(res.Message, "gcloud auth login exited 1: ") || !strings.Contains(res.Message, "invalid code") {
		t.Errorf("%+v", res)
	}
	mustNotContain(t, "the failure tail", res.Message, loginURL, loginCode, "accounts.google.com", "ya29.leaky-token-abcdefghijklmnopqrstuvwx")
	if !strings.Contains(res.Message, "[code redacted]") || !strings.Contains(res.Message, "[url redacted]") {
		t.Errorf("redaction markers: %s", res.Message)
	}
	if len(res.Message) > 400 {
		t.Errorf("bounded: %d", len(res.Message))
	}
}

func TestALoginThatExitsZeroWithoutAUsableTokenIsNotReportedAsDone(t *testing.T) {
	e := newEnv(t)
	e.setMode("login-mode", "nosave")
	e.setMode("print-mode", "fail")
	run := startLogin(e, nil)
	run.waitURL(t)
	if err := e.m.SubmitCode(loginCode); err != nil {
		t.Fatal(err)
	}
	res := run.wait(t)
	if res.OK || !strings.Contains(res.Message, "still has no usable access token") {
		t.Errorf("%+v", res)
	}
}

func TestALoginThatCannotStartSaysSo(t *testing.T) {
	e := newEnv(t)
	e.m.opts.Bin = "gcloud-that-is-not-installed"
	res := e.m.Login(nil)
	if res.OK || !strings.Contains(res.Message, "could not run gcloud-that-is-not-installed") {
		t.Errorf("%+v", res)
	}
	if e.m.LoginActive() {
		t.Error("a failed start does not hold the login slot")
	}
}
