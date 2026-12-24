package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

const (
	testSignInURL  = "https://accounts.google.com/o/oauth2/auth?response_type=code&client_id=32555940559.apps.googleusercontent.com&redirect_uri=https%3A%2F%2Fsdk.cloud.google.com%2Fauthcode.html&scope=openid&state=LastPartOfTheLink"
	testSignInCode = "4/0AbCdEf-verification_code"
)

func linkFrame(url string) string {
	raw, _ := json.Marshal(map[string]any{"type": "gcp.logins", "deviceCodes": []map[string]any{{
		"id": "gl1", "session": "gcp", "kind": "gcp-login", "verificationUrl": url, "userCode": "",
		"expiresAt": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339Nano),
	}}})
	return string(raw)
}

func signInClient(t *testing.T) (model, func() []string) {
	t.Helper()
	m, sent := windowClient(t)
	m = step(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	return m, sent
}

func wire(t *testing.T, m model, line string) model {
	t.Helper()
	msg := decodeWire(line)
	if msg == nil {
		t.Fatalf("not decoded: %s", line)
	}
	return step(m, msg)
}

func shown(m model) string { return ansi.Strip(m.View()) }

func written(sent func() []string) []string {
	time.Sleep(100 * time.Millisecond)
	return sent()
}

func TestASignInLinkIsAnnouncedAndOpensOnL(t *testing.T) {
	m, sent := signInClient(t)
	m = wire(t, m, linkFrame(testSignInURL))
	if view := shown(m); !strings.Contains(view, "GCLOUD LOGIN · L") || !strings.Contains(view, "press L") {
		t.Fatalf("not announced:\n%s", view)
	}
	if m.signInOpen() {
		t.Fatal("the panel must not take the keyboard by itself")
	}
	m, _ = press(m, "L")
	view := shown(m)
	for _, want := range []string{"gcloud sign-in", "expires in", "code", "https://accounts.google.com/o/oauth2/auth", "LastPartOfTheLink", "Enter sends", "ctrl+y copies"} {
		if !strings.Contains(view, want) {
			t.Errorf("%q missing:\n%s", want, view)
		}
	}
	if !strings.Contains(m.View(), "\x1b]8;id=gcp;"+testSignInURL+"\x1b\\") {
		t.Error("the whole link is not clickable")
	}
	if lines := written(sent); len(lines) != 0 {
		t.Fatalf("opening the panel wrote %v", lines)
	}
}

func TestTheCodeIsMaskedSentOnceAndForgotten(t *testing.T) {
	m, sent := signInClient(t)
	m = wire(t, m, linkFrame(testSignInURL))
	m, _ = press(m, "L")
	m = step(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("  " + testSignInCode + "\n"), Paste: true})
	if view := shown(m); strings.Contains(view, "verification_code") || !strings.Contains(view, "••••") {
		t.Fatalf("the code is on screen:\n%s", view)
	}
	m, _ = press(m, "enter")
	lines := written(sent)
	if len(lines) != 1 {
		t.Fatalf("sent %v", lines)
	}
	var frame struct {
		Type, Code string
		Ref        int
	}
	if err := json.Unmarshal([]byte(lines[0]), &frame); err != nil || frame.Type != "gcp.login.code" || frame.Code != testSignInCode || frame.Ref == 0 {
		t.Fatalf("frame %q", lines[0])
	}
	if m.login.code.Value() != "" || strings.Contains(fmt.Sprintf("%+v %+v %v", m, *m.login, m.log), "verification_code") {
		t.Fatal("the code is still held after it was sent")
	}
	m = wire(t, m, fmt.Sprintf(`{"type":"gcp.login.result","op":"code","ref":%d,"ok":true}`, frame.Ref))
	if view := shown(m); !strings.Contains(view, "code handed to gcloud") {
		t.Fatalf("no outcome:\n%s", view)
	}
	m = wire(t, m, `{"type":"gcp.logins","deviceCodes":[]}`)
	if view := shown(m); m.signInWaiting() || strings.Contains(view, "GCLOUD LOGIN") || !strings.Contains(view, "sign-in ended") {
		t.Fatalf("not closed:\n%s", view)
	}
}

func TestARefusedCodeShowsTheBrokersReasonWithoutControlCharacters(t *testing.T) {
	m, sent := signInClient(t)
	m = wire(t, m, linkFrame(testSignInURL))
	m, _ = press(m, "L")
	m = typeText(m, "abc")
	m, _ = press(m, "enter")
	ref := m.login.ref
	if len(written(sent)) != 1 {
		t.Fatal("not sent")
	}
	m = wire(t, m, fmt.Sprintf(`{"type":"gcp.login.result","op":"code","ref":%d,"ok":false,"error":"other"}`, ref+100))
	if strings.Contains(shown(m), "other") {
		t.Fatal("a reply to another request was shown")
	}
	m = wire(t, m, fmt.Sprintf(`{"type":"gcp.login.result","op":"code","ref":%d,"ok":false,"error":"not in the expected form\u001b]52;c;eA==\u0007\u202e"}`, ref))
	if view := shown(m); !strings.Contains(view, "✗ not in the expected form") {
		t.Fatalf("no reason:\n%s", view)
	}
	if raw := m.View(); strings.Contains(raw, "\x1b]52") || strings.Contains(raw, "\u202e") {
		t.Fatal("control characters from the broker reached the terminal")
	}
}

func TestAnEmptyCodeIsNotSent(t *testing.T) {
	m, sent := signInClient(t)
	m = wire(t, m, linkFrame(testSignInURL))
	m, _ = press(m, "L")
	m = typeText(m, "  ")
	m, _ = press(m, "enter")
	if lines := written(sent); len(lines) != 0 || !strings.Contains(shown(m), "paste the code first") {
		t.Fatalf("sent %v\n%s", lines, shown(m))
	}
}

func TestKeysInTheSignInPanelNeverDecideARequest(t *testing.T) {
	m, sent := signInClient(t)
	m = wire(t, m, linkFrame(testSignInURL))
	m, _ = press(m, "L")
	m = step(m, add(7, "a/b", "p"))
	m = typeText(m, "adAg1q?*L ")
	if got := m.login.code.Value(); got != "adAg1q?*L " {
		t.Fatalf("field holds %q", got)
	}
	if lines := written(sent); len(lines) != 0 || len(m.reqs) != 1 {
		t.Fatalf("a key decided something: %v", lines)
	}
	if !strings.Contains(shown(m), "1 pending: esc to see") {
		t.Fatalf("the waiting request is invisible:\n%s", shown(m))
	}
	m, _ = press(m, "esc")
	if m.signInOpen() || m.login.code.Value() != "" || !m.guarded() {
		t.Fatal("esc must close, forget the text and guard the approval keys")
	}
}

func TestOnlyAGoogleSignInPageIsClickable(t *testing.T) {
	for _, bad := range []string{
		"http://accounts.google.com/o/oauth2/auth",
		"https://accounts.google.com.example.net/o",
		"https://example.net/?https://accounts.google.com/",
		"https://user@accounts.google.com/o",
		"https://accounts.google.com:8443/o",
		"javascript:alert(1)",
		"https://accounts.google.com/o\u001b]8;;https://example.net\u0007",
	} {
		m, _ := signInClient(t)
		m = wire(t, m, linkFrame(bad))
		m, _ = press(m, "L")
		if raw := m.View(); strings.Contains(raw, "\x1b]8;") {
			t.Errorf("%q was made clickable", bad)
		}
	}
}

func TestASignInLinkDoesNotOutliveItsExpiryOrTheConnection(t *testing.T) {
	m, _ := signInClient(t)
	m = wire(t, m, linkFrame(testSignInURL))
	m, _ = press(m, "L")
	m.login.expiresAt = time.Now().Add(-time.Second)
	m = step(m, tickMsg(time.Now()))
	if m.signInWaiting() || strings.Contains(shown(m), "accounts.google.com") {
		t.Fatal("expired link still offered")
	}
	m, _ = press(m, "esc")
	if m.login != nil {
		t.Fatal("the ended sign-in is still held after esc")
	}
	m = wire(t, m, linkFrame(testSignInURL))
	conn := m.conn
	go func() { _ = conn.Close() }()
	m = step(m, connMsg{conn})
	if m.login != nil {
		t.Fatal("a link from the last connection is still offered")
	}
	m, _ = press(m, "L")
	if !strings.Contains(shown(m), "no gcloud sign-in is waiting") {
		t.Fatalf("%s", shown(m))
	}
}

func TestUnderRexTypingTheCodeIsNotHeldAsAStrayKey(t *testing.T) {
	m, sent := signInClient(t)
	m.rex = true
	m = wire(t, m, linkFrame(testSignInURL))
	m.opened = time.Time{}
	m, _ = press(m, "L")
	if !m.signInOpen() {
		t.Fatal("L did not open the panel")
	}
	m.opened = time.Time{}
	m = step(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(testSignInCode), Paste: true})
	if m.login.code.Value() != testSignInCode {
		t.Fatalf("a paste was dropped: %q", m.login.code.Value())
	}
	m, _ = press(m, "enter")
	if lines := written(sent); len(lines) != 1 || !strings.Contains(lines[0], `"gcp.login.code"`) {
		t.Fatalf("sent %v", lines)
	}
}

func TestALinkThatGoesWhileTheCodeIsTypedNeverLetsAKeyDecide(t *testing.T) {
	for name, change := range map[string]struct {
		apply func(*testing.T, model) model
		view  string
	}{
		"withdrawn": {func(t *testing.T, m model) model {
			return wire(t, m, `{"type":"gcp.logins","deviceCodes":[]}`)
		}, "link withdrawn"},
		"expired": {func(t *testing.T, m model) model {
			pinClock(t, time.Now().Add(11*time.Minute))
			return step(m, tickMsg{})
		}, "link withdrawn"},
		"replaced": {func(t *testing.T, m model) model {
			return wire(t, m, strings.Replace(linkFrame(testSignInURL+"2"), `"gl1"`, `"gl2"`, 1))
		}, "this is a new link"},
		"reconnected": {func(t *testing.T, m model) model {
			m = step(m, connMsg{conn: m.conn})
			return step(m, add(7, "ctx", "ops"))
		}, "link withdrawn"},
	} {
		t.Run(name, func(t *testing.T) {
			m, sent := signInClient(t)
			m = step(m, add(7, "ctx", "ops"))
			m = wire(t, m, linkFrame(testSignInURL))
			m, _ = press(m, "L")
			m = typeText(m, "4/0")
			m = change.apply(t, m)
			if view := shown(m); !m.signInOpen() || !strings.Contains(view, change.view) {
				t.Fatalf("the panel must stay and say what happened:\n%s", view)
			}
			if m.login.code.Value() != "" {
				t.Fatal("part of the old code is still held")
			}
			for _, key := range []string{"1", "a", "d", "A", "enter", "a"} {
				m, _ = press(m, key)
			}
			if got := decisions(written(sent)); len(got) != 0 || m.armDecision != "" || len(m.reqs) != 1 {
				t.Fatalf("a key of the code decided a request: %v armed=%q", got, m.armDecision)
			}
			m, _ = press(m, "esc")
			if m.signInOpen() {
				t.Fatal("esc did not close the panel")
			}
			m, _ = pressNow(m, "a")
			if got := decisions(written(sent)); len(got) != 0 {
				t.Fatalf("the key right after esc decided a request: %v", got)
			}
			m, _ = press(m, "a")
			if got := decisions(written(sent)); len(got) != 1 {
				t.Fatalf("approving must work again after esc: %v", got)
			}
		})
	}
}
