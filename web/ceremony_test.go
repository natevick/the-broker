package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func (fx *fixture) loginBegin(node string) []byte {
	fx.t.Helper()
	rec := fx.post("/api/auth/login/begin", map[string]any{}, withNode(node))
	if rec.Code != http.StatusOK {
		fx.t.Fatalf("login begin: %d %s", rec.Code, rec.Body)
	}
	return rec.Body.Bytes()
}

func (fx *fixture) loginFinish(auth *softAuthenticator, begin []byte, node string) *httptest.ResponseRecorder {
	fx.t.Helper()
	return fx.post("/api/auth/login/finish", auth.assert(fx.t, begin, flagUP|flagUV, testOrigin), withNode(node))
}

func TestTwoLoginBeginsThenFinishingTheFirstSucceeds(t *testing.T) {
	fx := newFixture(t)
	auth := fx.enrolled(phoneAddr)
	first := fx.loginBegin(phoneAddr)
	second := fx.loginBegin(phoneAddr)
	if rec := fx.loginFinish(auth, first, phoneAddr); rec.Code != http.StatusOK {
		t.Fatalf("the first begin's assertion: %d %s", rec.Code, rec.Body)
	}
	if rec := fx.loginFinish(auth, second, phoneAddr); rec.Code != http.StatusOK {
		t.Fatalf("finishing the first consumed the second ceremony: %d %s", rec.Code, rec.Body)
	}
}

func TestAConsumedLoginCeremonyCannotBeReplayed(t *testing.T) {
	fx := newFixture(t)
	auth := fx.enrolled(phoneAddr)
	begin := fx.loginBegin(phoneAddr)
	assertion := auth.assert(t, begin, flagUP|flagUV, testOrigin)
	if rec := fx.post("/api/auth/login/finish", assertion, withNode(phoneAddr)); rec.Code != http.StatusOK {
		t.Fatalf("first finish: %d %s", rec.Code, rec.Body)
	}
	rec := fx.post("/api/auth/login/finish", assertion, withNode(phoneAddr))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), errCeremonyGone) {
		t.Fatalf("replay: %d %s", rec.Code, rec.Body)
	}
}

func TestLoginCeremoniesAreCappedAtFourPerNodeAndTheOldestIsEvicted(t *testing.T) {
	fx := newFixture(t)
	auth := fx.enrolled(phoneAddr)
	var begins [][]byte
	for i := 0; i < maxLiveCeremonies+1; i++ {
		begins = append(begins, fx.loginBegin(phoneAddr))
	}
	if rec := fx.loginFinish(auth, begins[0], phoneAddr); rec.Code != http.StatusBadRequest {
		t.Fatalf("the evicted ceremony finished: %d", rec.Code)
	}
	for _, begin := range begins[1:] {
		if rec := fx.loginFinish(auth, begin, phoneAddr); rec.Code != http.StatusOK {
			t.Fatalf("a live ceremony was lost: %d %s", rec.Code, rec.Body)
		}
	}
}

func TestALoginCeremonyBelongsToTheNodeThatBeganIt(t *testing.T) {
	fx := newFixture(t)
	auth := fx.enrolled(phoneAddr)
	begin := fx.loginBegin(phoneAddr)
	if rec := fx.loginFinish(auth, begin, tabletAddr); rec.Code != http.StatusBadRequest {
		t.Fatalf("another node finished the ceremony: %d %s", rec.Code, rec.Body)
	}
	if rec := fx.loginFinish(auth, begin, phoneAddr); rec.Code != http.StatusOK {
		t.Fatalf("the owning node lost its ceremony to a foreign finish: %d %s", rec.Code, rec.Body)
	}
}

func TestAnExpiredLoginCeremonyIsGone(t *testing.T) {
	fx := newFixture(t)
	auth := fx.enrolled(phoneAddr)
	begin := fx.loginBegin(phoneAddr)
	fx.clock.Advance(ceremonyTTL + time.Second)
	rec := fx.loginFinish(auth, begin, phoneAddr)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), errCeremonyGone) {
		t.Fatalf("expired: %d %s", rec.Code, rec.Body)
	}
}

func TestClientErrorIsLoggedAtWarnWithTheNodeAndNothingElse(t *testing.T) {
	fx := newFixture(t)
	body := map[string]string{"phase": "login", "name": "NotAllowedError", "message": strings.Repeat("x", 500)}
	rec := fx.post("/api/auth/client-error", body, withNode(phoneAddr), withHeader("User-Agent", "SECRET-UA"))
	if rec.Code != http.StatusOK {
		t.Fatalf("report: %d %s", rec.Code, rec.Body)
	}
	logs := fx.logs.String()
	containsAll(t, logs, "level=WARN", "passkey client error", "node=nPHONE", "phase=login", "name=NotAllowedError", "message="+strings.Repeat("x", clientErrorMessage))
	if strings.Contains(logs, strings.Repeat("x", clientErrorMessage+1)) || strings.Contains(logs, "SECRET-UA") {
		t.Fatalf("log holds more than the capped message: %s", logs)
	}
}

func TestClientErrorLogsWhetherTheOptionsWerePrefetched(t *testing.T) {
	fx := newFixture(t)
	for prefetched, want := range map[bool]string{true: "prefetched=true", false: "prefetched=false"} {
		body := map[string]any{"phase": "input", "name": "NotAllowedError", "message": "m", "prefetched": prefetched}
		if rec := fx.post("/api/auth/client-error", body, withNode(phoneAddr)); rec.Code != http.StatusOK {
			t.Fatalf("report with prefetched=%v: %d %s", prefetched, rec.Code, rec.Body)
		}
		containsAll(t, fx.logs.String(), want)
	}
	if rec := fx.post("/api/auth/client-error", map[string]any{"phase": "input", "name": "n", "message": "m", "prefetched": "yes"}, withNode(phoneAddr)); rec.Code != http.StatusBadRequest {
		t.Fatalf("a non-boolean prefetched flag: %d", rec.Code)
	}
}

func TestClientErrorStripsNewlinesAndEscapeCodesFromWhatItLogs(t *testing.T) {
	fx := newFixture(t)
	body := map[string]string{"phase": "login", "name": "Not\nAllowed\x1b[2J", "message": "a\nlevel=ERROR msg=forged\x1b[31mred"}
	if rec := fx.post("/api/auth/client-error", body, withNode(phoneAddr)); rec.Code != http.StatusOK {
		t.Fatalf("report: %d %s", rec.Code, rec.Body)
	}
	logs := fx.logs.String()
	if strings.Contains(logs, "\x1b") || strings.Contains(logs, "\\x1b") {
		t.Fatalf("an escape code reached the log: %q", logs)
	}
	containsAll(t, logs, `name=NotAllowed[2J`, `message="alevel=ERROR msg=forged[31mred"`)
	if strings.Contains(logs, "\\nlevel=ERROR") {
		t.Fatalf("a newline forged a log line: %q", logs)
	}
}

func TestAConcurrentEnrollBeginKeepsEachCeremonysCodeAndLabel(t *testing.T) {
	fx := newFixture(t)
	code, _, _ := fx.codes.Issue()
	beginA := fx.post("/api/enroll/begin", map[string]string{"code": code, "label": "first"}, withNode(phoneAddr))
	beginB := fx.post("/api/enroll/begin", map[string]string{"code": code, "label": "second"}, withNode(phoneAddr))
	if beginA.Code != http.StatusOK || beginB.Code != http.StatusOK {
		t.Fatalf("begins: %d %d", beginA.Code, beginB.Code)
	}
	auth := newSoftAuthenticator(t)
	if rec := fx.post("/api/enroll/finish", auth.register(t, beginB.Body.Bytes(), flagUP|flagUV, testOrigin), withNode(phoneAddr)); rec.Code != http.StatusOK {
		t.Fatalf("finishing the second begin first: %d %s", rec.Code, rec.Body)
	}
	if list := fx.creds.List(); len(list) != 1 || list[0].Label != "second" {
		t.Fatalf("stored %+v, want one credential labelled second", list)
	}
	other := newSoftAuthenticator(t)
	if rec := fx.post("/api/enroll/finish", other.register(t, beginA.Body.Bytes(), flagUP|flagUV, testOrigin), withNode(phoneAddr)); rec.Code != http.StatusForbidden {
		t.Fatalf("the first begin finished with a spent code: %d", rec.Code)
	}
	if fx.creds.Count() != 1 {
		t.Fatalf("%d credentials stored", fx.creds.Count())
	}
}

func TestALoginFinishCarryingAnEnrollChallengeDoesNotConsumeTheEnrollCeremony(t *testing.T) {
	fx := newFixture(t)
	auth := fx.enrolled(phoneAddr)
	code, _, _ := fx.codes.Issue()
	enrollBegin := fx.post("/api/enroll/begin", map[string]string{"code": code, "label": "again"}, withNode(tabletAddr))
	if enrollBegin.Code != http.StatusOK {
		t.Fatalf("begin: %d %s", enrollBegin.Code, enrollBegin.Body)
	}
	if rec := fx.post("/api/auth/login/finish", auth.assert(t, enrollBegin.Body.Bytes(), flagUP|flagUV, testOrigin), withNode(tabletAddr)); rec.Code != http.StatusBadRequest {
		t.Fatalf("login finish with an enroll challenge: %d", rec.Code)
	}
	second := newSoftAuthenticator(t)
	if rec := fx.post("/api/enroll/finish", second.register(t, enrollBegin.Body.Bytes(), flagUP|flagUV, testOrigin), withNode(tabletAddr)); rec.Code != http.StatusOK {
		t.Fatalf("the enroll ceremony was eaten by the wrong finish: %d %s", rec.Code, rec.Body)
	}
}

func TestClientErrorIsRefusedForBadPhasesForgeriesAndFloods(t *testing.T) {
	fx := newFixture(t)
	good := map[string]string{"phase": "input", "name": "AbortError", "message": "m"}
	if rec := fx.post("/api/auth/client-error", map[string]string{"phase": "other", "name": "n", "message": "m"}, withNode(phoneAddr)); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown phase: %d", rec.Code)
	}
	if rec := fx.post("/api/auth/client-error", good, withNode(phoneAddr), withoutHeader("X-Broker-Web")); rec.Code != http.StatusForbidden {
		t.Fatalf("no request header: %d", rec.Code)
	}
	if rec := fx.post("/api/auth/client-error", good, withNode(phoneAddr), withHeader("Origin", "https://evil.example")); rec.Code != http.StatusForbidden {
		t.Fatalf("foreign origin: %d", rec.Code)
	}
	if rec := fx.post("/api/auth/client-error", good, withNode(hostAddr)); rec.Code != http.StatusForbidden {
		t.Fatalf("the host box passed the gate: %d", rec.Code)
	}
	for i := 0; i < clientErrorLimit-1; i++ {
		if rec := fx.post("/api/auth/client-error", good, withNode(phoneAddr)); rec.Code != http.StatusOK {
			t.Fatalf("report %d: %d", i, rec.Code)
		}
	}
	if rec := fx.post("/api/auth/client-error", good, withNode(phoneAddr)); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("flood: %d", rec.Code)
	}
	if rec := fx.post("/api/auth/client-error", good, withNode(tabletAddr)); rec.Code != http.StatusOK {
		t.Fatalf("one node's flood blocked another: %d", rec.Code)
	}
}
