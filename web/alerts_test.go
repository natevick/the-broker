package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const alertMarker = "ALERT-SECRET-TEXT"

func alertFrame(id, text string, read bool) map[string]any {
	return map[string]any{
		"id": id, "at": "2026-11-05T12:00:00.000Z", "text": text, "read": read,
		"peer": map[string]any{"id": "abcd1234", "status": "verified", "herdrPane": "w1:p1"},
	}
}

func deviceFrame(id, url, code string) map[string]any {
	return map[string]any{"id": id, "session": "ops", "verificationUrl": url, "userCode": code, "at": "2026-11-05T12:00:00.000Z", "expiresAt": "2026-11-05T12:10:00.000Z"}
}

func (fx *fixture) pushAlerts(items []map[string]any, codes ...map[string]any) {
	fx.t.Helper()
	before := fx.broker.Snapshot().Alerts.Rev
	if items == nil {
		items = []map[string]any{}
	}
	if codes == nil {
		codes = []map[string]any{}
	}
	fx.fb.send(map[string]any{"type": "alerts", "items": items, "deviceCodes": codes})
	waitFor(fx.t, "alerts push", func() bool { return fx.broker.Snapshot().Alerts.Rev > before })
}

func answerAlerts(ok bool, errText string) func(*fakeBroker, map[string]any) {
	return func(f *fakeBroker, frame map[string]any) {
		if frame["type"] != "alerts.dismiss" {
			return
		}
		res := map[string]any{"type": "alerts.result", "op": "dismiss", "ref": frame["ref"], "ok": ok, "id": frame["id"]}
		if !ok {
			res["error"] = errText
		}
		f.send(res)
	}
}

func TestAlertsListedThroughTheAPIWithCleanedPlainTextAndOnlyCountsInTheSnapshot(t *testing.T) {
	fx := newFixture(t)
	text := "<script>alert(1)</script> **bold** [link](https://evil.example)\n\x1b[31mred\x1b[0m " + alertMarker
	fx.pushAlerts([]map[string]any{alertFrame("a1", text, false), alertFrame("a2", "read already", true)})
	rec := fx.get("/api/alerts", fx.phoneCookie())
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var got struct {
		Alerts []AlertView `json:"alerts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Alerts) != 2 || got.Alerts[0].ID != "a1" || got.Alerts[0].Read || !got.Alerts[1].Read {
		t.Fatalf("%+v", got.Alerts)
	}
	want := "<script>alert(1)</script> **bold** [link](https://evil.example)\n[31mred[0m " + alertMarker
	a := got.Alerts[0]
	if a.Text != want || a.Session != "abcd1234" || a.Status != "verified" || a.Pane != "w1:p1" || a.At != 1793880000000 {
		t.Fatalf("%+v", a)
	}
	state, _ := json.Marshal(fx.broker.Snapshot())
	if strings.Contains(string(state), alertMarker) || strings.Contains(string(state), "script") {
		t.Fatalf("alert text rode in the state snapshot: %s", state)
	}
	if s := fx.broker.Snapshot().Alerts; s.Total != 2 || s.Unread != 1 {
		t.Fatalf("summary %+v", s)
	}
}

func TestAlertsApiNeedsAnUnlockedSession(t *testing.T) {
	fx := newFixture(t)
	if rec := fx.get("/api/alerts"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("%d", rec.Code)
	}
}

func TestAlertPushesReplaceTheListAndADisconnectEmptiesItAndBumpsTheRevision(t *testing.T) {
	fx := newFixture(t)
	fx.pushAlerts([]map[string]any{alertFrame("a1", "one", false)})
	rev := fx.broker.Snapshot().Alerts.Rev
	fx.pushAlerts([]map[string]any{alertFrame("a1", "one", true), alertFrame("a2", "two", false)})
	if s := fx.broker.Snapshot().Alerts; s.Total != 2 || s.Unread != 1 || s.Rev <= rev {
		t.Fatalf("summary %+v", s)
	}
	fx.fb.dropConn()
	waitFor(t, "disconnect", func() bool { return fx.broker.Snapshot().Alerts.Total == 0 })
	if s := fx.broker.Snapshot().Alerts; s.Rev <= rev+1 {
		t.Fatalf("the revision did not move on disconnect: %+v", s)
	}
}

func TestDismissReachesTheBrokerForAShownAlertAndIsRefusedOtherwise(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerAlerts(true, ""))
	fx.pushAlerts([]map[string]any{alertFrame("a1", "one", false)})
	cookie := fx.phoneCookie()
	if rec := fx.post("/api/alerts/dismiss", map[string]any{"id": "a1"}, cookie); rec.Code != http.StatusOK {
		t.Fatalf("dismiss %d %s", rec.Code, rec.Body)
	}
	if frames := fx.fb.framesOfType("alerts.dismiss"); len(frames) != 1 || frames[0]["id"] != "a1" {
		t.Fatalf("frames %v", frames)
	}
	locked := fx.phoneCookie()
	fx.post("/api/lock", map[string]any{}, locked)
	cases := map[string]struct {
		want int
		id   string
		opts []reqOpt
	}{
		"no cookie":   {http.StatusUnauthorized, "a1", nil},
		"locked":      {http.StatusUnauthorized, "a1", []reqOpt{locked}},
		"no csrf":     {http.StatusForbidden, "a1", []reqOpt{cookie, withoutHeader("X-Broker-Web")}},
		"bad origin":  {http.StatusForbidden, "a1", []reqOpt{cookie, withHeader("Origin", "https://evil.example")}},
		"cross site":  {http.StatusForbidden, "a1", []reqOpt{cookie, withHeader("Sec-Fetch-Site", "cross-site")}},
		"never shown": {http.StatusConflict, "ffff", []reqOpt{cookie}},
	}
	for name, c := range cases {
		if rec := fx.post("/api/alerts/dismiss", map[string]any{"id": c.id}, c.opts...); rec.Code != c.want {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	fx.barrier()
	if n := len(fx.fb.framesOfType("alerts.dismiss")); n != 1 {
		t.Fatalf("%d dismiss frames reached the broker, want only the first", n)
	}
}

func TestABrokerRefusalToDismissIsRelayed(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerAlerts(false, "alert not found"))
	fx.pushAlerts([]map[string]any{alertFrame("a1", "one", false)})
	rec := fx.post("/api/alerts/dismiss", map[string]any{"id": "a1"}, fx.phoneCookie())
	if rec.Code != http.StatusUnprocessableEntity || decodeBody(t, rec)["error"] != "alert not found" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestDeviceCodesAreInTheSnapshotAndOnlyAwsSsoLinksAreLinks(t *testing.T) {
	fx := newFixture(t)
	fx.pushAlerts(nil,
		deviceFrame("dc1", "https://device.sso.us-east-1.amazonaws.com/", "WXYZ-ABCD"),
		deviceFrame("dc2", "https://evil.example/device", "AAAA-BBBB"),
		deviceFrame("dc3", "http://device.sso.us-east-1.amazonaws.com/", "CCCC-DDDD"),
		deviceFrame("dc4", "https://device.sso.us-east-1.amazonaws.com.evil.example/", "EEEE-FFFF"),
		deviceFrame("dc5", "https://attacker.s3.amazonaws.com/device", "GGGG-HHHH"),
		deviceFrame("dc6", "https://d-1234567890.awsapps.com/start/#/device", "IIII-JJJJ"),
	)
	codes := fx.broker.Snapshot().DeviceCodes
	if len(codes) != 6 || codes[0].Code != "WXYZ-ABCD" || codes[0].Session != "ops" || codes[0].ExpiresAt != 1793880600000 {
		t.Fatalf("%+v", codes)
	}
	links := []bool{codes[0].Link, codes[1].Link, codes[2].Link, codes[3].Link, codes[4].Link, codes[5].Link}
	if !links[0] || links[1] || links[2] || links[3] || links[4] || !links[5] {
		t.Fatalf("links %v", links)
	}
}

func TestEveryAlertPushCarriesOnlyTheEventTypeAndAnIDNeverTheTextOrTheDeviceCode(t *testing.T) {
	fx := newFixture(t)
	auth := fx.enrolled(phoneAddr)
	cred := credID(auth.credID)
	p256dh, authKey := testSubscriptionKeys(t)
	if err := fx.push.Add(cred, "nPHONE", "https://fcm.googleapis.com/fcm/send/alert-device", p256dh, authKey); err != nil {
		t.Fatal(err)
	}
	fx.pushAlerts([]map[string]any{alertFrame("old1", "an old alert "+alertMarker, false)})
	fx.notifier.Poll(t.Context())
	if n := len(fx.sender.sent()); n != 0 {
		t.Fatalf("alerts already in the store when broker-web connected were pushed: %d", n)
	}
	url, code := "https://device.sso.us-east-1.amazonaws.com/?user_code=WXYZ-ABCD", "WXYZ-ABCD"
	fx.pushAlerts([]map[string]any{
		alertFrame("old1", "an old alert "+alertMarker, false),
		alertFrame("new1", "a new alert "+alertMarker, false),
		alertFrame("new2", "<b>another</b> "+alertMarker+" MARKER-secret", false),
	}, deviceFrame("dc7", url, code))
	fx.notifier.Poll(t.Context())

	calls := fx.sender.sent()
	byType := map[string]PushPayload{}
	for _, c := range calls {
		var p PushPayload
		if err := json.Unmarshal(c.payload, &p); err != nil {
			t.Fatal(err)
		}
		byType[p.Type] = p
		for _, forbidden := range []string{alertMarker, "script", "new alert", "another", url, code, "amazonaws", "WXYZ", "MARKER-secret"} {
			if strings.Contains(string(c.payload), forbidden) {
				t.Errorf("a %s payload carries %q: %s", p.Type, forbidden, c.payload)
			}
		}
		assertNoContent(t, p.Type, c.payload)
	}
	if len(calls) != 2 {
		t.Fatalf("want one alert push and one device code push, got %d: %v", len(calls), byType)
	}
	if got := byType[pushAlert]; got != (PushPayload{Type: pushAlert, ID: "new2", Count: 2}) {
		t.Fatalf("alert payload %+v", got)
	}
	if got := byType[pushDeviceCode]; got != (PushPayload{Type: pushDeviceCode, ID: "dc7"}) {
		t.Fatalf("device code payload %+v", got)
	}
	for _, c := range calls {
		var p PushPayload
		_ = json.Unmarshal(c.payload, &p)
		if p.Type == pushDeviceCode && (!c.opts.Urgent || c.opts.TTL <= 0 || c.opts.TTL > 600) {
			t.Errorf("device code options %+v", c.opts)
		}
	}
}

func TestAlertsAlreadySeenAreNotPushedAgainAfterAReconnectOrAReadMark(t *testing.T) {
	nf := newNotifyFixture(t)
	phone := nf.subscribe("credA", "nPHONE")
	nf.src.set(func(s *PushState) { s.AlertsReady, s.Alerts = true, []PushAlert{{ID: "a1"}} })
	nf.poll()
	nf.src.set(func(s *PushState) { s.Alerts = []PushAlert{{ID: "a1"}, {ID: "a2"}} })
	nf.poll()
	nf.src.set(func(s *PushState) { s.Connected, s.AlertsReady, s.Alerts = false, false, nil })
	nf.clock.Advance(20 * time.Second)
	nf.poll()
	nf.src.set(func(s *PushState) {
		s.Connected, s.AlertsReady, s.Alerts = true, true, []PushAlert{{ID: "a1"}, {ID: "a2"}}
	})
	nf.poll()
	got := nf.sender.payloadsTo(phone)
	if len(got) != 1 || got[0] != (PushPayload{Type: pushAlert, ID: "a2"}) {
		t.Fatalf("%+v", got)
	}
}

func TestADeviceCodeIsPushedOnceAndAgainOnlyWhenItIsANewCode(t *testing.T) {
	nf := newNotifyFixture(t)
	phone := nf.subscribe("credA", "nPHONE")
	nf.src.set(func(s *PushState) { s.DeviceCodes = []string{"dc1"} })
	nf.poll()
	nf.poll()
	nf.src.set(func(s *PushState) { s.DeviceCodes = nil })
	nf.poll()
	nf.src.set(func(s *PushState) { s.DeviceCodes = []string{"dc2"} })
	nf.poll()
	got := nf.sender.payloadsTo(phone)
	if len(got) != 2 || got[0].ID != "dc1" || got[1].ID != "dc2" || got[0].Type != pushDeviceCode {
		t.Fatalf("%+v", got)
	}
}

func (nf *notifyFixture) restart(path string) {
	nf.t.Helper()
	nf.notifier = newNotifier(nf.store, nf.sender, nf.src, nf.creds, nf.clock.Now, slogTo(nf.logs))
	nf.notifier.UseAlertWatermark(path)
}

func alertsAt(ids ...string) []PushAlert {
	out := make([]PushAlert, len(ids))
	for i, id := range ids {
		out[i] = PushAlert{ID: id, At: int64(100 * (i + 1))}
	}
	return out
}

func TestAlertsStoredWhileBrokerWebWasDownArePushedOnceAsOneCountedPush(t *testing.T) {
	mark := filepath.Join(shortTempDir(t), "alerts-pushed")
	nf := newNotifyFixture(t)
	phone := nf.subscribe("credA", "nPHONE")
	nf.restart(mark)
	nf.src.set(func(s *PushState) { s.AlertsReady, s.Alerts = true, alertsAt("a1") })
	nf.poll()
	if got := nf.sender.payloadsTo(phone); len(got) != 0 {
		t.Fatalf("the first start pushed the existing backlog: %+v", got)
	}

	nf.restart(mark)
	nf.src.set(func(s *PushState) { s.AlertsReady, s.Alerts = true, alertsAt("a1", "a2", "a3") })
	nf.poll()
	nf.poll()
	got := nf.sender.payloadsTo(phone)
	if len(got) != 1 || got[0] != (PushPayload{Type: pushAlert, ID: "a3", Count: 2}) {
		t.Fatalf("alerts that arrived during the outage: %+v", got)
	}

	nf.restart(mark)
	nf.poll()
	if got := nf.sender.payloadsTo(phone); len(got) != 1 {
		t.Fatalf("a second restart replayed alerts already pushed: %+v", got)
	}
}

func TestAnEmptyStoreAtFirstStartStillPushesWhatArrivesDuringTheNextOutage(t *testing.T) {
	mark := filepath.Join(shortTempDir(t), "alerts-pushed")
	nf := newNotifyFixture(t)
	phone := nf.subscribe("credA", "nPHONE")
	nf.restart(mark)
	nf.src.set(func(s *PushState) { s.AlertsReady, s.Alerts = true, nil })
	nf.poll()
	nf.clock.Advance(time.Hour)
	nf.restart(mark)
	late := nf.clock.Now().UnixMilli()
	nf.src.set(func(s *PushState) { s.AlertsReady, s.Alerts = true, []PushAlert{{ID: "late", At: late}} })
	nf.poll()
	got := nf.sender.payloadsTo(phone)
	if len(got) != 1 || got[0] != (PushPayload{Type: pushAlert, ID: "late"}) {
		t.Fatalf("%+v", got)
	}
}

func TestOneMalformedAlertIsSkippedAndLoggedAndTheRestStillShow(t *testing.T) {
	fx := newFixture(t)
	bad := alertFrame("bad", "x", false)
	bad["read"] = "yes"
	fx.pushAlerts([]map[string]any{alertFrame("a1", "one", false), bad, alertFrame("a2", "two", false)})
	got := fx.broker.Alerts()
	if len(got) != 2 || got[0].ID != "a1" || got[1].ID != "a2" {
		t.Fatalf("%+v", got)
	}
	if !strings.Contains(fx.logs.String(), "skipped a malformed alert") {
		t.Fatalf("the bad entry was not logged: %s", fx.logs.String())
	}
	if !fx.broker.PushState().AlertsReady {
		t.Fatal("alerts never became ready")
	}
}

func TestADeviceCodeIsNotPushedAgainWhenTheBrokerConnectionBlips(t *testing.T) {
	nf := newNotifyFixture(t)
	phone := nf.subscribe("credA", "nPHONE")
	nf.src.set(func(s *PushState) { s.AlertsReady, s.DeviceCodes = true, []string{"dc1"} })
	nf.poll()
	nf.src.set(func(s *PushState) { s.Connected, s.AlertsReady, s.DeviceCodes = false, false, nil })
	nf.clock.Advance(5 * time.Second)
	nf.poll()
	nf.src.set(func(s *PushState) { s.Connected, s.AlertsReady, s.DeviceCodes = true, true, []string{"dc1"} })
	nf.poll()
	if got := nf.sender.payloadsTo(phone); len(got) != 1 {
		t.Fatalf("one code pushed %d times: %+v", len(got), got)
	}
}

func TestSigninAwsDeviceLinksAreClickableOnlyForTheExactHost(t *testing.T) {
	const path = "/platform/authorize?request_uri=urn%3Aietf%3Aparams%3Aoauth%3Arequest_uri%3AFIXTUREfixture123&identitystore_id=d-0000000000"
	cases := []struct {
		url  string
		want bool
	}{
		{"https://us-east-1.signin.aws" + path, true},
		{"https://eu-west-2.signin.aws/", true},
		{"https://US-EAST-1.SIGNIN.AWS" + path, true},
		{"https://us-east-1.signin.aws.evil.com" + path, false},
		{"https://evil-signin.aws" + path, false},
		{"https://signin.aws" + path, false},
		{"https://a.b.signin.aws" + path, false},
		{"http://us-east-1.signin.aws" + path, false},
		{"https://us-east-1.signin.aws@evil.com/", false},
		{"https://evil.com@us-east-1.signin.aws/", false},
		{"https://evil.com/us-east-1.signin.aws" + path, false},
		{"https://us-east-1.signin.aws.evil.com@us-east-1.signin.aws/", false},
	}
	for _, c := range cases {
		if got := deviceLinkOK(c.url); got != c.want {
			t.Errorf("deviceLinkOK(%q) = %v, want %v", c.url, got, c.want)
		}
	}
}
