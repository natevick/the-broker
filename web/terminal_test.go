package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestViewingAPaneIssuesATicketWithNoPasskeyStepUp(t *testing.T) {
	tf := newTermFixture(t)
	rec := tf.requestTicket("agent", "w1:p1", "view", false)
	body := decodeBody(t, rec)
	if rec.Code != http.StatusOK || body["ticket"] == "" || body["mode"] != "view" || body["machine"] != "agent" || body["pane"] != "w1:p1" {
		t.Fatalf("ticket %d %s", rec.Code, rec.Body)
	}
	if len(tf.app.terms.ceremonies.live) != 0 {
		t.Fatal("viewing started a passkey ceremony")
	}
	session := tf.sessionOf(tf.cookie)
	tk := tf.app.terms.tickets[body["ticket"].(string)]
	if tk.mode != "view" || tk.key != (attachKey{"agent", "w1:p1"}) || tk.sessionID != session.ID || tk.credID != tf.cred || tk.nodeID != "nPHONE" {
		t.Fatalf("ticket %+v", tk)
	}
	if session.InputGranted {
		t.Fatal("viewing granted input")
	}
	line := tf.logs.String()
	containsAll(t, line, "action=terminal.ticket", "machine=agent", "pane=w1:p1", "mode=view")
}

func TestTerminalTicketRefusesBadRequests(t *testing.T) {
	tf := newTermFixture(t)
	cases := []struct {
		name   string
		target map[string]any
		opts   []reqOpt
		want   int
	}{
		{"no session", tf.target("", "w1:p1", "view", false), []reqOpt{withCookie("nope")}, http.StatusUnauthorized},
		{"machine not in config", tf.target("evil", "w1:p1", "view", false), nil, http.StatusBadRequest},
		{"machine with a flag shape", tf.target("--machine", "w1:p1", "view", false), nil, http.StatusBadRequest},
		{"empty pane", tf.target("", "", "view", false), nil, http.StatusBadRequest},
		{"pane that is a flag", tf.target("", "--takeover", "view", false), nil, http.StatusBadRequest},
		{"pane with a space", tf.target("", "w1:p1 x", "view", false), nil, http.StatusBadRequest},
		{"pane with a newline", tf.target("", "w1:p1\n", "view", false), nil, http.StatusBadRequest},
		{"pane with shell syntax", tf.target("", "$(id)", "view", false), nil, http.StatusBadRequest},
		{"pane too long", tf.target("", strings.Repeat("a", 65), "view", false), nil, http.StatusBadRequest},
		{"unknown mode", tf.target("", "w1:p1", "admin", false), nil, http.StatusBadRequest},
		{"no mode", tf.target("", "w1:p1", "", false), nil, http.StatusBadRequest},
		{"valid id that is not a listed pane", tf.target("", "w9:p9", "view", false), nil, http.StatusNotFound},
		{"listed pane of another machine", tf.target("agent", "w1:p2", "view", false), nil, http.StatusNotFound},
		{"cookie from another node", tf.target("", "w1:p1", "view", false), []reqOpt{withCookie(tf.cookie), withNode(tabletAddr)}, http.StatusUnauthorized},
	}
	for _, tc := range cases {
		opts := tc.opts
		if len(opts) == 0 {
			opts = []reqOpt{withCookie(tf.cookie)}
		}
		if rec := tf.post("/api/terminal/ticket", tc.target, opts...); rec.Code != tc.want {
			t.Errorf("%s: %d %s, want %d", tc.name, rec.Code, rec.Body, tc.want)
		}
	}
	tf.cookie = tf.reunlock()
	if len(tf.app.terms.tickets) != 0 {
		t.Fatalf("a refused request left a ticket: %v", tf.app.terms.tickets)
	}
	if rec := tf.post("/api/terminal/ticket", map[string]any{"machine": "", "pane": "w1:p1", "mode": "view", "extra": 1}, withCookie(tf.cookie)); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field accepted: %d", rec.Code)
	}
	if rec := tf.post("/api/terminal/ticket", tf.target("", "w1:p1", "view", false), withCookie(tf.cookie), withoutHeader("X-Broker-Web")); rec.Code != http.StatusForbidden {
		t.Fatalf("forged request: %d", rec.Code)
	}
}

func TestTypingNeedsOneStepUpPerSessionAndTheGrantCoversEveryPane(t *testing.T) {
	tf := newTermFixture(t)
	if tf.sessionOf(tf.cookie).InputGranted {
		t.Fatal("a fresh unlock already has an input grant")
	}
	refused := tf.requestTicket("", "w1:p1", "input", false)
	if refused.Code != http.StatusConflict || decodeBody(t, refused)["inputRequired"] != true {
		t.Fatalf("input without a grant: %d %s", refused.Code, refused.Body)
	}
	if len(tf.app.terms.tickets) != 0 {
		t.Fatal("a ticket exists without a grant")
	}
	tf.grantInput()
	if !tf.sessionOf(tf.cookie).InputGranted {
		t.Fatal("the step-up did not record a grant on the session")
	}
	containsAll(t, tf.logs.String(), "action=input.grant")
	for _, target := range [][2]string{{"", "w1:p1"}, {"", "w1:p2"}, {"agent", "w1:p1"}} {
		before := len(tf.app.terms.ceremonies.live)
		rec := tf.requestTicket(target[0], target[1], "input", true)
		body := decodeBody(t, rec)
		if rec.Code != http.StatusOK || tf.app.terms.tickets[body["ticket"].(string)].mode != "input" {
			t.Fatalf("input ticket for %v: %d %s", target, rec.Code, rec.Body)
		}
		if len(tf.app.terms.ceremonies.live) != before {
			t.Fatalf("input ticket for %v started a ceremony", target)
		}
	}
	state := decodeBody(t, tf.get("/api/state", withCookie(tf.cookie)))
	if state["inputGranted"] != true {
		t.Fatalf("state does not say input is granted: %v", state["inputGranted"])
	}
}

func TestStateReportsInputGrantedFalseUntilTheStepUp(t *testing.T) {
	tf := newTermFixture(t)
	if got := decodeBody(t, tf.get("/api/state", withCookie(tf.cookie)))["inputGranted"]; got != false {
		t.Fatalf("inputGranted %v before the step-up", got)
	}
}

func TestTheInputGrantEndsWithItsSession(t *testing.T) {
	cases := []struct {
		name string
		end  func(tf *termFixture)
	}{
		{"lock", func(tf *termFixture) {
			if rec := tf.post("/api/lock", map[string]any{}, withCookie(tf.cookie)); rec.Code != http.StatusOK {
				tf.t.Fatalf("lock %d", rec.Code)
			}
		}},
		{"idle", func(tf *termFixture) { tf.clock.Advance(sessionIdle + time.Second) }},
		{"maximum", func(tf *termFixture) {
			for elapsed := time.Duration(0); elapsed <= sessionMaximum; elapsed += 30 * time.Minute {
				tf.clock.Advance(30 * time.Minute)
				tf.post("/api/ping", map[string]any{}, withCookie(tf.cookie))
			}
		}},
		{"revoke", func(tf *termFixture) {
			tf.sessions.RevokeCredential(tf.cred)
			if _, err := tf.creds.Revoke(tf.cred); err != nil {
				tf.t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tf := newTermFixture(t)
			tf.grantInput()
			tc.end(tf)
			if rec := tf.requestTicket("", "w1:p1", "input", false); rec.Code != http.StatusUnauthorized {
				t.Fatalf("the ended session still issues tickets: %d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestANewUnlockStartsWithoutAnInputGrant(t *testing.T) {
	tf := newTermFixture(t)
	tf.grantInput()
	tf.cookie = tf.reunlock()
	if tf.sessionOf(tf.cookie).InputGranted {
		t.Fatal("the grant survived into a new session")
	}
	if rec := tf.requestTicket("", "w1:p1", "input", false); rec.Code != http.StatusConflict {
		t.Fatalf("input after a new unlock needs a new step-up: %d", rec.Code)
	}
}

func TestInputStepUpNeedsAUVAssertionBoundToTheSessionCredentialAndAction(t *testing.T) {
	tf := newTermFixture(t)
	begin := tf.post("/api/input/begin", map[string]any{}, withCookie(tf.cookie))
	if begin.Code != http.StatusOK {
		t.Fatalf("begin %d %s", begin.Code, begin.Body)
	}
	var opts struct {
		PublicKey struct {
			Challenge        string `json:"challenge"`
			UserVerification string `json:"userVerification"`
			AllowCredentials []struct {
				ID string `json:"id"`
			} `json:"allowCredentials"`
		} `json:"publicKey"`
	}
	if err := json.Unmarshal(begin.Body.Bytes(), &opts); err != nil {
		t.Fatal(err)
	}
	if opts.PublicKey.UserVerification != "required" || len(opts.PublicKey.AllowCredentials) != 1 || opts.PublicKey.AllowCredentials[0].ID != tf.cred {
		t.Fatalf("assertion options %+v", opts.PublicKey)
	}
	session := tf.sessionOf(tf.cookie)
	ceremony := tf.liveCeremonies(session.ID)[0]
	want := base64.RawURLEncoding.EncodeToString(inputChallenge(ceremony.nonce, session.ID))
	if opts.PublicKey.Challenge != want {
		t.Fatalf("challenge %q is not bound to the session and action (want %q)", opts.PublicKey.Challenge, want)
	}
	if other := base64.RawURLEncoding.EncodeToString(inputChallenge(ceremony.nonce, "another-session")); other == want {
		t.Fatal("the challenge does not depend on the session")
	}
	noUV := tf.auth.assert(t, begin.Body.Bytes(), flagUP, testOrigin)
	if rec := tf.post("/api/input/finish", noUV, withCookie(tf.cookie)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("an assertion without user verification was accepted: %d", rec.Code)
	}
	if tf.sessionOf(tf.cookie).InputGranted {
		t.Fatal("input was granted without user verification")
	}
}

func publicKeyOptions(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var doc struct {
		PublicKey map[string]any `json:"publicKey"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || doc.PublicKey == nil {
		t.Fatalf("not assertion options: %v %s", err, body)
	}
	return doc.PublicKey
}

func allowCredentialIDs(t *testing.T, body []byte) []string {
	t.Helper()
	var ids []string
	for _, c := range publicKeyOptions(t, body)["allowCredentials"].([]any) {
		ids = append(ids, c.(map[string]any)["id"].(string))
	}
	return ids
}

func TestInputOptionsMatchUnlockOptionsApartFromTheChallenge(t *testing.T) {
	tf := newTermFixture(t)
	login := tf.post("/api/auth/login/begin", map[string]any{}, withNode(phoneAddr))
	input := tf.post("/api/input/begin", map[string]any{}, withCookie(tf.cookie))
	if login.Code != http.StatusOK || input.Code != http.StatusOK {
		t.Fatalf("login %d input %d", login.Code, input.Code)
	}
	loginKey, inputKey := publicKeyOptions(t, login.Body.Bytes()), publicKeyOptions(t, input.Body.Bytes())
	for _, key := range []map[string]any{loginKey, inputKey} {
		raw, err := base64.RawURLEncoding.DecodeString(key["challenge"].(string))
		if err != nil || len(raw) != 32 {
			t.Fatalf("challenge is %d bytes (%v), want 32", len(raw), err)
		}
		delete(key, "challenge")
	}
	if !reflect.DeepEqual(loginKey, inputKey) {
		t.Fatalf("input options differ from unlock options\nunlock %v\ninput  %v", loginKey, inputKey)
	}
	allowed := inputKey["allowCredentials"].([]any)
	if len(allowed) != 1 || !reflect.DeepEqual(allowed[0].(map[string]any)["transports"], []any{"internal", "hybrid"}) {
		t.Fatalf("allowCredentials %v does not carry the enrolled transports", allowed)
	}
}

func TestInputFinishRefusesMissingReusedAndForeignAssertions(t *testing.T) {
	tf := newTermFixture(t)
	if rec := tf.post("/api/input/finish", map[string]any{}, withCookie(tf.cookie)); rec.Code != http.StatusBadRequest {
		t.Fatalf("finish with nothing begun: %d", rec.Code)
	}
	begin := tf.post("/api/input/begin", map[string]any{}, withCookie(tf.cookie))
	other := tf.reunlock()
	good := tf.auth.assert(t, begin.Body.Bytes(), flagUP|flagUV, testOrigin)
	if rec := tf.post("/api/input/finish", good, withCookie(other)); rec.Code != http.StatusBadRequest {
		t.Fatalf("an assertion begun by one session finished in another: %d", rec.Code)
	}
	if rec := tf.post("/api/input/finish", good, withCookie(tf.cookie)); rec.Code != http.StatusOK {
		t.Fatalf("good assertion: %d %s", rec.Code, rec.Body)
	}
	if rec := tf.post("/api/input/finish", good, withCookie(tf.cookie)); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), errCeremonyGone) {
		t.Fatalf("the same assertion finished twice: %d %s", rec.Code, rec.Body)
	}
}

func TestAnotherEnrolledPasskeyCannotCompleteTheSessionsInputStepUp(t *testing.T) {
	tf := newTermFixture(t)
	second := tf.enrolled(tabletAddr)
	begin := tf.post("/api/input/begin", map[string]any{}, withCookie(tf.cookie))
	if allowed := allowCredentialIDs(t, begin.Body.Bytes()); len(allowed) != 1 || allowed[0] != tf.cred {
		t.Fatalf("input options allow %v, want only the session credential", allowed)
	}
	forged := second.assert(t, begin.Body.Bytes(), flagUP|flagUV, testOrigin)
	if rec := tf.post("/api/input/finish", forged, withCookie(tf.cookie)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a different credential completed the step-up: %d", rec.Code)
	}
	if tf.sessionOf(tf.cookie).InputGranted {
		t.Fatal("input granted")
	}
}

func TestTwoInputBeginsAreEachSingleUseAndCappedAtFour(t *testing.T) {
	tf := newTermFixture(t)
	first := tf.post("/api/input/begin", map[string]any{}, withCookie(tf.cookie))
	second := tf.post("/api/input/begin", map[string]any{}, withCookie(tf.cookie))
	firstAssertion := tf.auth.assert(t, first.Body.Bytes(), flagUP|flagUV, testOrigin)
	secondAssertion := tf.auth.assert(t, second.Body.Bytes(), flagUP|flagUV, testOrigin)
	if rec := tf.post("/api/input/finish", firstAssertion, withCookie(tf.cookie)); rec.Code != http.StatusOK {
		t.Fatalf("the first begin's assertion: %d %s", rec.Code, rec.Body)
	}
	if rec := tf.post("/api/input/finish", secondAssertion, withCookie(tf.cookie)); rec.Code != http.StatusOK {
		t.Fatalf("the second begin's ceremony was lost: %d %s", rec.Code, rec.Body)
	}
	oldest := tf.post("/api/input/begin", map[string]any{}, withCookie(tf.cookie))
	for i := 0; i < maxLiveCeremonies; i++ {
		tf.post("/api/input/begin", map[string]any{}, withCookie(tf.cookie))
	}
	if got := len(tf.liveCeremonies(tf.sessionOf(tf.cookie).ID)); got != maxLiveCeremonies {
		t.Fatalf("%d live ceremonies, want %d", got, maxLiveCeremonies)
	}
	evicted := tf.auth.assert(t, oldest.Body.Bytes(), flagUP|flagUV, testOrigin)
	if rec := tf.post("/api/input/finish", evicted, withCookie(tf.cookie)); rec.Code != http.StatusBadRequest {
		t.Fatalf("the evicted ceremony finished: %d", rec.Code)
	}
}

func TestInputStepUpCeremonyExpires(t *testing.T) {
	tf := newTermFixture(t)
	begin := tf.post("/api/input/begin", map[string]any{}, withCookie(tf.cookie))
	assertion := tf.auth.assert(t, begin.Body.Bytes(), flagUP|flagUV, testOrigin)
	tf.clock.Advance(ceremonyTTL + time.Second)
	if rec := tf.post("/api/input/finish", assertion, withCookie(tf.cookie)); rec.Code != http.StatusBadRequest {
		t.Fatalf("an expired ceremony finished: %d", rec.Code)
	}
	if tf.sessionOf(tf.cookie).InputGranted {
		t.Fatal("input granted from an expired ceremony")
	}
}

func TestRepeatedFailedInputStepUpsAreRateLimitedPerNode(t *testing.T) {
	tf := newTermFixture(t)
	stranger := newSoftAuthenticator(t)
	for i := 0; i < failureLimit; i++ {
		begin := tf.post("/api/input/begin", map[string]any{}, withCookie(tf.cookie))
		if begin.Code != http.StatusOK {
			t.Fatalf("attempt %d begin: %d", i, begin.Code)
		}
		if rec := tf.post("/api/input/finish", stranger.assert(t, begin.Body.Bytes(), flagUP|flagUV, testOrigin), withCookie(tf.cookie)); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d finish: %d", i, rec.Code)
		}
	}
	if rec := tf.post("/api/input/begin", map[string]any{}, withCookie(tf.cookie)); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("limit not applied: %d", rec.Code)
	}
	tf.clock.Advance(failureWindow + time.Second)
	cookie := tf.reunlock()
	if rec := tf.post("/api/input/begin", map[string]any{}, withCookie(cookie)); rec.Code != http.StatusOK {
		t.Fatalf("limit not lifted: %d", rec.Code)
	}
}

func TestTerminalRoutesAreUnavailableWithoutHerdrAndLockedWithoutASession(t *testing.T) {
	fx := newFixture(t)
	cookie := fx.phoneCookie()
	for _, path := range []string{"/api/terminal/ticket", "/api/input/begin", "/api/input/finish"} {
		if rec := fx.post(path, map[string]any{}); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without a session: %d", path, rec.Code)
		}
		if rec := fx.post(path, map[string]any{"machine": "", "pane": "w1:p1", "mode": "view"}, cookie); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s with no herdr: %d", path, rec.Code)
		}
	}
	if rec := fx.get("/api/terminal?ticket=x", withHeader("Origin", testOrigin), withHeader("Sec-Fetch-Site", "same-origin"), cookie); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("upgrade with no herdr: %d", rec.Code)
	}
}

func TestRetiredPerPaneEndpointsAreGone(t *testing.T) {
	tf := newTermFixture(t)
	for _, path := range []string{"/api/terminal/begin", "/api/terminal/finish", "/api/terminal/resume"} {
		if rec := tf.post(path, tf.target("", "w1:p1", "view", false), withCookie(tf.cookie)); rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s still answers: %d", path, rec.Code)
		}
	}
}

func TestPanesAreNotListedForALockedApp(t *testing.T) {
	tf := newTermFixture(t)
	if rec := tf.get("/api/sessions"); rec.Code != http.StatusUnauthorized {
		t.Fatal(rec.Code)
	}
	if rec := tf.get("/api/sessions", withCookie(tf.cookie)); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
}

func TestTheStateEventCarriesTheSessionsInputGrant(t *testing.T) {
	tf := newTermFixture(t)
	tf.grantInput()
	es := openStreamWith(t, tf.fixture, tf.cookie)
	es.next()
	if data := es.next(); !strings.Contains(data, `"inputGranted":true`) {
		t.Fatalf("state event %q", data)
	}
}
