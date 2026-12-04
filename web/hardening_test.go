package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestReadJSONRejectsTrailingData(t *testing.T) {
	for _, body := range []string{
		`{"id":41} {"id":99}`,
		`{"id":41} trailing`,
		`{"id":41}{"id":99}`,
		`{"id":41} 7`,
		`{"id":41}]`,
	} {
		var into struct {
			ID int `json:"id"`
		}
		rec := httptest.NewRecorder()
		if readJSON(rec, httptest.NewRequest("POST", "/x", strings.NewReader(body)), &into) || rec.Code != http.StatusBadRequest {
			t.Fatalf("%q was accepted", body)
		}
	}
	var into struct {
		ID int `json:"id"`
	}
	if !readJSON(httptest.NewRecorder(), httptest.NewRequest("POST", "/x", strings.NewReader("{\"id\":41}\n  \n")), &into) || into.ID != 41 {
		t.Fatal("trailing whitespace is fine")
	}
}

func TestTrailingJSONNeverReachesTheBroker(t *testing.T) {
	fx := newFixture(t)
	fx.addPending(fullAdd(fx, 41))
	body := []byte(`{"id":41,"fingerprint":"` + fx.fp(41) + `"} {"id":99}`)
	if rec := fx.post("/api/deny", body, fx.phoneCookie()); rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d", rec.Code)
	}
	fx.barrier()
	if len(fx.fb.decisions()) != 0 {
		t.Fatal("a frame was sent for a malformed body")
	}
}

func TestAuthKeyIsTakenFromTheEnvironmentAndScrubbed(t *testing.T) {
	env := map[string]string{"TS_AUTHKEY": "tskey-auth-aaa", "TS_AUTH_KEY": "tskey-auth-bbb", "OTHER": "x"}
	unset := func(k string) error { delete(env, k); return nil }
	if got := takeAuthKey(func(k string) string { return env[k] }, unset); got != "tskey-auth-aaa" {
		t.Fatalf("key %q", got)
	}
	if _, ok := env["TS_AUTHKEY"]; ok {
		t.Fatal("TS_AUTHKEY left in the environment")
	}
	if _, ok := env["TS_AUTH_KEY"]; ok {
		t.Fatal("TS_AUTH_KEY left in the environment")
	}
	if env["OTHER"] != "x" {
		t.Fatal("unrelated variable was touched")
	}
	env = map[string]string{"TS_AUTH_KEY": "tskey-auth-ccc"}
	if got := takeAuthKey(func(k string) string { return env[k] }, unset); got != "tskey-auth-ccc" || len(env) != 0 {
		t.Fatalf("fallback name: %q %v", got, env)
	}
	if got := takeAuthKey(func(string) string { return "" }, unset); got != "" {
		t.Fatalf("no key set: %q", got)
	}
}

func TestLogUploadIsOffUnlessTheOperatorChoosesOtherwise(t *testing.T) {
	env := map[string]string{}
	set := func(k, v string) error { env[k] = v; return nil }
	disableLogUpload(func(k string) string { return env[k] }, set)
	if env["TS_NO_LOGS_NO_SUPPORT"] != "true" {
		t.Fatalf("env %v", env)
	}
	env = map[string]string{"TS_NO_LOGS_NO_SUPPORT": "false"}
	disableLogUpload(func(k string) string { return env[k] }, set)
	if env["TS_NO_LOGS_NO_SUPPORT"] != "false" {
		t.Fatal("an explicit operator choice was overridden")
	}
}

func TestEnrollCodeUsesRejectionSampling(t *testing.T) {
	entropy := bytes.NewReader([]byte{250, 255, 240, 0, 29, 30, 239, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13})
	got, err := randomCodeChars(4, entropy)
	if err != nil {
		t.Fatal(err)
	}
	want := string([]byte{enrollAlphabet[0], enrollAlphabet[29], enrollAlphabet[0], enrollAlphabet[29]})
	if got != want {
		t.Fatalf("got %q want %q: bytes at or above 240 must be skipped, not wrapped", got, want)
	}
	if _, err := randomCodeChars(4, bytes.NewReader([]byte{1})); err == nil {
		t.Fatal("a short entropy source must be an error")
	}
	if 256%len(enrollAlphabet) == 0 {
		t.Fatal("alphabet divides 256; sampling check is moot")
	}
}

func TestLabelsAreTruncatedByRuneNotByte(t *testing.T) {
	fx := newFixture(t)
	long := strings.Repeat("é", labelLimit+10) + "\u202e"
	sc, err := fx.creds.Add(newSoftAuthenticatorCredential(t), long)
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(sc.Label) || utf8.RuneCountInString(sc.Label) != labelLimit {
		t.Fatalf("label %q (%d runes)", sc.Label, utf8.RuneCountInString(sc.Label))
	}
}

func TestReUnlockRevokesThePresentedSession(t *testing.T) {
	fx := newFixture(t)
	auth := fx.enrolled(phoneAddr)
	_, first := fx.unlock(auth, phoneAddr, flagUV)
	oldCookie := cookieNamed(first, "__Host-bw").Value
	begin := fx.post("/api/auth/login/begin", map[string]any{}, withCookie(oldCookie))
	second := fx.post("/api/auth/login/finish", auth.assert(t, begin.Body.Bytes(), flagUP|flagUV, testOrigin), withCookie(oldCookie))
	if second.Code != http.StatusOK {
		t.Fatalf("re-unlock %d %s", second.Code, second.Body)
	}
	newCookie := cookieNamed(second, "__Host-bw").Value
	if newCookie == oldCookie {
		t.Fatal("session id was reused")
	}
	if rec := fx.get("/api/state", withCookie(oldCookie)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("the presented session survived re-unlock: %d", rec.Code)
	}
	if rec := fx.get("/api/state", withCookie(newCookie)); rec.Code != http.StatusOK {
		t.Fatalf("new session refused: %d", rec.Code)
	}
}
