package main

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func newAlertFixture(t *testing.T) (*nativeFixture, string) {
	t.Helper()
	nf := newNativeFixture(t)
	dir := shortTempDir(t)
	nf.n.UseAlertWatermark(filepath.Join(dir, "native"))
	nf.web.notifier.UseAlertWatermark(filepath.Join(dir, "web"))
	nf.alerts()
	nf.run(1)
	return nf, dir
}

func (nf *nativeFixture) alerts(ids ...string) {
	nf.src.set(func(s *PushState) { s.Connected, s.AlertsReady, s.Alerts = true, true, alertsAt(ids...) })
	base := nf.fx.clock.Now().UnixMilli()
	nf.src.set(func(s *PushState) {
		for i := range s.Alerts {
			s.Alerts[i].At += base
		}
	})
}

func (nf *nativeFixture) sent(kind string, clear bool) (out []devicePush) {
	nf.sender.mu.Lock()
	defer nf.sender.mu.Unlock()
	for _, c := range nf.sender.calls {
		if c.p.Kind == kind && c.p.Clear == clear {
			out = append(out, c.p)
		}
	}
	return out
}

func (nf *nativeFixture) receipt(kind, id string) int {
	nf.d.t.Helper()
	return nf.d.do(keyRead, "POST", "/api/device/receipt", map[string]string{"t": kind, "id": id}).Code
}

func TestAnAlertIsPushedOnceAndClearedWhenReadButNotByAnOutage(t *testing.T) {
	nf, _ := newAlertFixture(t)
	nf.alerts("a1")
	nf.run(5)
	nf.src.set(func(s *PushState) { s.Connected, s.AlertsReady, s.Alerts = false, false, nil })
	nf.run(30)
	nf.src.set(func(s *PushState) { s.Connected = true })
	nf.run(30)
	nf.alerts("a1")
	nf.run(10)
	if got := nf.sent(pushAlert, false); len(got) != 1 || got[0].ID != "a1" || got[0].Count != 0 || len(nf.sent(pushAlert, true)) != 0 {
		t.Fatalf("%+v", nf.sender.calls)
	}
	nf.alerts()
	nf.run(4)
	if len(nf.sent(pushAlert, true)) != 0 {
		t.Fatal("cleared before the wait was over")
	}
	nf.run(10)
	if got := nf.sent(pushAlert, true); len(got) != 1 || got[0].ID != "a1" {
		t.Fatalf("%+v", got)
	}
}

func TestSeveralAlertsShareOnePushOneReceiptAndOneClear(t *testing.T) {
	nf, _ := newAlertFixture(t)
	nf.alerts("a1", "a2", "a3")
	nf.run(1)
	if got := nf.sent(pushAlert, false); len(got) != 1 || got[0].ID != "a3" || got[0].Count != 3 {
		t.Fatalf("%+v", got)
	}
	if nf.receipt(pushAlert, "a3") != 200 {
		t.Fatal("receipt refused")
	}
	nf.run(30)
	if phone, laptop := nf.webPushes(); phone != 0 || laptop != 1 {
		t.Fatalf("phone %d laptop %d", phone, laptop)
	}
	nf.alerts("a1")
	nf.run(20)
	if len(nf.sent(pushAlert, true)) != 0 {
		t.Fatal("cleared while one of its alerts is unread")
	}
	nf.alerts()
	nf.run(20)
	if len(nf.sent(pushAlert, true)) != 1 {
		t.Fatal("not cleared")
	}
}

func TestNativeAlertsFollowTheWatermarkAcrossRestarts(t *testing.T) {
	nf := newNativeFixture(t)
	mark := filepath.Join(shortTempDir(t), "native")
	restart := func() {
		nf.n = newDeviceNotifier(nf.fx.app.devices, nf.sender, nf.src, nf.fx.clock.Now, nf.n.log)
		nf.n.UseAlertWatermark(mark)
	}
	set := func(ids ...string) {
		nf.src.set(func(s *PushState) { s.Connected, s.AlertsReady, s.Alerts = true, true, alertsAt(ids...) })
	}
	restart()
	set("a1")
	nf.run(3)
	if len(nf.sent(pushAlert, false)) != 0 {
		t.Fatal("the first start pushed the backlog")
	}
	restart()
	set("a1", "a2", "a3")
	nf.run(3)
	if got := nf.sent(pushAlert, false); len(got) != 1 || got[0].ID != "a3" || got[0].Count != 2 {
		t.Fatalf("%+v", got)
	}
	restart()
	nf.run(3)
	if len(nf.sent(pushAlert, false)) != 1 {
		t.Fatal("a restart replayed alerts")
	}
}

func TestAlertsAndCodesWithoutAReceiptAreWebPushedEvenAcrossAnOutage(t *testing.T) {
	nf, _ := newAlertFixture(t)
	nf.alerts("a1")
	nf.run(2)
	nf.src.set(func(s *PushState) { s.Connected, s.AlertsReady, s.Alerts = false, false, nil })
	nf.run(45)
	if phone, _ := nf.webPushes(); phone != 0 {
		t.Fatal("pushed an alert the broker cannot confirm")
	}
	nf.alerts("a1")
	nf.run(3)
	if phone, _ := nf.webPushes(); phone != 1 {
		t.Fatalf("the alert reached the phone %d times", phone)
	}
	nf.src.set(func(s *PushState) { s.DeviceCodes = []string{"dc1"} })
	nf.run(15)
	if phone, _ := nf.webPushes(); phone != 2 {
		t.Fatalf("the code did not reach the phone: %d", phone)
	}
}

func TestADeviceCodeIsPushedReceiptedAndCleared(t *testing.T) {
	nf, _ := newAlertFixture(t)
	nf.src.set(func(s *PushState) { s.DeviceCodes = []string{"dc1"} })
	nf.run(2)
	if nf.receipt(pushDeviceCode, "dc1") != 200 || nf.receipt(pushAlert, "dc1") != 404 {
		t.Fatal("receipt kinds are mixed")
	}
	nf.run(20)
	if phone, laptop := nf.webPushes(); phone != 0 || laptop != 1 {
		t.Fatalf("phone %d laptop %d", phone, laptop)
	}
	nf.src.set(func(s *PushState) { s.DeviceCodes = nil })
	nf.run(10)
	if len(nf.sent(pushDeviceCode, false)) != 1 || len(nf.sent(pushDeviceCode, true)) != 1 {
		t.Fatalf("%+v", nf.sender.calls)
	}
}

func TestAReceiptCannotStandInForAnApprovalOrAnotherNode(t *testing.T) {
	nf, _ := newAlertFixture(t)
	nf.pending(true, 41)
	nf.run(1)
	for _, body := range []map[string]string{{"t": pushApproval, "id": "41"}, {"t": pushAlert, "id": ""}, {"t": pushAlert, "id": "a b"}} {
		if rec := nf.d.do(keyRead, "POST", "/api/device/receipt", body); rec.Code != 400 {
			t.Errorf("%v: %d", body, rec.Code)
		}
	}
	nf.alerts("a1")
	nf.run(1)
	nf.receipt(pushAlert, "a1")
	if !nf.n.Acked("nPHONE", pushAlert, "a1") || nf.n.Acked("nLAPTOP", pushAlert, "a1") || nf.n.Acked("nPHONE", pushApproval, "a1") {
		t.Fatal("receipt not tied to its node and kind")
	}
}

func TestAnAlertWithAnOddIDIsLeftToWebPush(t *testing.T) {
	nf, _ := newAlertFixture(t)
	nf.alerts("bad id!")
	nf.src.set(func(s *PushState) { s.DeviceCodes = []string{"bad code!"} })
	nf.run(20)
	if len(nf.sender.calls) != 0 {
		t.Fatalf("%+v", nf.sender.calls)
	}
	if phone, _ := nf.webPushes(); phone != 2 {
		t.Fatalf("web pushes %d", phone)
	}
}

func TestNativePayloadsHoldOnlyTypeIDAndCount(t *testing.T) {
	at := time.Unix(0, 0)
	for want, p := range map[string]devicePush{
		"alert BROKER_ALERT":           {Kind: pushAlert, ID: "0123456789", Expires: at},
		"alert BROKER_ALERT n":         {Kind: pushAlert, ID: "0123456789", Count: 3, Expires: at},
		"devicecode BROKER_DEVICECODE": {Kind: pushDeviceCode, ID: "0123456789", Expires: at},
		"approval BROKER_PENDING":      {Kind: pushApproval, ID: "0123456789", Expires: at},
		"alert-clear ":                 {Kind: pushAlert, ID: "0123456789", Clear: true},
		"devicecode-clear ":            {Kind: pushDeviceCode, ID: "0123456789", Clear: true},
		"clear ":                       {Kind: pushApproval, ID: "0123456789", Clear: true},
	} {
		var got map[string]any
		if err := json.Unmarshal(apnsPayload(p), &got); err != nil {
			t.Fatal(err)
		}
		aps := got["aps"].(map[string]any)
		category, _ := aps["category"].(string)
		desc := got["t"].(string) + " " + category
		if n, ok := got["n"]; ok {
			desc += " n"
			if n != float64(3) {
				t.Errorf("count %v", n)
			}
		}
		keys := []string{}
		for k := range got {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		if desc != want || got["id"] != "0123456789" || strings.Trim(strings.Join(keys, ","), ",") != map[bool]string{true: "aps,id,n,t", false: "aps,id,t"}[p.Count > 1] {
			t.Errorf("%q: %v", want, got)
		}
	}
}

func TestABlinkInTheAlertListDoesNotAddUpToAClear(t *testing.T) {
	nf, _ := newAlertFixture(t)
	nf.alerts("a1")
	nf.run(1)
	for range 4 {
		nf.alerts()
		nf.run(3)
		nf.alerts("a1")
		nf.run(1)
	}
	if len(nf.sent(pushAlert, true)) != 0 {
		t.Fatal("a live alert was cleared")
	}
}

func TestAHeldAlertIsDroppedWhenReadAndSentWhenNativePushGoesOff(t *testing.T) {
	nf, _ := newAlertFixture(t)
	nf.alerts("a1")
	nf.run(3)
	nf.alerts()
	nf.run(30)
	if phone, _ := nf.webPushes(); phone != 0 {
		t.Fatal("an alert already read was web pushed")
	}
	nf.alerts("a2")
	nf.run(2)
	nf.setToken("")
	nf.run(15)
	if phone, _ := nf.webPushes(); phone != 1 {
		t.Fatalf("the held alert reached the phone %d times", phone)
	}
}

func (nf *nativeFixture) restartWeb(dir string) {
	nf.web.restart(filepath.Join(dir, "web"))
	nf.web.notifier.src, nf.web.notifier.clock, nf.web.notifier.native = nf.src, nf.fx.clock.Now, nf.n
}

func TestARestartWhileAnAlertIsHeldStillWebPushesIt(t *testing.T) {
	for _, outage := range []bool{false, true} {
		nf, dir := newAlertFixture(t)
		nf.sender.status = 503
		nf.fx.clock.Advance(time.Second)
		nf.alerts("a1")
		nf.run(5)
		if outage {
			nf.src.set(func(s *PushState) { s.Connected, s.AlertsReady = false, false })
			nf.run(30)
		}
		nf.n = newDeviceNotifier(nf.fx.app.devices, nf.sender, nf.src, nf.fx.clock.Now, nf.n.log)
		nf.n.UseAlertWatermark(filepath.Join(dir, "native"))
		nf.restartWeb(dir)
		nf.src.set(func(s *PushState) { s.Connected, s.AlertsReady = true, true })
		nf.run(15)
		if phone, _ := nf.webPushes(); phone != 1 {
			t.Fatalf("outage %v: the alert reached the phone %d times", outage, phone)
		}
		nf.restartWeb(dir)
		nf.run(15)
		if phone, _ := nf.webPushes(); phone != 1 {
			t.Fatalf("outage %v: replayed after it was sent: %d", outage, phone)
		}
	}
}

func TestAnAckedAlertIsNotReplayedByARestart(t *testing.T) {
	nf, dir := newAlertFixture(t)
	nf.fx.clock.Advance(time.Second)
	nf.alerts("a1")
	nf.run(1)
	nf.receipt(pushAlert, "a1")
	nf.run(2)
	nf.restartWeb(dir)
	nf.run(15)
	if phone, laptop := nf.webPushes(); phone != 0 || laptop != 1 {
		t.Fatalf("phone %d laptop %d", phone, laptop)
	}
}

func TestAHeldApprovalSurvivesAnOutageAndALateReplay(t *testing.T) {
	nf, _ := newAlertFixture(t)
	nf.sender.status = 503
	nf.pending(true, 41)
	nf.run(3)
	nf.pending(false)
	nf.run(40)
	nf.pending(true)
	nf.run(3)
	nf.pending(true, 41)
	nf.run(5)
	if phone, _ := nf.webPushes(); phone != 1 {
		t.Fatalf("the request reached the phone %d times", phone)
	}
}
