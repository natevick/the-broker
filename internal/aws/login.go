package aws

import (
	"math"
	"strconv"
	"sync"
	"syscall"
	"time"

	"broker/internal/childproc"
	"broker/internal/jscompat"
)

type LoginResult struct {
	Refreshed bool
	ExitCode  int
	Message   string
	ExpiresAt *string
}

type loginFlight struct {
	done   chan struct{}
	result LoginResult
}

func (m *Manager) SessionExpiry(session *SSOSession) *string {
	entry := m.readSsoToken(session.Name, session.StartURL)
	if entry == nil {
		return nil
	}
	at := dateOf(field(entry.cache, "expiresAt"))
	if math.IsNaN(at) || math.IsInf(at, 0) || !(at > m.opts.Now()) {
		return nil
	}
	text, ok := jscompat.ISOString(at)
	if !ok {
		return nil
	}
	return &text
}

func (m *Manager) SSOLogin(session *SSOSession, onDeviceCode func(DeviceCode) error) LoginResult {
	m.mu.Lock()
	if existing, ok := m.logins[session.Name]; ok {
		m.mu.Unlock()
		<-existing.done
		return existing.result
	}
	f := &loginFlight{done: make(chan struct{})}
	m.logins[session.Name] = f
	m.mu.Unlock()

	f.result = m.doLogin(session, onDeviceCode)

	m.mu.Lock()
	delete(m.logins, session.Name)
	m.mu.Unlock()
	close(f.done)
	return f.result
}

func jsRound(x float64) float64 {
	floor := math.Floor(x)
	if x-floor >= 0.5 {
		return floor + 1
	}
	return floor
}

func (m *Manager) doLogin(session *SSOSession, onDeviceCode func(DeviceCode) error) LoginResult {
	name := session.Name
	prefix := "AWS SSO '" + name + "' not refreshed — "
	env := append(m.childEnv(), "AWS_CONFIG_FILE="+m.opts.ConfigFile, "PYTHONUNBUFFERED=1")

	var (
		mu            sync.Mutex
		out, errText  string
		notified      bool
		deliveryError *string
		timedOut      bool
		child         *childproc.Child
	)
	started := make(chan struct{})

	scan := func() {
		if notified {
			return
		}
		dc := ParseDeviceCode(out + errText)
		if dc == nil {
			return
		}
		notified = true
		if onDeviceCode == nil {
			return
		}
		if err := onDeviceCode(*dc); err != nil {
			message := err.Error()
			deliveryError = &message
			child.Signal(syscall.SIGTERM)
		}
	}
	child, err := childproc.Start(childproc.StreamSpec{
		File: m.opts.Bin,
		Args: []string{"sso", "login", "--sso-session", name, "--use-device-code", "--no-browser"},
		Env:  env,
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
		return LoginResult{ExitCode: -1, Message: prefix + "could not run " + m.opts.Bin + ": " + err.Error()}
	}
	close(started)

	timer := time.AfterFunc(timerDelay(m.opts.LoginTimeoutMs), func() {
		mu.Lock()
		timedOut = true
		mu.Unlock()
		child.Signal(syscall.SIGKILL)
	})
	code := child.Wait()
	timer.Stop()

	mu.Lock()
	defer mu.Unlock()
	tail := redactTail(errText)
	codeText := "null"
	if code >= 0 {
		codeText = strconv.Itoa(code)
	}
	switch {
	case deliveryError != nil:
		return LoginResult{ExitCode: code, Message: prefix + "the device code could not be delivered: " + *deliveryError}
	case timedOut:
		minutes := jscompat.FormatNumber(jsRound(m.opts.LoginTimeoutMs / 60_000))
		return LoginResult{ExitCode: code, Message: prefix + "timed out after " + minutes + "m waiting for the code to be entered."}
	case code != 0:
		suffix := ""
		if tail != "" {
			suffix = ": " + tail
		}
		return LoginResult{ExitCode: code, Message: prefix + "aws sso login exited " + codeText + suffix}
	}
	expiresAt := m.SessionExpiry(session)
	if expiresAt == nil {
		return LoginResult{ExitCode: 0, Message: prefix + "aws sso login exited 0 but no unexpired token is in the cache."}
	}
	return LoginResult{Refreshed: true, ExitCode: 0, ExpiresAt: expiresAt, Message: "AWS SSO '" + name + "' refreshed, expires " + *expiresAt}
}

func redactTail(errText string) string {
	redacted := RedactDeviceCode(jscompat.Trim(errText))
	return jscompat.Slice(redacted, -300, jscompat.Len(redacted))
}
