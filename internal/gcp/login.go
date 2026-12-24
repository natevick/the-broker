package gcp

import (
	"errors"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"broker/internal/childproc"
	"broker/internal/jscompat"
)

const maxCodeLength = 512

var (
	authURLInText = mustCompile(`https://[^\s<>"'\\]+`, "g")
	authURL       = mustCompile(`^https://accounts\.google\.com/[^\s<>"'\\]*$`, "")
	authCode      = mustCompile(`^[A-Za-z0-9/._~+=-]{1,512}$`, "")
	redactedURL   = mustCompile(`[hH][tT][tT][pP][sS]://[^\s<>"']*`, "g")
)

var (
	ErrLoginBusy    = errors.New("a gcloud login is already in progress")
	ErrNoLogin      = errors.New("no gcloud login is waiting for a code")
	ErrCodeNotReady = errors.New("the login link has not been sent yet")
	ErrCodeSent     = errors.New("a code was already sent for this login")
	ErrBadCode      = errors.New("the verification code is not in the expected form")
)

type LoginResult struct {
	OK       bool
	ExitCode int
	Message  string
}

type loginState struct {
	child     *childproc.Child
	urlSent   bool
	codeSent  bool
	code      string
	submitErr error
}

func ValidAuthURL(raw string) bool { return authURL.Test(raw) }

func ValidAuthCode(raw string) bool { return authCode.Test(raw) }

func (m *Manager) LoginActive() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.login != nil
}

func (m *Manager) SubmitCode(code string) error {
	if !ValidAuthCode(code) {
		return ErrBadCode
	}
	m.mu.Lock()
	state := m.login
	if state == nil {
		m.mu.Unlock()
		return ErrNoLogin
	}
	if !state.urlSent {
		m.mu.Unlock()
		return ErrCodeNotReady
	}
	if state.codeSent {
		m.mu.Unlock()
		return ErrCodeSent
	}
	state.codeSent = true
	state.code = code
	child := state.child
	m.mu.Unlock()
	if err := child.WriteStdinAndClose([]byte(code + "\n")); err != nil {
		return errors.New("the code could not be written to gcloud")
	}
	return nil
}

func (m *Manager) Login(onURL func(url string) error) LoginResult {
	prefix := "gcloud login not completed — "
	m.mu.Lock()
	if m.login != nil {
		m.mu.Unlock()
		return LoginResult{ExitCode: -1, Message: prefix + ErrLoginBusy.Error()}
	}
	state := &loginState{}
	m.login = state
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.login = nil
		m.mu.Unlock()
	}()

	var (
		mu            sync.Mutex
		out, errText  string
		notified      bool
		deliveryError string
		timedOut      bool
	)
	started := make(chan struct{})
	scan := func() {
		if notified {
			return
		}
		for _, candidate := range authURLInText.MatchAll(out + "\n" + errText) {
			if !ValidAuthURL(candidate) {
				continue
			}
			notified = true
			m.mu.Lock()
			state.urlSent = true
			m.mu.Unlock()
			if onURL == nil {
				return
			}
			if err := onURL(candidate); err != nil {
				deliveryError = err.Error()
				state.child.Signal(syscall.SIGTERM)
			}
			return
		}
	}
	child, err := childproc.Start(childproc.StreamSpec{
		File:  m.opts.Bin,
		Args:  []string{"auth", "login", "--no-launch-browser"},
		Env:   append(m.operatorEnv(), "PYTHONUNBUFFERED=1"),
		Dir:   "/",
		Stdin: true,
		OnStdout: func(chunk []byte) {
			<-started
			mu.Lock()
			defer mu.Unlock()
			out += jscompat.DecodeUTF8(chunk)
			scan()
		},
		OnStderr: func(chunk []byte) {
			<-started
			mu.Lock()
			defer mu.Unlock()
			errText += jscompat.DecodeUTF8(chunk)
			scan()
		},
	})
	if err != nil {
		close(started)
		return LoginResult{ExitCode: -1, Message: prefix + "could not run " + m.opts.Bin + ": " + m.scrubAll(err.Error())}
	}
	m.mu.Lock()
	state.child = child
	m.mu.Unlock()
	close(started)

	timer := time.AfterFunc(loginDelay(m.opts.LoginTimeoutMs), func() {
		mu.Lock()
		timedOut = true
		mu.Unlock()
		child.Signal(syscall.SIGKILL)
	})
	code := child.Wait()
	timer.Stop()

	mu.Lock()
	defer mu.Unlock()
	m.mu.Lock()
	submitted := state.code
	m.mu.Unlock()
	tail := m.redactTail(errText, submitted)
	codeText := "null"
	if code >= 0 {
		codeText = strconv.Itoa(code)
	}
	switch {
	case deliveryError != "":
		return LoginResult{ExitCode: code, Message: prefix + "the login link could not be delivered: " + m.scrubAll(deliveryError)}
	case timedOut:
		minutes := jscompat.FormatNumber(jsRound(m.opts.LoginTimeoutMs / 60_000))
		return LoginResult{ExitCode: code, Message: prefix + "timed out after " + minutes + "m waiting for the code to be entered."}
	case code != 0:
		suffix := ""
		if tail != "" {
			suffix = ": " + tail
		}
		return LoginResult{ExitCode: code, Message: prefix + "gcloud auth login exited " + codeText + suffix}
	}
	if _, err := m.operatorToken(Profile{Name: "login"}); err != nil {
		return LoginResult{ExitCode: 0, Message: prefix + "gcloud auth login exited 0 but the operator still has no usable access token."}
	}
	return LoginResult{OK: true, ExitCode: 0, Message: "gcloud login refreshed."}
}

func (m *Manager) redactTail(errText, code string) string {
	text := jscompat.Trim(errText)
	if code != "" {
		text = strings.ReplaceAll(text, code, "[code redacted]")
	}
	text = redactedURL.ReplaceLiteral(text, "[url redacted]")
	text = m.scrubAll(text)
	return jscompat.Slice(text, -maxFailureText, jscompat.Len(text))
}

func loginDelay(ms float64) time.Duration {
	if ms != ms || ms < 1 || ms > maxTimerDelayMs {
		ms = 1
	}
	return time.Duration(int64(ms)) * time.Millisecond
}

func jsRound(x float64) float64 {
	floor := float64(int64(x))
	if x-floor >= 0.5 {
		return floor + 1
	}
	return floor
}
