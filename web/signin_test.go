package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	signInURL  = "https://accounts.google.com/o/oauth2/auth?response_type=code&client_id=fake&state=s1"
	signInCode = "4/0AbCdEf-SIGNINCODE_marker"
	signInPath = "/api/gcp/login/code"
)

func signInFrame(id, url string) map[string]any {
	frame := deviceFrame(id, url, "")
	frame["session"], frame["kind"] = "gcp", "gcp-login"
	return frame
}

func answerSignIn(ok bool, errText string) func(*fakeBroker, map[string]any) {
	return func(f *fakeBroker, frame map[string]any) {
		if frame["type"] != "gcp.login.code" {
			return
		}
		res := map[string]any{"type": "gcp.login.result", "op": "code", "ref": frame["ref"], "ok": ok}
		if !ok {
			res["error"] = errText
		}
		f.send(res)
	}
}

func assertNoSignInCode(t *testing.T, fx *fixture, rec *httptest.ResponseRecorder) {
	t.Helper()
	state, err := json.Marshal(fx.broker.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	push, err := json.Marshal(fx.broker.PushState())
	if err != nil {
		t.Fatal(err)
	}
	for label, text := range map[string]string{"log": fx.logs.String(), "response": rec.Body.String(), "snapshot": string(state), "push state": string(push)} {
		if strings.Contains(text, "SIGNINCODE") {
			t.Errorf("the %s carries the code: %s", label, text)
		}
	}
}

func TestTheSignInCodeGoesToTheBrokerAndNowhereElse(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerSignIn(true, ""))
	fx.pushAlerts(nil, signInFrame("gl7", signInURL))
	cookie := fx.phoneCookie()
	rec := fx.post(signInPath, map[string]any{"id": "gl7", "code": "  " + signInCode + " \n"}, cookie)
	if rec.Code != http.StatusOK || decodeBody(t, rec)["ok"] != true {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	frames := fx.fb.framesOfType("gcp.login.code")
	if len(frames) != 1 || frames[0]["code"] != signInCode || frames[0]["ref"] == nil {
		t.Fatalf("frames %v", frames)
	}
	if logs := fx.logs.String(); !strings.Contains(logs, "action=gcp.login.code") || !strings.Contains(logs, "signin=gl7") {
		t.Errorf("the action is not logged: %s", logs)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("the answer is cacheable")
	}
	assertNoSignInCode(t, fx, rec)
}

func TestARefusedSignInCodeIsRelayedWithoutControlCharactersOrTheCode(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerSignIn(false, "the verification code is not in the expected form\x1b[31m\u202e"))
	fx.pushAlerts(nil, signInFrame("gl7", signInURL))
	rec := fx.post(signInPath, map[string]any{"id": "gl7", "code": signInCode}, fx.phoneCookie())
	got, _ := decodeBody(t, rec)["error"].(string)
	if rec.Code != http.StatusUnprocessableEntity || !strings.HasPrefix(got, "the verification code is not in the expected form") || strings.ContainsAny(got, "\x1b\u202e") {
		t.Fatalf("%d %q", rec.Code, got)
	}
	assertNoSignInCode(t, fx, rec)
}

func TestTheSignInCodeRouteKeepsTheChecksOfEveryOtherAction(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerSignIn(true, ""))
	fx.pushAlerts(nil, signInFrame("gl7", signInURL), deviceFrame("dc1", "https://device.sso.us-east-1.amazonaws.com/", "WXYZ-ABCD"))
	cookie := fx.phoneCookie()
	body := map[string]any{"id": "gl7", "code": signInCode}
	for name, c := range map[string]struct {
		body any
		opts []reqOpt
		want int
	}{
		"no session":          {body, nil, http.StatusUnauthorized},
		"no request header":   {body, []reqOpt{cookie, withHeader("X-Broker-Web", "")}, http.StatusForbidden},
		"another origin":      {body, []reqOpt{cookie, withHeader("Origin", "https://evil.example")}, http.StatusForbidden},
		"cross-site":          {body, []reqOpt{cookie, withHeader("Sec-Fetch-Site", "cross-site")}, http.StatusForbidden},
		"unlisted sign-in":    {map[string]any{"id": "gl8", "code": signInCode}, []reqOpt{cookie}, http.StatusConflict},
		"an AWS device code":  {map[string]any{"id": "dc1", "code": signInCode}, []reqOpt{cookie}, http.StatusConflict},
		"no code":             {map[string]any{"id": "gl7", "code": "   "}, []reqOpt{cookie}, http.StatusBadRequest},
		"an overlong code":    {map[string]any{"id": "gl7", "code": "SIGNINCODE" + strings.Repeat("a", 503)}, []reqOpt{cookie}, http.StatusBadRequest},
		"an unknown field":    {map[string]any{"id": "gl7", "code": signInCode, "extra": 1}, []reqOpt{cookie}, http.StatusBadRequest},
		"the code in the URL": {nil, []reqOpt{cookie}, http.StatusBadRequest},
	} {
		rec := fx.post(signInPath, c.body, c.opts...)
		if rec.Code != c.want {
			t.Errorf("%s: %d want %d %s", name, rec.Code, c.want, rec.Body)
		}
		assertNoSignInCode(t, fx, rec)
	}
	if rec := fx.get(signInPath+"?id=gl7", cookie); rec.Code == http.StatusOK {
		t.Errorf("a GET was served: %d", rec.Code)
	}
	if frames := fx.fb.framesOfType("gcp.login.code"); len(frames) != 0 {
		t.Fatalf("a refused request reached the broker: %v", frames)
	}
}

func TestASignInLinkIsALinkOnlyWhenItIsGooglesSignInHost(t *testing.T) {
	fx := newFixture(t)
	urls := []string{
		signInURL,
		"http://accounts.google.com/o/oauth2/auth",
		"https://accounts.google.com.evil.example/o",
		"https://evil.example/accounts.google.com",
		"https://user@accounts.google.com/o",
		"https://device.sso.us-east-1.amazonaws.com/",
	}
	var frames []map[string]any
	for i, u := range urls {
		frames = append(frames, signInFrame("gl"+string(rune('a'+i)), u))
	}
	aws := deviceFrame("dc1", signInURL, "WXYZ-ABCD")
	fx.pushAlerts(nil, append(frames, aws)...)
	codes := fx.broker.Snapshot().DeviceCodes
	if len(codes) != len(urls)+1 {
		t.Fatalf("%+v", codes)
	}
	for i, c := range codes[:len(urls)] {
		if c.Kind != "gcp-login" || c.Link != (i == 0) {
			t.Errorf("%s: kind %q link %v", c.URL, c.Kind, c.Link)
		}
	}
	if last := codes[len(urls)]; last.Link || last.Kind != "" {
		t.Errorf("a Google link under an AWS code must not be a link: %+v", last)
	}
}

func TestASignInPushCarriesOnlyTheTypeAndID(t *testing.T) {
	fx := newFixture(t)
	auth := fx.enrolled(phoneAddr)
	p256dh, authKey := testSubscriptionKeys(t)
	if err := fx.push.Add(credID(auth.credID), "nPHONE", "https://fcm.googleapis.com/fcm/send/signin-device", p256dh, authKey); err != nil {
		t.Fatal(err)
	}
	fx.pushAlerts([]map[string]any{})
	fx.notifier.Poll(t.Context())
	fx.pushAlerts(nil, signInFrame("gl7", signInURL))
	fx.notifier.Poll(t.Context())
	calls := fx.sender.sent()
	if len(calls) != 1 {
		t.Fatalf("%d pushes", len(calls))
	}
	var got PushPayload
	if err := json.Unmarshal(calls[0].payload, &got); err != nil || got != (PushPayload{Type: pushDeviceCode, ID: "gl7"}) {
		t.Fatalf("%s", calls[0].payload)
	}
	if strings.Contains(string(calls[0].payload), "google") {
		t.Fatalf("the push carries the link: %s", calls[0].payload)
	}
}

func TestEveryRedrawThatCanRemoveTheCodeFieldGoesThroughKeepFocus(t *testing.T) {
	app := staticFiles(t, ".js")["app.js"]
	for _, want := range []string{
		"keepFocus(focusedCodeInput, () => buildActivityPanel(panel, rebuild), codeFieldGone);",
		"keepFocus(focusedCodeInput, paintActivityList, codeFieldGone);",
	} {
		if strings.Count(app, want) != 1 {
			t.Errorf("app.js must redraw through %s, or a key of the code is read as a shortcut", want)
		}
	}
	for name, want := range map[string]int{"buildActivityPanel(": 2, "paintActivityList": 2} {
		if got := strings.Count(app, name); got != want {
			t.Errorf("%s appears %d times, want %d: its definition and the call inside keepFocus", name, got, want)
		}
	}
}
