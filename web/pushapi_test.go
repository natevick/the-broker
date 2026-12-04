package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type pushDevice struct {
	fx      *fixture
	cred    string
	node    string
	addr    string
	session string
}

func (fx *fixture) pushDevice(auth *softAuthenticator, node, addr string) pushDevice {
	fx.t.Helper()
	cred := credID(auth.credID)
	sess, err := fx.sessions.Create(cred, node)
	if err != nil {
		fx.t.Fatal(err)
	}
	return pushDevice{fx: fx, cred: cred, node: node, addr: addr, session: sess.ID}
}

func (d pushDevice) opts() []reqOpt { return []reqOpt{withCookie(d.session), withNode(d.addr)} }

func (d pushDevice) post(path string, body any) *httptest.ResponseRecorder {
	return d.fx.post(path, body, d.opts()...)
}

func (d pushDevice) get(path string) *httptest.ResponseRecorder {
	return d.fx.get(path, d.opts()...)
}

func subscribeBody(t *testing.T, endpoint string) map[string]any {
	t.Helper()
	p256dh, auth := testSubscriptionKeys(t)
	return map[string]any{"endpoint": endpoint, "keys": map[string]string{"p256dh": p256dh, "auth": auth}}
}

func twoDevices(t *testing.T) (*fixture, pushDevice, pushDevice) {
	t.Helper()
	fx := newFixture(t)
	phone := fx.pushDevice(fx.enrolled(phoneAddr), "nPHONE", phoneAddr)
	tablet := fx.pushDevice(fx.enrolled(tabletAddr), "nTABLET", tabletAddr)
	return fx, phone, tablet
}

const phoneEndpoint = "https://fcm.googleapis.com/fcm/send/phone-token"

func TestSubscribeStoresTheSubscriptionBoundToTheSessionsCredentialAndNode(t *testing.T) {
	fx, phone, _ := twoDevices(t)
	rec := phone.post("/api/push/subscribe", subscribeBody(t, phoneEndpoint))
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	subs := fx.push.All()
	if len(subs) != 1 || subs[0].CredID != phone.cred || subs[0].NodeID != "nPHONE" || subs[0].Endpoint != phoneEndpoint {
		t.Fatalf("%+v", subs)
	}
	if !strings.Contains(fx.logs.String(), "push.subscribe") || !strings.Contains(fx.logs.String(), phone.cred) {
		t.Fatalf("subscribing is not audited with the credential: %s", fx.logs)
	}
	if strings.Contains(fx.logs.String(), "phone-token") {
		t.Fatal("the endpoint secret reached the log")
	}
}

func TestSubscribeCannotChooseItsOwnCredentialOrNode(t *testing.T) {
	fx, phone, tablet := twoDevices(t)
	body := subscribeBody(t, phoneEndpoint)
	body["credId"] = tablet.cred
	body["nodeId"] = "nTABLET"
	if rec := phone.post("/api/push/subscribe", body); rec.Code != http.StatusBadRequest {
		t.Fatalf("%d", rec.Code)
	}
	if len(fx.push.All()) != 0 {
		t.Fatal("stored")
	}
}

func TestSubscribeAndUnsubscribeNeedAnUnlockedSessionOnTheSameNode(t *testing.T) {
	fx, phone, _ := twoDevices(t)
	for _, path := range []string{"/api/push/subscribe", "/api/push/unsubscribe", "/api/push/test"} {
		if rec := fx.post(path, subscribeBody(t, phoneEndpoint)); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s with no cookie: %d", path, rec.Code)
		}
		if rec := fx.post(path, subscribeBody(t, phoneEndpoint), withCookie("not-a-session")); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s with a made-up cookie: %d", path, rec.Code)
		}
	}
	if rec := fx.post("/api/push/subscribe", subscribeBody(t, phoneEndpoint), withCookie(phone.session), withNode(tabletAddr)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a phone session replayed from the tablet: %d", rec.Code)
	}
	fx.clock.Advance(sessionIdle + time.Second)
	if rec := phone.post("/api/push/subscribe", subscribeBody(t, phoneEndpoint)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("an expired session subscribed: %d", rec.Code)
	}
	if len(fx.push.All()) != 0 {
		t.Fatal("a refused request stored a subscription")
	}
}

func TestSubscribeFollowsTheSameForgeryRulesAsEveryPost(t *testing.T) {
	_, phone, _ := twoDevices(t)
	for name, opt := range map[string]reqOpt{
		"no header":   withoutHeader("X-Broker-Web"),
		"bad origin":  withHeader("Origin", "https://evil.example"),
		"cross site":  withHeader("Sec-Fetch-Site", "cross-site"),
		"same site":   withHeader("Sec-Fetch-Site", "same-site"),
		"no fetch md": withoutHeader("Sec-Fetch-Site"),
	} {
		rec := phone.fx.post("/api/push/subscribe", subscribeBody(t, phoneEndpoint), append(phone.opts(), opt)...)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
}

func TestSubscribeRefusesAnEndpointOffTheAllowlistAndStoresNothing(t *testing.T) {
	fx, phone, _ := twoDevices(t)
	rec := phone.post("/api/push/subscribe", subscribeBody(t, "https://attacker.example/beacon"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("%d", rec.Code)
	}
	if len(fx.push.All()) != 0 {
		t.Fatal("stored")
	}
	if rec := phone.post("/api/push/subscribe", map[string]any{"endpoint": phoneEndpoint, "keys": map[string]string{"p256dh": "AAAA", "auth": "AAAA"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad keys %d", rec.Code)
	}
}

func TestSubscribeEnforcesThePerCredentialCap(t *testing.T) {
	fx, phone, tablet := twoDevices(t)
	for i := range maxSubscriptionsPerCredential {
		if rec := phone.post("/api/push/subscribe", subscribeBody(t, fmt.Sprintf("https://fcm.googleapis.com/fcm/send/n%d", i))); rec.Code != http.StatusOK {
			t.Fatalf("subscription %d: %d", i, rec.Code)
		}
	}
	if rec := phone.post("/api/push/subscribe", subscribeBody(t, "https://fcm.googleapis.com/fcm/send/over")); rec.Code != http.StatusConflict {
		t.Fatalf("over the cap: %d", rec.Code)
	}
	if rec := tablet.post("/api/push/subscribe", subscribeBody(t, "https://fcm.googleapis.com/fcm/send/tablet")); rec.Code != http.StatusOK {
		t.Fatalf("another credential: %d", rec.Code)
	}
	if got := len(fx.push.All()); got != maxSubscriptionsPerCredential+1 {
		t.Fatalf("%d", got)
	}
}

func TestSubscribeRefusesAnEndpointAnotherDeviceOwns(t *testing.T) {
	fx, phone, tablet := twoDevices(t)
	if rec := phone.post("/api/push/subscribe", subscribeBody(t, phoneEndpoint)); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := tablet.post("/api/push/subscribe", subscribeBody(t, phoneEndpoint)); rec.Code != http.StatusConflict {
		t.Fatalf("%d", rec.Code)
	}
	if subs := fx.push.All(); len(subs) != 1 || subs[0].CredID != phone.cred {
		t.Fatalf("%+v", subs)
	}
}

func TestSubscribeRefusesASessionWhoseCredentialWasRevoked(t *testing.T) {
	fx := newFixture(t)
	ghost := fx.session("nPHONE")
	if rec := fx.post("/api/push/subscribe", subscribeBody(t, phoneEndpoint), withCookie(ghost)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("%d", rec.Code)
	}
	if len(fx.push.All()) != 0 {
		t.Fatal("stored")
	}
}

func TestUnsubscribeNeedsTheOwningCredentialAndNode(t *testing.T) {
	fx, phone, tablet := twoDevices(t)
	phone.post("/api/push/subscribe", subscribeBody(t, phoneEndpoint))
	sameCredOtherNode, err := fx.sessions.Create(phone.cred, "nTABLET")
	if err != nil {
		t.Fatal(err)
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"another credential": tablet.post("/api/push/unsubscribe", map[string]string{"endpoint": phoneEndpoint}),
		"another node":       fx.post("/api/push/unsubscribe", map[string]string{"endpoint": phoneEndpoint}, withCookie(sameCredOtherNode.ID), withNode(tabletAddr)),
		"unknown endpoint":   phone.post("/api/push/unsubscribe", map[string]string{"endpoint": "https://fcm.googleapis.com/fcm/send/nobody"}),
	} {
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	if len(fx.push.All()) != 1 {
		t.Fatal("a refused unsubscribe removed the subscription")
	}
	if rec := phone.post("/api/push/unsubscribe", map[string]string{"endpoint": phoneEndpoint}); rec.Code != http.StatusOK {
		t.Fatalf("owner: %d", rec.Code)
	}
	if len(fx.push.All()) != 0 {
		t.Fatal("still stored")
	}
}

func TestPushStatusReportsOnlyThisDevicesSubscription(t *testing.T) {
	_, phone, tablet := twoDevices(t)
	phone.post("/api/push/subscribe", subscribeBody(t, phoneEndpoint))
	status := decodeBody(t, phone.get("/api/push/status"))
	if status["enabled"] != true || status["publicKey"] != "test-vapid-public" || status["subscribed"] != true {
		t.Fatalf("%v", status)
	}
	if got := decodeBody(t, tablet.get("/api/push/status")); got["subscribed"] != false {
		t.Fatalf("the tablet sees the phone's subscription: %v", got)
	}
	if rec := phone.fx.get("/api/push/status"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("status without a session: %d", rec.Code)
	}
}

func TestPushEndpointsAnswerUnavailableWhenPushIsDisabled(t *testing.T) {
	fx, phone, _ := twoDevices(t)
	fx.app.notifier = nil
	if got := decodeBody(t, phone.get("/api/push/status")); got["enabled"] != false {
		t.Fatalf("%v", got)
	}
	for _, path := range []string{"/api/push/subscribe", "/api/push/test"} {
		if rec := phone.post(path, subscribeBody(t, phoneEndpoint)); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: %d", path, rec.Code)
		}
	}
	if len(fx.push.All()) != 0 {
		t.Fatal("stored")
	}
}

func TestSendTestReachesOnlyThisDeviceAndIsRateLimited(t *testing.T) {
	fx, phone, tablet := twoDevices(t)
	phone.post("/api/push/subscribe", subscribeBody(t, phoneEndpoint))
	tablet.post("/api/push/subscribe", subscribeBody(t, "https://fcm.googleapis.com/fcm/send/tablet-token"))
	if rec := phone.post("/api/push/test", map[string]any{}); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	calls := fx.sender.sent()
	if len(calls) != 1 || calls[0].sub.Endpoint != phoneEndpoint || string(calls[0].payload) != `{"t":"test"}` {
		t.Fatalf("%+v", calls)
	}
	if rec := phone.post("/api/push/test", map[string]any{}); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("no rate limit: %d", rec.Code)
	}
	fx.clock.Advance(testPushCooldown + time.Second)
	if rec := phone.post("/api/push/test", map[string]any{}); rec.Code != http.StatusOK {
		t.Fatalf("after the cooldown: %d", rec.Code)
	}
}

func TestSendTestWithoutASubscriptionOnThisDeviceIs404(t *testing.T) {
	fx, phone, tablet := twoDevices(t)
	tablet.post("/api/push/subscribe", subscribeBody(t, "https://fcm.googleapis.com/fcm/send/tablet-token"))
	if rec := phone.post("/api/push/test", map[string]any{}); rec.Code != http.StatusNotFound {
		t.Fatalf("%d", rec.Code)
	}
	if len(fx.sender.sent()) != 0 {
		t.Fatal("sent to someone else's device")
	}
}

func TestRevokingACredentialDeletesItsSubscriptionsAndEndsPushToThem(t *testing.T) {
	fx, phone, tablet := twoDevices(t)
	phone.post("/api/push/subscribe", subscribeBody(t, phoneEndpoint))
	phone.post("/api/push/subscribe", subscribeBody(t, "https://fcm.googleapis.com/fcm/send/phone-two"))
	tablet.post("/api/push/subscribe", subscribeBody(t, "https://fcm.googleapis.com/fcm/send/tablet-token"))
	api := &adminAPI{codes: fx.codes, creds: fx.creds, sessions: fx.sessions, terms: fx.app.terms, push: fx.push, origin: testOrigin, log: fx.app.log}
	req := httptest.NewRequest("POST", "/credentials/revoke", strings.NewReader(`{"id":"`+phone.cred[:10]+`"}`))
	rec := httptest.NewRecorder()
	api.handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	subs := fx.push.All()
	if len(subs) != 1 || subs[0].CredID != tablet.cred {
		t.Fatalf("the revoked credential's subscriptions survived: %+v", subs)
	}
	if rec := phone.post("/api/push/subscribe", subscribeBody(t, "https://fcm.googleapis.com/fcm/send/again")); rec.Code != http.StatusUnauthorized {
		t.Fatalf("the revoked session can still subscribe: %d", rec.Code)
	}
	fx.sender.reset()
	fx.notifier.Poll(t.Context())
	fx.notifier.SendTest(t.Context(), fx.push.All())
	for _, c := range fx.sender.sent() {
		if c.sub.CredID == phone.cred {
			t.Fatal("a push went to a revoked credential's device")
		}
	}
	if !strings.Contains(fx.logs.String(), "push_subscriptions_removed=2") {
		t.Fatalf("the revocation does not log what it removed: %s", fx.logs)
	}
}
