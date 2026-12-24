package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAFailedNativePushIsRetriedAFewTimesWhileLive(t *testing.T) {
	for name, set := range map[string]func(*fakeDeviceSender){
		"503": func(s *fakeDeviceSender) { s.status = 503 }, "429": func(s *fakeDeviceSender) { s.status = 429 },
		"down":    func(s *fakeDeviceSender) { s.status, s.err = 0, errors.New("down") },
		"expired": func(s *fakeDeviceSender) { s.status, s.reason = 403, "ExpiredProviderToken" },
	} {
		nf := newNativeFixture(t)
		set(nf.sender)
		nf.pending(true, 41)
		nf.run(300)
		if got := len(nf.sent(pushApproval, false)); got != 1+deviceRetries {
			t.Errorf("%s: %d attempts", name, got)
		}
	}
	nf := newNativeFixture(t)
	nf.sender.status = 503
	nf.pending(true, 41)
	nf.run(5)
	nf.sender.status = 200
	nf.run(100)
	if got := len(nf.sent(pushApproval, false)); got != 2 {
		t.Errorf("%d attempts after a recovery", got)
	}
}

func TestRetriesStopWhenPointless(t *testing.T) {
	for name, act := range map[string]func(*nativeFixture){
		"decided": func(nf *nativeFixture) { nf.pending(true) },
		"outage":  func(nf *nativeFixture) { nf.pending(false) },
		"acked":   func(nf *nativeFixture) { nf.n.Ack([]string{"nPHONE"}, pushApproval, "41") },
		"acked on the second node": func(nf *nativeFixture) {
			if _, err := nf.fx.app.devices.BindNode(nf.d.id, "nTABLET", ""); err != nil {
				nf.d.t.Fatal(err)
			}
			nf.n.Ack([]string{"nTABLET"}, pushApproval, "41")
		},
	} {
		nf := newNativeFixture(t)
		nf.sender.status = 503
		nf.pending(true, 41)
		nf.run(3)
		act(nf)
		nf.run(100)
		if got := len(nf.sent(pushApproval, false)); got != 1 {
			t.Errorf("%s: %d attempts", name, got)
		}
	}
	nf := newNativeFixture(t)
	nf.sender.status = 400
	nf.pending(true, 41)
	nf.run(100)
	if got := len(nf.sent(pushApproval, false)); got != 1 {
		t.Errorf("a permanent refusal was retried: %d", got)
	}
}

func TestAlertsAndCodesAreRetriedToo(t *testing.T) {
	nf, _ := newAlertFixture(t)
	nf.sender.status = 503
	nf.alerts("a1")
	nf.src.set(func(s *PushState) { s.DeviceCodes = []string{"dc1"} })
	nf.run(15)
	if a, c := len(nf.sent(pushAlert, false)), len(nf.sent(pushDeviceCode, false)); a != 2 || c != 2 {
		t.Fatalf("alerts %d codes %d", a, c)
	}
}

type hangingSender struct {
	fakeDeviceSender
	hang    chan struct{}
	hangFor func(devicePush) bool
}

func (h *hangingSender) Send(ctx context.Context, d Device, p devicePush) (int, string, error) {
	if h.hangFor(p) {
		<-h.hang
	}
	return h.fakeDeviceSender.Send(ctx, d, p)
}

func TestAHungSendDelaysNeitherNewRequestsNorOrdering(t *testing.T) {
	nf := newNativeFixture(t)
	h := &hangingSender{fakeDeviceSender: fakeDeviceSender{status: 200}, hang: make(chan struct{})}
	h.hangFor = func(p devicePush) bool { return p.ID == "1" && !p.Clear }
	nf.n.sender = h
	tick := func(n int) {
		for range n {
			nf.n.Poll(t.Context())
			nf.fx.clock.Advance(time.Second)
		}
	}
	got := func(id string, clear bool) bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, c := range h.calls {
			if c.p.ID == id && c.p.Clear == clear {
				return true
			}
		}
		return false
	}
	nf.pending(true, 1)
	tick(1)
	nf.pending(true, 2)
	tick(1)
	waitFor(t, "the second request", func() bool { return got("2", false) })
	tick(35)
	nf.src.set(func(s *PushState) { s.Pending, s.Gen = []int{1, 2}, 9 })
	tick(1)
	nf.n.mu.Lock()
	first := nf.n.open[deviceEvent{pushApproval, "1"}]
	if first == nil || first.gen != 0 {
		t.Error("a clear or a second push overtook the first")
	}
	nf.n.mu.Unlock()
	nf.src.set(func(s *PushState) { s.Pending = []int{2} })
	tick(20)
	close(h.hang)
	nf.n.wg.Wait()
	tick(2)
	nf.n.wg.Wait()
	if !got("1", true) {
		t.Fatal("never cleared")
	}
}

func TestAPushWaitsForItsOwnClear(t *testing.T) {
	nf := newNativeFixture(t)
	nf.pending(true, 1)
	nf.run(1)
	h := &hangingSender{fakeDeviceSender: fakeDeviceSender{status: 200}, hang: make(chan struct{}), hangFor: func(p devicePush) bool { return p.Clear }}
	nf.n.sender = h
	nf.pending(true)
	for range 8 {
		nf.n.Poll(t.Context())
		nf.fx.clock.Advance(time.Second)
	}
	nf.pending(true, 1)
	nf.n.Poll(t.Context())
	nf.n.mu.Lock()
	reopened := len(nf.n.open)
	nf.n.mu.Unlock()
	if reopened != 0 {
		t.Fatal("pushed again while its clear was on its way")
	}
	close(h.hang)
	nf.n.wg.Wait()
	nf.n.Poll(t.Context())
	nf.n.wg.Wait()
	if last := h.calls[len(h.calls)-1]; last.p.Clear || len(nf.n.clearing) != 0 {
		t.Fatalf("%+v", h.calls)
	}
}

func TestAReconnectPushesALiveRequestAgainAndNeedsANewReceipt(t *testing.T) {
	nf := newNativeFixture(t)
	nf.src.set(func(s *PushState) { s.Gen = 1 })
	nf.pending(true, 41)
	nf.run(1)
	nf.n.Ack([]string{"nPHONE"}, pushApproval, "41")
	nf.src.set(func(s *PushState) { s.Gen, s.Connected, s.Pending = 1, false, []int{41} })
	nf.run(3)
	nf.src.set(func(s *PushState) { s.Gen = 2 })
	nf.run(40)
	if len(nf.sent(pushApproval, false)) != 1 {
		t.Fatal("pushed while disconnected")
	}
	nf.src.set(func(s *PushState) { s.Connected = true })
	nf.run(40)
	if got := nf.sent(pushApproval, false); len(got) != 2 || len(nf.sent(pushApproval, true)) != 0 {
		t.Fatalf("%+v", nf.sender.calls)
	}
	if nf.n.Acked("nPHONE", pushApproval, "41") {
		t.Fatal("the old receipt still counts")
	}
}

func TestPushStateCarriesTheConnectionGeneration(t *testing.T) {
	fx := newFixture(t)
	if got := fx.broker.PushState().Gen; got != fx.broker.gen || got == 0 {
		t.Fatal(got)
	}
}

func TestAStaleDecisionIsToldFromAGoneOne(t *testing.T) {
	fx, d := deviceFixture(t)
	fx.addPending(plainAdd(fx, 41, nil))
	if rec := d.do(keyRead, "POST", "/api/device/decide", map[string]any{"id": 99, "fingerprint": "old", "decision": "deny"}); rec.Code != 409 || decodeBody(t, rec)["code"] != nil {
		t.Fatalf("called gone before the replay: %d %s", rec.Code, rec.Body)
	}
	fx.clock.Advance(clearAfter)
	for want, body := range map[string]map[string]any{
		"stale": {"id": 41, "fingerprint": "old", "decision": "deny"},
		"gone":  {"id": 99, "fingerprint": "old", "decision": "deny"},
	} {
		rec := d.do(keyRead, "POST", "/api/device/decide", body)
		if rec.Code != http.StatusConflict || decodeBody(t, rec)["code"] != want {
			t.Errorf("%s: %d %s", want, rec.Code, rec.Body)
		}
	}
}

func TestQuickApproveCountsEveryCoveredField(t *testing.T) {
	plain := func() event {
		return event{Argv: []string{"ls"}, Cwd: "/a", AWS: &awsID{Profile: "p", AccountID: "1", RoleName: "r"}}
	}
	if why := quickRefusal(plain()); why != "" {
		t.Fatal(why)
	}
	long := strings.Repeat("a", 4000)
	tooLong := strings.Repeat("a", quickCommandLimit)
	for name, set := range map[string]func(*event, string){
		"cwd": func(e *event, v string) { e.Cwd = v }, "aws profile": func(e *event, v string) { e.AWS.Profile = v },
		"aws account": func(e *event, v string) { e.AWS.AccountID = v }, "aws role": func(e *event, v string) { e.AWS.RoleName = v },
		"argv": func(e *event, v string) { e.Argv = []string{v} },
		"profile": func(e *event, v string) { e.Profile = v }, "credential": func(e *event, v string) { e.Credentials = []string{v} },
		"details": func(e *event, v string) { e.Details = v },
	} {
		bads := []string{"a\u202eb", "a\x7fb", tooLong}
		if name != "details" {
			bads = append(bads, "a\nb")
		}
		for _, bad := range bads {
			e := plain()
			set(&e, bad)
			if quickRefusal(e) == "" {
				t.Errorf("%s: accepted %.10q", name, bad)
			}
		}
		e := plain()
		set(&e, long)
		if why := quickRefusal(e); why != "" {
			t.Errorf("%s: refused a long value: %s", name, why)
		}
	}
	e := plain()
	e.Details = "first line\n\nthird line\n"
	if why := quickRefusal(e); why != "" {
		t.Errorf("multi-line details refused: %s", why)
	}
	for _, bad := range []string{"a\r\nb", "a\n\u202eb", "a\n\x1b[2Jb"} {
		e.Details = bad
		if quickRefusal(e) == "" {
			t.Errorf("details: accepted %q", bad)
		}
	}
}

func TestAFailedWatermarkSaveIsTriedAgain(t *testing.T) {
	dir := shortTempDir(t)
	w := newAlertWatch()
	w.use(filepath.Join(dir, "missing", "mark"))
	st := PushState{Connected: true, AlertsReady: true, Alerts: alertsAt("a1")}
	w.fresh(st, time.Now())
	log := slogTo(&syncBuffer{})
	w.save(0, log)
	w.path = filepath.Join(dir, "mark")
	w.save(0, log)
	if got, ok := readWatermark(w.path); !ok || got != 100 {
		t.Fatalf("%d %v", got, ok)
	}
}

func TestTheOldestHeldAlertSetsTheWatermark(t *testing.T) {
	n := &Notifier{waiting: map[string][]waitingPush{"x": {{at: 300}, {at: 200}, {at: 400}, {}}, "y": {{at: 250}}}}
	if got := n.oldestHeldAlertLocked(); got != 200 {
		t.Fatal(got)
	}
	if got := (&Notifier{}).oldestHeldAlertLocked(); got != 0 {
		t.Fatal(got)
	}
}

func TestRevokingADeviceStopsItsSessionBetweenSteps(t *testing.T) {
	tf, d := newDeviceSessionFixture(t)
	s := Session{CredID: deviceCred(d.id), NodeID: "nPHONE"}
	if tf.app.revokedGate(Session{CredID: "passkey"}) != nil {
		t.Fatal("a passkey session got a device gate")
	}
	if err := tf.app.revokedGate(s)(stepAgent); err != nil {
		t.Fatal(err)
	}
	machine := localMachine
	if _, err := tf.app.devices.Revoke(d.id); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/", nil)
	status, out, _ := tf.app.createSession(r, s, newSessionBody{Machine: &machine, Label: "x", Cwd: "/srv/app", Kind: "claude", Prompt: "hi"})
	if status != http.StatusBadGateway || out["step"] != stepAgent || len(tf.argvs()) != 1 {
		t.Fatalf("%d %v %q", status, out, tf.argvs())
	}
}

func TestARefusedSessionIsLoggedWithItsStatus(t *testing.T) {
	tf, d := newDeviceSessionFixture(t)
	d.do(keyFull, "POST", "/api/device/session/new", alertSession(map[string]any{"kind": "bash"}))
	if !strings.Contains(tf.logs.String(), "status=400") {
		t.Fatal("a refusal reads as a start")
	}
}

func TestADecisionDuringAnOutageIsNeverCalledGone(t *testing.T) {
	fx, d := deviceFixture(t)
	fx.addPending(plainAdd(fx, 41, nil))
	fx.clock.Advance(time.Minute)
	fp := fx.fp(41)
	fx.cancel()
	waitFor(t, "disconnect", func() bool { return !fx.broker.Snapshot().Connected })
	for key, decision := range map[deviceKey]string{keyQuick: "approve", keyFull: "approve", keyRead: "deny"} {
		rec := d.do(key, "POST", "/api/device/decide", map[string]any{"id": 41, "fingerprint": fp, "decision": decision})
		if rec.Code != http.StatusServiceUnavailable || decodeBody(t, rec)["code"] != nil {
			t.Errorf("%s: %d %s", key, rec.Code, rec.Body)
		}
	}
}

func TestAClockRefusalSaysSoOnlyToItsOwnDevice(t *testing.T) {
	fx, d := deviceFixture(t)
	fx.clock.Advance(time.Hour)
	send := func(off time.Duration, opts ...reqOpt) *httptest.ResponseRecorder {
		ts, nonce := strconv.FormatInt(fx.clock.Now().Add(off).UnixMilli(), 10), "nonce-clock-0000000"+strconv.Itoa(int(off))
		return fx.serve("GET", "/api/device/pending", []byte{}, append([]reqOpt{withHeader(deviceHeader, d.id), withHeader(deviceTimeHeader, ts), withHeader(deviceNonceHeader, nonce), withHeader(deviceSigHeader, "x")}, opts...)...)
	}
	for off, want := range map[time.Duration]any{6 * time.Second: "clock", -3 * time.Minute: "clock", 0: nil} {
		if rec := send(off); rec.Code != 401 || decodeBody(t, rec)["code"] != want {
			t.Errorf("%v: %d %s", off, rec.Code, rec.Body)
		}
	}
	if rec := send(6*time.Second, withNode(tabletAddr)); rec.Code != 401 || decodeBody(t, rec)["code"] != nil {
		t.Errorf("another node: %s", rec.Body)
	}
	if rec := send(6*time.Second, withHeader(deviceHeader, "nope")); rec.Code != 401 || decodeBody(t, rec)["code"] != nil {
		t.Errorf("unknown device: %s", rec.Body)
	}
}

func TestReconnectsDoNotFloodThePhone(t *testing.T) {
	nf := newNativeFixture(t)
	nf.pending(true, 41)
	for i := range 60 {
		nf.src.set(func(s *PushState) { s.Gen = uint64(i) })
		nf.run(2)
	}
	if got := len(nf.sent(pushApproval, false)); got < 2 || got > 5 {
		t.Fatalf("%d pushes in two minutes", got)
	}
}

func TestABadDeviceIsNotRetried(t *testing.T) {
	nf := newNativeFixture(t)
	nf.sender.status, nf.sender.err = 0, errBadDevice
	nf.pending(true, 41)
	nf.run(100)
	if got := len(nf.sent(pushApproval, false)); got != 1 {
		t.Fatal(got)
	}
}

func TestANonceOutlivesItsTimestamp(t *testing.T) {
	c := newFakeClock()
	b := newNonceBook(c.Now)
	b.use("d", "n")
	c.Advance(deviceClockSkew + deviceClockAhead)
	if b.use("d", "n") {
		t.Fatal("a nonce was forgotten while its timestamp still passes")
	}
}

func TestAFetchDuringAnOutageIsNeverAnsweredOver(t *testing.T) {
	fx, d := deviceFixture(t)
	get := func() int { return d.do(keyRead, "GET", "/api/device/request?id=41", nil).Code }
	if got := get(); got != http.StatusServiceUnavailable {
		t.Fatalf("before the replay: %d", got)
	}
	fx.clock.Advance(clearAfter)
	if got := get(); got != http.StatusNotFound {
		t.Fatalf("over: %d", got)
	}
	fx.addPending(plainAdd(fx, 41, nil))
	if got := get(); got != http.StatusOK {
		t.Fatalf("live: %d", got)
	}
	fx.cancel()
	waitFor(t, "disconnect", func() bool { return !fx.broker.Snapshot().Connected })
	if got := get(); got != http.StatusServiceUnavailable {
		t.Fatalf("down: %d", got)
	}
}

func TestAnExpiredReplyDoesNotDropANewerProviderToken(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	var s *apnsSender
	srv := newLoopbackServer(t, func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		s.token = "newer"
		s.mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"reason":"ExpiredProviderToken"}`))
	})
	clock := newFakeClock()
	var err error
	s, err = loadAPNs(APNsConfig{KeyPath: writeAPNsKey(t, key, 0o600), KeyID: "ABCDEFGHIJ", TeamID: "KLMNOPQRST", Topic: "dev.example.broker"}, srv.Client(), clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	s.hosts = map[string]string{apnsSandbox: srv.URL}
	_, _, _ = s.Send(t.Context(), Device{PushToken: strings.Repeat("0f", 32), PushEnv: apnsSandbox}, devicePush{Kind: pushApproval, ID: "1"})
	if s.token != "newer" {
		t.Fatal("another send's token was dropped")
	}
}
