package main

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestUnlockSetsHardenedNodeBoundCookie(t *testing.T) {
	fx := newFixture(t)
	auth := fx.enrolled(phoneAddr)
	begin, finish := fx.unlock(auth, phoneAddr, flagUV)
	if finish.Code != http.StatusOK {
		t.Fatalf("unlock %d %s", finish.Code, finish.Body)
	}
	containsAll(t, begin.Body.String(), `"userVerification":"required"`)
	c := cookieNamed(finish, "__Host-bw")
	if c == nil {
		t.Fatal("no session cookie")
	}
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Domain != "" {
		t.Fatalf("cookie flags %+v", c)
	}
	raw := finish.Header().Get("Set-Cookie")
	containsAll(t, raw, "HttpOnly", "Secure", "SameSite=Strict", "Path=/")
	if len(c.Value) < 43 {
		t.Fatalf("session id %q is shorter than 256 bits", c.Value)
	}
	sess, fault := fx.sessions.Get(c.Value, "nPHONE", false)
	if fault != faultNone || sess.CredID != b64(auth.credID) {
		t.Fatalf("session %+v fault %q", sess, fault)
	}
	if rec := fx.get("/api/state", withCookie(c.Value)); rec.Code != http.StatusOK {
		t.Fatalf("unlocked state %d", rec.Code)
	}
}

func TestUnlockRejectsAnAssertionWithoutUserVerification(t *testing.T) {
	fx := newFixture(t)
	auth := fx.enrolled(phoneAddr)
	_, finish := fx.unlock(auth, phoneAddr, 0)
	if finish.Code == http.StatusOK || cookieNamed(finish, "__Host-bw") != nil {
		t.Fatalf("assertion without UV unlocked the app: %d", finish.Code)
	}
}

func TestUnlockRefusedWhenNothingIsEnrolled(t *testing.T) {
	fx := newFixture(t)
	if rec := fx.post("/api/auth/login/begin", map[string]any{}); rec.Code != http.StatusConflict {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestCookieFromAnotherNodeIsRejectedAndBurned(t *testing.T) {
	fx := newFixture(t)
	auth := fx.enrolled(phoneAddr)
	_, finish := fx.unlock(auth, phoneAddr, flagUV)
	cookie := cookieNamed(finish, "__Host-bw").Value
	if rec := fx.get("/api/state", withCookie(cookie), withNode(tabletAddr)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("cookie replayed from another node: %d", rec.Code)
	}
	if rec := fx.get("/api/state", withCookie(cookie)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a cookie seen on another node must be revoked everywhere: %d", rec.Code)
	}
	if !strings.Contains(fx.logs.String(), "another node") {
		t.Fatal("replay was not logged")
	}
}

func TestSessionExpiresAfterOneIdleHour(t *testing.T) {
	fx := newFixture(t)
	cookie := fx.session("nPHONE")
	fx.clock.Advance(59 * time.Minute)
	if rec := fx.post("/api/ping", map[string]any{}, withCookie(cookie)); rec.Code != http.StatusOK {
		t.Fatalf("active session refused: %d", rec.Code)
	}
	fx.clock.Advance(59 * time.Minute)
	if rec := fx.post("/api/ping", map[string]any{}, withCookie(cookie)); rec.Code != http.StatusOK {
		t.Fatalf("activity must extend the idle window: %d", rec.Code)
	}
	fx.clock.Advance(time.Hour + time.Second)
	if rec := fx.get("/api/state", withCookie(cookie)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("idle session still valid: %d", rec.Code)
	}
}

func TestSessionExpiresAtTwelveHoursEvenWhenActive(t *testing.T) {
	fx := newFixture(t)
	cookie := fx.session("nPHONE")
	for elapsed := time.Duration(0); elapsed < 12*time.Hour; elapsed += 10 * time.Minute {
		fx.clock.Advance(10 * time.Minute)
		if elapsed+10*time.Minute <= 12*time.Hour {
			if rec := fx.post("/api/ping", map[string]any{}, withCookie(cookie)); rec.Code != http.StatusOK {
				t.Fatalf("session died early at %v: %d", elapsed, rec.Code)
			}
		}
	}
	fx.clock.Advance(time.Minute)
	if rec := fx.post("/api/ping", map[string]any{}, withCookie(cookie)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("session outlived the 12 hour maximum: %d", rec.Code)
	}
}

func TestEventStreamDoesNotKeepASessionAlive(t *testing.T) {
	clock := newFakeClock()
	s := newSessions(clock.Now)
	sess, _ := s.Create("c", "n")
	clock.Advance(59 * time.Minute)
	if _, fault := s.Get(sess.ID, "n", false); fault != faultNone {
		t.Fatal(fault)
	}
	clock.Advance(2 * time.Minute)
	if _, fault := s.Get(sess.ID, "n", false); fault != faultExpired {
		t.Fatalf("a non-touching read extended the session: %q", fault)
	}
}

func TestBackgroundReadsDoNotKeepASessionAliveButAPingDoes(t *testing.T) {
	fx := newFixture(t)
	poll := func(cookie string) {
		for _, path := range []string{"/api/state", "/api/sessions", "/api/about", "/api/push/status"} {
			if rec := fx.get(path, withCookie(cookie)); rec.Code == http.StatusUnauthorized {
				t.Fatalf("%s: session already gone", path)
			}
		}
		if rec := fx.get("/api/auth/status", withCookie(cookie)); rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
	}
	polling := fx.session("nPHONE")
	for i := 0; i < 5; i++ {
		fx.clock.Advance(11 * time.Minute)
		poll(polling)
	}
	fx.clock.Advance(6 * time.Minute)
	if rec := fx.get("/api/state", withCookie(polling)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a polling-only client outlived the idle hour: %d", rec.Code)
	}
	pinged := fx.session("nPHONE")
	for i := 0; i < 5; i++ {
		fx.clock.Advance(40 * time.Minute)
		poll(pinged)
		if rec := fx.post("/api/ping", map[string]any{}, withCookie(pinged)); rec.Code != http.StatusOK {
			t.Fatalf("ping %d: %d", i, rec.Code)
		}
	}
	fx.clock.Advance(sessionIdle + time.Second)
	if rec := fx.get("/api/state", withCookie(pinged)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("the session outlived its idle hour after the last ping: %d", rec.Code)
	}
}

func TestInputOptionKeepWarmDoesNotKeepASessionAlive(t *testing.T) {
	tf := newTermFixture(t)
	fx, cookie := tf.fixture, tf.cookie
	for i := 0; i < 5; i++ {
		fx.clock.Advance(11 * time.Minute)
		if rec := fx.post("/api/input/begin", map[string]any{}, withCookie(cookie)); rec.Code != http.StatusOK {
			t.Fatalf("begin %d: %d %s", i, rec.Code, rec.Body.String())
		}
	}
	fx.clock.Advance(6 * time.Minute)
	if rec := fx.get("/api/state", withCookie(cookie)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("the input keep-warm kept the session past its idle hour: %d", rec.Code)
	}
}

func TestServerRestartInvalidatesEverySession(t *testing.T) {
	fx := newFixture(t)
	cookie := fx.session("nPHONE")
	if rec := fx.get("/api/state", withCookie(cookie)); rec.Code != http.StatusOK {
		t.Fatalf("pre-restart %d", rec.Code)
	}
	restarted, err := newApp(AppDeps{
		Origin: testOrigin, RPID: testFQDN, Gate: fx.gate, Creds: fx.creds, Codes: fx.codes,
		Sessions: newSessions(fx.clock.Now), Broker: fx.broker, Push: fx.push, Clock: fx.clock.Now, Log: fx.app.log,
	})
	if err != nil {
		t.Fatal(err)
	}
	fx.handler = restarted.Handler()
	if rec := fx.get("/api/state", withCookie(cookie)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a session survived a restart: %d", rec.Code)
	}
}

func TestLockRevokesTheSession(t *testing.T) {
	fx := newFixture(t)
	cookie := fx.session("nPHONE")
	rec := fx.post("/api/lock", map[string]any{}, withCookie(cookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("lock %d", rec.Code)
	}
	if c := cookieNamed(rec, "__Host-bw"); c == nil || c.MaxAge >= 0 {
		t.Fatalf("cookie not cleared %+v", c)
	}
	if rec := fx.get("/api/state", withCookie(cookie)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("locked session still valid: %d", rec.Code)
	}
}

func TestFailedUnlocksAreRateLimitedPerNode(t *testing.T) {
	fx := newFixture(t)
	fx.enrolled(phoneAddr)
	stranger := newSoftAuthenticator(t)
	for i := 0; i < failureLimit; i++ {
		_, finish := fx.unlock(stranger, phoneAddr, flagUV)
		if finish == nil || finish.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %v", i, finish)
		}
	}
	if rec := fx.post("/api/auth/login/begin", map[string]any{}); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("limited node status %d", rec.Code)
	}
	if rec := fx.post("/api/auth/login/begin", map[string]any{}, withNode(tabletAddr)); rec.Code != http.StatusOK {
		t.Fatalf("another node must not be limited: %d", rec.Code)
	}
	fx.clock.Advance(failureWindow + time.Second)
	if rec := fx.post("/api/auth/login/begin", map[string]any{}); rec.Code != http.StatusOK {
		t.Fatalf("limit must lift after the window: %d", rec.Code)
	}
}

func TestSessionRequiredForEveryDataRoute(t *testing.T) {
	fx := newFixture(t)
	for _, path := range []string{"/api/state", "/api/events"} {
		if rec := fx.get(path); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s without a session: %d", path, rec.Code)
		}
	}
	for _, path := range []string{"/api/approve", "/api/deny", "/api/always", "/api/deny-batch", "/api/queue/deny-batch", "/api/grant/preview", "/api/grant/create", "/api/grant/new", "/api/grant/new/preview", "/api/grant/edit", "/api/grant/extend", "/api/grant/revoke", "/api/mode", "/api/ping", "/api/lock"} {
		if rec := fx.post(path, map[string]any{}); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s without a session: %d", path, rec.Code)
		}
	}
	fx.barrier()
	if len(fx.fb.decisions()) != 0 || len(fx.fb.framesOfType("mode.set")) != 0 {
		t.Fatal("a locked request reached the broker")
	}
}
