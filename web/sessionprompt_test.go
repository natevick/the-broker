package main

import (
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func promptBodyFor(overrides map[string]any) map[string]any {
	body := map[string]any{"machine": "local", "pane": "w1:p1", "prompt": "agent alert ab12cd34ef (2026-11-26 09:05, caller: unknown):\n\nDeploy failed", "alertId": "ab12cd34ef"}
	for k, v := range overrides {
		body[k] = v
	}
	return body
}

func (tf *termFixture) promptSession(overrides map[string]any, opts ...reqOpt) (int, map[string]any) {
	tf.t.Helper()
	opts = append([]reqOpt{withCookie(tf.cookie)}, opts...)
	rec := tf.post("/api/sessions/prompt", promptBodyFor(overrides), opts...)
	return rec.Code, decodeBody(tf.t, rec)
}

func newPromptFixture(t *testing.T) *termFixture {
	t.Helper()
	src := newFakePaneSource("agent")
	src.set("", pane("w1:p1", "claude", "working"), pane("w1:p2", "grok", "idle"), pane("w3:p1", "", "idle"), pane("w4:p1", "broker-approve", "idle"))
	src.set("agent", pane("w1:p1", "claude", "blocked"), pane("w2:p1", "codex", "idle"), pane("w5:p1", "claude", "unknown"))
	tf := newTermFixtureWith(t, src)
	tf.grantInput()
	return tf
}

func TestPromptSessionRunsAgentPromptWithFixedArgv(t *testing.T) {
	tf := newPromptFixture(t)
	message := "agent alert ab12cd34ef (2026-11-26 09:05, caller: unknown):\n\nDeploy failed"
	if code, body := tf.promptSession(nil); code != http.StatusOK || body["ok"] != true || body["machine"] != "" || body["pane"] != "w1:p1" {
		t.Fatalf("%d %v", code, body)
	}
	if code, body := tf.promptSession(map[string]any{"machine": "agent", "pane": "w2:p1"}); code != http.StatusOK || body["machine"] != "agent" {
		t.Fatalf("%d %v", code, body)
	}
	want := [][]string{
		{"agent", "prompt", "w1:p1", message},
		{"--machine", "agent", "agent", "prompt", "w2:p1", message},
	}
	if got := tf.argvs(); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("argv\n got %q\nwant %q", got, want)
	}
}

func TestPromptSessionTrimsAndPassesHostileTextAsOneArgument(t *testing.T) {
	tf := newPromptFixture(t)
	prompt := "--wait\n$(touch pwned); rm -rf / `id` 'x' \"y\""
	if code, body := tf.promptSession(map[string]any{"prompt": "  \n" + prompt + "\n\n "}); code != http.StatusOK {
		t.Fatalf("%d %v", code, body)
	}
	got := tf.argvs()
	if len(got) != 1 || len(got[0]) != 4 || got[0][3] != prompt {
		t.Fatalf("argv %q", got)
	}
}

func TestPromptSessionNeedsTheInputGrant(t *testing.T) {
	tf := newTermFixture(t)
	if code, body := tf.promptSession(nil); code != http.StatusConflict || body["inputRequired"] != true {
		t.Fatalf("%d %v", code, body)
	}
	if len(tf.argvs()) != 0 {
		t.Fatalf("herdr ran without the grant: %q", tf.argvs())
	}
	if rec := tf.post("/api/sessions/prompt", promptBodyFor(nil), withCookie("nope")); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: %d", rec.Code)
	}
	tf.grantInput()
	if rec := tf.post("/api/sessions/prompt", promptBodyFor(nil), withCookie(tf.cookie), withoutHeader("X-Broker-Web")); rec.Code != http.StatusForbidden {
		t.Fatalf("forged request: %d", rec.Code)
	}
	if len(tf.argvs()) != 0 {
		t.Fatalf("herdr ran for a refused request: %q", tf.argvs())
	}
}

func TestPromptSessionIsUnavailableWithoutTerminals(t *testing.T) {
	fx := newFixture(t)
	if rec := fx.post("/api/sessions/prompt", promptBodyFor(nil), fx.phoneCookie()); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestPromptSessionRefusesAPaneThatIsNotAListedRunningAgent(t *testing.T) {
	tf := newPromptFixture(t)
	for name, c := range map[string]struct {
		overrides map[string]any
		status    int
	}{
		"pane the server does not list":   {map[string]any{"pane": "w9:p9"}, http.StatusNotFound},
		"pane listed on another machine":  {map[string]any{"pane": "w2:p1"}, http.StatusNotFound},
		"plain shell pane":                {map[string]any{"pane": "w3:p1"}, http.StatusUnprocessableEntity},
		"agent kind off the allowed list": {map[string]any{"pane": "w1:p2"}, http.StatusUnprocessableEntity},
		"the approval terminal":           {map[string]any{"pane": "w4:p1"}, http.StatusUnprocessableEntity},
		"agent waiting on a prompt":       {map[string]any{"machine": "agent", "pane": "w1:p1"}, http.StatusUnprocessableEntity},
		"agent in an unknown state":       {map[string]any{"machine": "agent", "pane": "w5:p1"}, http.StatusUnprocessableEntity},
		"client claims it is an agent":    {map[string]any{"pane": "w3:p1", "kind": "claude", "state": "idle"}, http.StatusBadRequest},
	} {
		if code, body := tf.promptSession(c.overrides); code != c.status || body["ok"] != false {
			t.Errorf("%s: %d %v", name, code, body)
		}
	}
	if len(tf.argvs()) != 0 {
		t.Fatalf("herdr ran: %q", tf.argvs())
	}
}

func TestPromptSessionChecksTheListingAfresh(t *testing.T) {
	tf := newPromptFixture(t)
	tf.app.panes.Get(t.Context())
	tf.src.set("", pane("w1:p1", "", "idle"))
	if code, body := tf.promptSession(nil); code != http.StatusUnprocessableEntity {
		t.Fatalf("a pane that stopped being an agent was still a target: %d %v", code, body)
	}
	if len(tf.argvs()) != 0 {
		t.Fatalf("herdr ran: %q", tf.argvs())
	}
}

func TestPromptSessionRefusesBadInputBeforeRunningHerdr(t *testing.T) {
	tf := newPromptFixture(t)
	for name, body := range map[string]map[string]any{
		"empty message":       promptBodyFor(map[string]any{"prompt": ""}),
		"blank message":       promptBodyFor(map[string]any{"prompt": " \n\t "}),
		"control character":   promptBodyFor(map[string]any{"prompt": "hi\x1b[31m"}),
		"too long":            promptBodyFor(map[string]any{"prompt": strings.Repeat("a", promptMax+1)}),
		"unknown machine":     promptBodyFor(map[string]any{"machine": "evil"}),
		"omitted machine":     {"pane": "w1:p1", "prompt": "hi", "alertId": "x"},
		"null machine":        promptBodyFor(map[string]any{"machine": nil}),
		"option as pane":      promptBodyFor(map[string]any{"pane": "--machine"}),
		"empty pane":          promptBodyFor(map[string]any{"pane": ""}),
		"control in alert id": promptBodyFor(map[string]any{"alertId": "a\nb"}),
		"alert id too long":   promptBodyFor(map[string]any{"alertId": strings.Repeat("a", alertIDMax+1)}),
		"unknown field":       promptBodyFor(map[string]any{"extra": "x"}),
	} {
		if rec := tf.post("/api/sessions/prompt", body, withCookie(tf.cookie)); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if len(tf.argvs()) != 0 {
		t.Fatalf("herdr ran: %q", tf.argvs())
	}
}

func TestPromptSessionAcceptsTheLongestMessage(t *testing.T) {
	tf := newPromptFixture(t)
	if code, body := tf.promptSession(map[string]any{"prompt": strings.Repeat("é", promptMax)}); code != http.StatusOK {
		t.Fatalf("%d %v", code, body)
	}
}

func TestPromptSessionIsRateLimitedPerCredential(t *testing.T) {
	tf := newPromptFixture(t)
	for i := 0; i < promptSessionLimit; i++ {
		if code, body := tf.promptSession(nil); code != http.StatusOK {
			t.Fatalf("request %d: %d %v", i, code, body)
		}
	}
	before := len(tf.argvs())
	if code, _ := tf.promptSession(nil); code != http.StatusTooManyRequests {
		t.Fatalf("over the limit: %d", code)
	}
	if code, _ := tf.promptSession(map[string]any{"prompt": ""}); code != http.StatusBadRequest {
		t.Fatalf("invalid requests are refused before counting: %d", code)
	}
	if len(tf.argvs()) != before {
		t.Fatal("herdr ran over the limit")
	}
	tf.clock.Advance(promptSessionSpan + time.Minute)
	tf.cookie = tf.reunlock()
	tf.grantInput()
	if code, body := tf.promptSession(nil); code != http.StatusOK {
		t.Fatalf("after the window: %d %v", code, body)
	}
}

func TestPromptSessionHasItsOwnBudget(t *testing.T) {
	tf := newPromptFixture(t)
	for i := 0; i < promptSessionLimit; i++ {
		tf.promptSession(nil)
	}
	if code, body := tf.createSession(map[string]any{"prompt": ""}); code != http.StatusOK {
		t.Fatalf("sending messages used up the new-session budget: %d %v", code, body)
	}
}

func TestPromptSessionReportsAHerdrFailureWithoutItsStderr(t *testing.T) {
	tf := newPromptFixture(t)
	tf.dir.setEnv(tf.herdr, "BW_FAKE_STEP_FAIL=prompt", "BW_FAKE_STEP_CODE=pane_not_found")
	code, body := tf.promptSession(nil)
	if code != http.StatusBadGateway || body["ok"] != false || body["step"] != "prompt" {
		t.Fatalf("%d %v", code, body)
	}
	containsAll(t, body["error"].(string), "the message was not sent", "pane_not_found")
	if last := tf.auditLines()[len(tf.auditLines())-1]; last["result"] != "failed:prompt" || last["event"] != "session.prompt" {
		t.Fatalf("audit %v", last)
	}
}

func TestPromptSessionIsAuditedWithoutThePromptText(t *testing.T) {
	tf := newPromptFixture(t)
	if code, body := tf.promptSession(map[string]any{"machine": "agent", "pane": "w2:p1", "prompt": "the secret plan"}); code != http.StatusOK {
		t.Fatalf("%d %v", code, body)
	}
	lines := tf.auditLines()
	entry := lines[len(lines)-1]
	want := map[string]any{"event": "session.prompt", "machine": "agent", "pane": "w2:p1", "alertId": "ab12cd34ef", "promptLength": float64(15), "result": "ok", "credential": tf.cred}
	for k, v := range want {
		if entry[k] != v {
			t.Errorf("audit %s = %v, want %v (%v)", k, entry[k], v, entry)
		}
	}
	raw := tf.logs.String()
	containsAll(t, raw, "action=session.prompt", "machine=agent", "pane=w2:p1", "alertId=ab12cd34ef", "promptLength=15", "result=ok")
	if strings.Contains(raw, "secret plan") {
		t.Fatal("the prompt text reached the log")
	}
	if file, err := os.ReadFile(tf.auditPath); err != nil || strings.Contains(string(file), "secret plan") {
		t.Fatalf("the prompt text reached the audit file: %v", err)
	}
}
