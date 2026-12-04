package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

const clientBuild = "0123456789ab"

func withVia(t *testing.T, assertion []byte, via any) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(assertion, &m); err != nil {
		t.Fatal(err)
	}
	m["via"] = via
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func logLine(t *testing.T, logs, marker string) string {
	t.Helper()
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, marker) {
			return line
		}
	}
	t.Fatalf("no log line with %q in %s", marker, logs)
	return ""
}

func TestUnlockLogsTheClientBuildAndTheCeremonyPath(t *testing.T) {
	for _, via := range []string{"tap", "continue", "retry"} {
		fx := newFixture(t)
		auth := fx.enrolled(phoneAddr)
		begin := fx.post("/api/auth/login/begin", map[string]any{}, withNode(phoneAddr))
		assertion := withVia(t, auth.assert(t, begin.Body.Bytes(), flagUV|flagUP, testOrigin), via)
		if rec := fx.post("/api/auth/login/finish", assertion, withNode(phoneAddr), withHeader(buildHeader, clientBuild)); rec.Code != http.StatusOK {
			t.Fatalf("unlock via %s: %d %s", via, rec.Code, rec.Body)
		}
		containsAll(t, logLine(t, fx.logs.String(), "action=unlock"), "via="+via, "build="+clientBuild)
	}
}

func TestUnlockWithoutViaOrBuildLogsQuestionMarks(t *testing.T) {
	fx := newFixture(t)
	auth := fx.enrolled(phoneAddr)
	if _, finish := fx.unlock(auth, phoneAddr, flagUV); finish.Code != http.StatusOK {
		t.Fatalf("unlock %d", finish.Code)
	}
	containsAll(t, logLine(t, fx.logs.String(), "action=unlock"), "via=?", "build=?")
}

func TestAnInvalidViaIsRefusedBeforeTheCeremonyIsSpent(t *testing.T) {
	fx := newFixture(t)
	auth := fx.enrolled(phoneAddr)
	begin := fx.post("/api/auth/login/begin", map[string]any{}, withNode(phoneAddr))
	assertion := auth.assert(t, begin.Body.Bytes(), flagUV|flagUP, testOrigin)
	for _, bad := range []any{"push", "TAP", "", 5} {
		rec := fx.post("/api/auth/login/finish", withVia(t, assertion, bad), withNode(phoneAddr))
		if rec.Code != http.StatusBadRequest || cookieNamed(rec, sessionCookie) != nil {
			t.Fatalf("via %#v: %d %s", bad, rec.Code, rec.Body)
		}
	}
	if rec := fx.post("/api/auth/login/finish", assertion, withNode(phoneAddr)); rec.Code != http.StatusOK {
		t.Fatalf("the ceremony was spent by refused requests: %d %s", rec.Code, rec.Body)
	}
}

func TestBuildHeaderIsValidatedAndEverythingElseLogsAQuestionMark(t *testing.T) {
	fx := newFixture(t)
	cases := []struct {
		name, header, want string
	}{
		{"valid", "abcdef012345", "build=abcdef012345"},
		{"absent", "", "build=?"},
		{"uppercase", "ABCDEF012345", "build=?"},
		{"too short", "abcdef01234", "build=?"},
		{"too long", "abcdef0123456", "build=?"},
		{"not hex", "zzzzzzzzzzzz", "build=?"},
		{"log forging", "abcdef012345 level=ERROR msg=forged", "build=?"},
		{"trailing newline", "abcdef012345\n", "build=?"},
	}
	for _, tc := range cases {
		before := len(fx.logs.String())
		opts := []reqOpt{withNode(phoneAddr)}
		if tc.header != "" {
			opts = append(opts, withHeader(buildHeader, tc.header))
		}
		body := map[string]string{"phase": "login", "name": "AbortError", "message": "m"}
		if rec := fx.post("/api/auth/client-error", body, opts...); rec.Code != http.StatusOK {
			t.Fatalf("%s: report %d", tc.name, rec.Code)
		}
		line := logLine(t, fx.logs.String()[before:], "passkey client error")
		if !strings.Contains(line, tc.want) || (tc.want == "build=?" && strings.Contains(line, "build=abc")) || strings.Contains(line, "forged") {
			t.Errorf("%s: %s", tc.name, line)
		}
	}
}

func TestClientErrorLogsViaWhenKnownAndRefusesAnythingElse(t *testing.T) {
	fx := newFixture(t)
	for _, via := range []string{"tap", "continue", "retry"} {
		body := map[string]any{"phase": "input", "name": "n", "message": "m", "prefetched": true, "via": via}
		if rec := fx.post("/api/auth/client-error", body, withNode(phoneAddr)); rec.Code != http.StatusOK {
			t.Fatalf("via %s: %d", via, rec.Code)
		}
		line := logLine(t, fx.logs.String(), "via="+via)
		containsAll(t, line, "prefetched=true", "phase=input")
	}
	for _, bad := range []any{"push", "", 5, true} {
		body := map[string]any{"phase": "input", "name": "n", "message": "m", "via": bad}
		if rec := fx.post("/api/auth/client-error", body, withNode(phoneAddr)); rec.Code != http.StatusBadRequest {
			t.Errorf("via %#v accepted: %d", bad, rec.Code)
		}
	}
}

func TestTerminalLinesCarryTheClientBuild(t *testing.T) {
	tf := newTermFixture(t)
	tf.fastWatch()
	rec := tf.post("/api/terminal/ticket", tf.target("agent", "w1:p1", "view", false), withCookie(tf.cookie), withHeader(buildHeader, clientBuild))
	if rec.Code != http.StatusOK {
		t.Fatalf("ticket %d %s", rec.Code, rec.Body)
	}
	containsAll(t, logLine(t, tf.logs.String(), "action=terminal.ticket"), "machine=agent", "pane=w1:p1", "mode=view", "build="+clientBuild)
	conn := tf.mustDial(decodeBody(t, rec)["ticket"].(string))
	readUntil(t, conn, fakeOutput)
	waitFor(t, "the open line", func() bool { return strings.Contains(tf.logs.String(), "action=terminal.open") })
	containsAll(t, logLine(t, tf.logs.String(), "action=terminal.open"), "machine=agent", "pane=w1:p1", "mode=view", "build="+clientBuild)
}

func TestInputGrantLogsTheCeremonyPathAndBuild(t *testing.T) {
	tf := newTermFixture(t)
	begin := tf.post("/api/input/begin", map[string]any{}, withCookie(tf.cookie))
	assertion := withVia(t, tf.auth.assert(t, begin.Body.Bytes(), flagUV|flagUP, testOrigin), "continue")
	if rec := tf.post("/api/input/finish", assertion, withCookie(tf.cookie), withHeader(buildHeader, clientBuild)); rec.Code != http.StatusOK {
		t.Fatalf("input finish %d %s", rec.Code, rec.Body)
	}
	containsAll(t, logLine(t, tf.logs.String(), "action=input.grant"), "via=continue", "build="+clientBuild)
}

func TestAnInvalidViaDoesNotEnableTyping(t *testing.T) {
	tf := newTermFixture(t)
	begin := tf.post("/api/input/begin", map[string]any{}, withCookie(tf.cookie))
	assertion := tf.auth.assert(t, begin.Body.Bytes(), flagUV|flagUP, testOrigin)
	for _, bad := range []any{"push", "TAP", "", 5} {
		if rec := tf.post("/api/input/finish", withVia(t, assertion, bad), withCookie(tf.cookie)); rec.Code != http.StatusBadRequest {
			t.Fatalf("via %#v: %d %s", bad, rec.Code, rec.Body)
		}
	}
	if tf.sessionOf(tf.cookie).InputGranted {
		t.Fatal("a refused request granted input")
	}
	if rec := tf.post("/api/input/finish", assertion, withCookie(tf.cookie)); rec.Code != http.StatusOK {
		t.Fatalf("the ceremony was spent by refused requests: %d %s", rec.Code, rec.Body)
	}
}

func TestAStaleClientsTerminalPhaseReportIsLoggedAsInput(t *testing.T) {
	fx := newFixture(t)
	body := map[string]any{"phase": "terminal", "name": "NotAllowedError", "message": "m", "prefetched": false}
	if rec := fx.post("/api/auth/client-error", body, withNode(phoneAddr)); rec.Code != http.StatusOK {
		t.Fatalf("terminal phase refused: %d %s", rec.Code, rec.Body)
	}
	line := logLine(t, fx.logs.String(), "passkey client error")
	containsAll(t, line, "phase=input", "name=NotAllowedError")
	if strings.Contains(line, "phase=terminal") {
		t.Fatalf("the alias leaked into the log: %s", line)
	}
}

func reportedLine(t *testing.T, fx *fixture, extra map[string]any) string {
	t.Helper()
	body := map[string]any{"phase": "input", "name": "NotAllowedError", "message": "m", "prefetched": true, "via": "tap"}
	for k, v := range extra {
		body[k] = v
	}
	fx.clock.Advance(clientErrorWindow + time.Second)
	before := len(fx.logs.String())
	if rec := fx.post("/api/auth/client-error", body, withNode(phoneAddr)); rec.Code != http.StatusOK {
		t.Fatalf("report %v: %d %s", extra, rec.Code, rec.Body)
	}
	return logLine(t, fx.logs.String()[before:], "passkey client error")
}

func TestClientErrorLogsTheGestureProbeWhenItIsValid(t *testing.T) {
	fx := newFixture(t)
	line := reportedLine(t, fx, map[string]any{"elapsedMs": 37, "hasFocus": true, "visibility": "visible", "activeTag": "TEXTAREA", "userActivation": false, "fallback": "continue", "optionsAgeMs": 91234, "allowCount": 1, "allowTransports": true})
	containsAll(t, line, "elapsedMs=37", "hasFocus=true", "visibility=visible", "activeTag=TEXTAREA", "userActivation=false", "fallback=continue", "optionsAgeMs=91234", "allowCount=1", "allowTransports=true")
	line = reportedLine(t, fx, map[string]any{"elapsedMs": 0, "hasFocus": false, "visibility": "hidden", "activeTag": "BODY"})
	containsAll(t, line, "elapsedMs=0", "hasFocus=false", "visibility=hidden", "activeTag=BODY")
	if strings.Contains(line, "userActivation") || strings.Contains(line, "fallback") || strings.Contains(line, "optionsAgeMs") || strings.Contains(line, "allowCount") {
		t.Fatalf("absent fields were logged: %s", line)
	}
}

func TestClientErrorWithoutTheProbeLogsNoProbeFields(t *testing.T) {
	fx := newFixture(t)
	line := reportedLine(t, fx, nil)
	for _, name := range []string{"elapsedMs", "hasFocus", "visibility", "activeTag", "userActivation", "fallback", "optionsAgeMs", "allowCount", "allowTransports"} {
		if strings.Contains(line, name) {
			t.Fatalf("%s logged without being sent: %s", name, line)
		}
	}
}

func TestClientErrorProbeValuesOutOfRangeOrTheWrongTypeBecomeAQuestionMark(t *testing.T) {
	cases := []struct {
		field string
		bad   []any
	}{
		{"elapsedMs", []any{-1, 600001, 1.5, "12", true, 1e12, []int{1}}},
		{"hasFocus", []any{"true", 1, 0, "yes"}},
		{"visibility", []any{"prerender", "VISIBLE", "", 3, true}},
		{"activeTag", []any{"textarea", "TEXT AREA", "ABCDEFGHIJKLMNOPQ", "DIV1", "A\nlevel=ERROR", "MY-EL", "", 7}},
		{"userActivation", []any{"false", 1}},
		{"fallback", []any{"tap", "", 1, true}},
		{"optionsAgeMs", []any{-1, 600001, 1.5, "100", true, 1e12}},
		{"allowCount", []any{-1, 17, 0.5, "1", true, 1e9}},
		{"allowTransports", []any{"true", 1, 0, []bool{true}}},
	}
	fx := newFixture(t)
	for _, tc := range cases {
		for _, bad := range tc.bad {
			line := reportedLine(t, fx, map[string]any{tc.field: bad})
			if !strings.Contains(line, tc.field+"=?") || strings.Contains(line, "level=ERROR") {
				t.Errorf("%s=%#v: %s", tc.field, bad, line)
			}
		}
	}
}

func TestClientErrorProbeEdgesAreAccepted(t *testing.T) {
	fx := newFixture(t)
	containsAll(t, reportedLine(t, fx, map[string]any{"elapsedMs": 600000, "activeTag": "ABCDEFGHIJKLMNOP"}), "elapsedMs=600000", "activeTag=ABCDEFGHIJKLMNOP")
	containsAll(t, reportedLine(t, fx, map[string]any{"optionsAgeMs": 0, "allowCount": 16}), "optionsAgeMs=0", "allowCount=16")
}

func TestClientErrorStillRefusesUnknownFields(t *testing.T) {
	fx := newFixture(t)
	body := map[string]any{"phase": "input", "name": "n", "message": "m", "userAgent": "x"}
	if rec := fx.post("/api/auth/client-error", body, withNode(phoneAddr)); rec.Code != http.StatusBadRequest {
		t.Fatalf("%d", rec.Code)
	}
}
