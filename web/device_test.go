package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type softDevice struct {
	t    *testing.T
	fx   *fixture
	id   string
	keys map[deviceKey]*ecdsa.PrivateKey
	seq  int
}

func newSoftDevice(t *testing.T, fx *fixture) *softDevice {
	t.Helper()
	d := &softDevice{t: t, fx: fx, keys: map[deviceKey]*ecdsa.PrivateKey{}}
	for _, name := range deviceKeys {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		d.keys[name] = k
	}
	return d
}

func (d *softDevice) public() map[deviceKey]string {
	out := map[deviceKey]string{}
	for name, k := range d.keys {
		raw, err := k.PublicKey.Bytes()
		if err != nil {
			d.t.Fatal(err)
		}
		out[name] = b64(raw)
	}
	return out
}

func (d *softDevice) sign(name deviceKey, msg []byte) string {
	sum := sha256.Sum256(msg)
	sig, err := ecdsa.SignASN1(rand.Reader, d.keys[name], sum[:])
	if err != nil {
		d.t.Fatal(err)
	}
	return b64(sig)
}

func (d *softDevice) enrollBody(code string) map[string]any {
	pub := d.public()
	proofs := map[deviceKey]string{}
	for _, name := range deviceKeys {
		proofs[name] = d.sign(name, enrollMessage(testOrigin, code, pub))
	}
	return map[string]any{"code": code, "label": "iPhone", "keys": pub, "proofs": proofs}
}

func (d *softDevice) enroll() *softDevice {
	d.t.Helper()
	code, _, err := d.fx.codes.Issue()
	if err != nil {
		d.t.Fatal(err)
	}
	rec := d.fx.serve("POST", "/api/device/enroll", d.enrollBody(code))
	if rec.Code != http.StatusOK {
		d.t.Fatalf("enroll %d %s", rec.Code, rec.Body)
	}
	d.id = decodeBody(d.t, rec)["id"].(string)
	return d
}

func (d *softDevice) do(name deviceKey, method, target string, body any, opts ...reqOpt) *httptest.ResponseRecorder {
	d.t.Helper()
	raw := []byte{}
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	d.seq++
	ts, nonce := strconv.FormatInt(d.fx.clock.Now().UnixMilli(), 10), fmt.Sprintf("nonce-%016d", d.seq)
	base := []reqOpt{
		withHeader(deviceHeader, d.id), withHeader(deviceTimeHeader, ts), withHeader(deviceNonceHeader, nonce),
		withHeader(deviceSigHeader, d.sign(name, requestMessage(testOrigin, d.id, method, target, ts, nonce, raw))),
	}
	return d.fx.serve(method, target, raw, append(base, opts...)...)
}

func (d *softDevice) decide(name deviceKey, decision string, id int) *httptest.ResponseRecorder {
	d.t.Helper()
	return d.do(name, "POST", "/api/device/decide", map[string]any{"id": id, "fingerprint": d.fx.fp(id), "decision": decision})
}

func (d *softDevice) unlock() reqOpt {
	d.t.Helper()
	rec := d.do(keyFull, "POST", "/api/device/unlock", nil)
	if rec.Code != http.StatusOK {
		d.t.Fatalf("unlock %d %s", rec.Code, rec.Body)
	}
	return withHeader("Authorization", "Bearer "+decodeBody(d.t, rec)["session"].(string))
}

func deviceFixture(t *testing.T) (*fixture, *softDevice) {
	t.Helper()
	fx := newFixtureWith(t, withDevices(t))
	return fx, newSoftDevice(t, fx).enroll()
}

func withDevices(t *testing.T) func(*fixture, *AppDeps) {
	return func(fx *fixture, d *AppDeps) {
		store, err := openDeviceStore(filepath.Join(fx.dir, "devices.json"), fx.clock.Now)
		if err != nil {
			t.Fatal(err)
		}
		d.Devices = store
	}
}

func TestDeviceEnrollmentNeedsALiveCodeAndProofOfEveryKeyAndIsSingleUse(t *testing.T) {
	fx := newFixtureWith(t, withDevices(t))
	d := newSoftDevice(t, fx)
	if rec := fx.serve("POST", "/api/device/enroll", d.enrollBody("AAAAA-AAAAA")); rec.Code != http.StatusForbidden {
		t.Fatalf("no code issued: %d", rec.Code)
	}
	code, _, _ := fx.codes.Issue()
	for _, name := range deviceKeys {
		body := d.enrollBody(code)
		body["proofs"].(map[deviceKey]string)[name] = d.sign(name, []byte("other"))
		if rec := fx.serve("POST", "/api/device/enroll", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("bad %s proof: %d", name, rec.Code)
		}
	}
	if rec := fx.serve("POST", "/api/device/enroll", d.enrollBody(code)); rec.Code != http.StatusOK {
		t.Fatalf("enroll: %d %s", rec.Code, rec.Body)
	}
	if rec := fx.serve("POST", "/api/device/enroll", newSoftDevice(t, fx).enrollBody(code)); rec.Code != http.StatusForbidden {
		t.Fatalf("reused code: %d", rec.Code)
	}
	if info, err := os.Stat(filepath.Join(fx.dir, "devices.json")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("devices.json mode: %v %v", info, err)
	}
}

func TestOneKeyCannotServeTwoRoles(t *testing.T) {
	fx := newFixtureWith(t, withDevices(t))
	d := newSoftDevice(t, fx)
	d.keys[keyFull] = d.keys[keyRead]
	code, _, _ := fx.codes.Issue()
	if rec := fx.serve("POST", "/api/device/enroll", d.enrollBody(code)); rec.Code != http.StatusConflict {
		t.Fatalf("shared key: %d %s", rec.Code, rec.Body)
	}
	if !fx.codes.Valid(code) {
		t.Fatal("a refused enrollment spent the code")
	}
	key := d.public()[keyRead]
	for _, alias := range []string{key + "\n", key[:20] + "\n" + key[20:], key + "="} {
		if _, err := parseDeviceKey(alias); err == nil {
			t.Fatalf("a second spelling of a key was accepted: %q", alias)
		}
	}
	first := newSoftDevice(t, fx).enroll()
	thief := newSoftDevice(t, fx)
	thief.keys[keyQuick] = first.keys[keyQuick]
	code, _, _ = fx.codes.Issue()
	if rec := fx.serve("POST", "/api/device/enroll", thief.enrollBody(code)); rec.Code != http.StatusConflict {
		t.Fatalf("key of another device: %d", rec.Code)
	}
}

func TestDeviceKeysHaveOnlyTheirOwnPowers(t *testing.T) {
	fx, d := deviceFixture(t)
	root := map[string]any{"root": true}
	long := map[string]any{"argv": []string{"echo", strings.Repeat("x", 7000)}, "credentials": []string{"OP_SERVICE_ACCOUNT_TOKEN"}}
	hidden := map[string]any{"argv": []string{"echo", "a\nrm -rf x"}}
	bidi := map[string]any{"argv": []string{"echo", "a\u202eb"}}
	details := map[string]any{"details": "2 bytes\n+ a line\n"}
	write := map[string]any{"action": writeFilePrefix + "/tmp/x", "argv": []string{}}
	cases := []struct {
		name     string
		key      deviceKey
		decision string
		extra    map[string]any
		want     int
	}{
		{"read denies", keyRead, "deny", nil, 200},
		{"read cannot approve", keyRead, "approve", nil, 403},
		{"quick approves a plain command", keyQuick, "approve", nil, 200},
		{"quick approves with a one-line note", keyQuick, "approve", map[string]any{"details": "not with these credentials"}, 200},
		{"quick denies root", keyQuick, "deny", root, 200},
		{"quick cannot approve root", keyQuick, "approve", root, 403},
		{"quick approves a long command", keyQuick, "approve", long, 200},
		{"quick cannot approve a multi-line command", keyQuick, "approve", hidden, 403},
		{"quick cannot approve bidi text", keyQuick, "approve", bidi, 403},
		{"quick cannot approve right-to-left letters", keyQuick, "approve", map[string]any{"argv": []string{"rsync", "\u05d0/1", "\u05d0/2"}}, 403},
		{"quick cannot approve look-alikes", keyQuick, "approve", map[string]any{"argv": []string{"g\u0456t"}}, 403},
		{"quick cannot approve a blank letter", keyQuick, "approve", map[string]any{"argv": []string{"a\u3164b"}}, 403},
		{"quick cannot approve an odd note", keyQuick, "approve", map[string]any{"details": "x\u202ey"}, 403},
		{"quick cannot approve a command past the limit", keyQuick, "approve", map[string]any{"argv": []string{"echo", strings.Repeat("x", quickCommandLimit)}}, 403},
		{"quick approves a long note", keyQuick, "approve", map[string]any{"details": strings.Repeat("x", 4000)}, 200},
		{"quick approves long credentials", keyQuick, "approve", map[string]any{"credentials": []string{strings.Repeat("X", 4000)}}, 200},
		{"quick approves a long profile", keyQuick, "approve", map[string]any{"profile": strings.Repeat("x", 4000)}, 200},
		{"quick approves a long AWS role", keyQuick, "approve", map[string]any{"aws": map[string]any{"profile": "p", "accountId": "1", "roleName": strings.Repeat("x", 4000)}}, 200},
		{"quick cannot approve a carriage return in details", keyQuick, "approve", map[string]any{"details": "a\r\nb"}, 403},
		{"quick cannot approve a tab in details", keyQuick, "approve", map[string]any{"details": "a\n\tb"}, 403},
		{"quick cannot approve a newline in the directory", keyQuick, "approve", map[string]any{"cwd": "/a\n/b"}, 403},
		{"quick approves with credentials", keyQuick, "approve", map[string]any{"credentials": []string{"GH_TOKEN"}}, 200},
		{"quick approves multi-line details", keyQuick, "approve", details, 200},
		{"quick cannot approve a write", keyQuick, "approve", write, 403},
		{"full approves root", keyFull, "approve", root, 200},
		{"full approves a long command", keyFull, "approve", long, 200},
		{"no key may always", keyFull, "always", nil, 400},
	}
	for i, tc := range cases {
		id := 100 + i
		fx.addPending(plainAdd(fx, id, tc.extra))
		before := len(fx.fb.decisions())
		rec := d.decide(tc.key, tc.decision, id)
		if rec.Code != tc.want {
			t.Errorf("%s: %d %s", tc.name, rec.Code, rec.Body)
		}
		fx.barrier()
		sent := len(fx.fb.decisions()) - before
		if want := map[bool]int{true: 1}[tc.want == 200]; sent != want {
			t.Errorf("%s: %d frames reached the broker, want %d", tc.name, sent, want)
		}
	}
}

func TestDeviceDecisionOnAChangedRequestIsStale(t *testing.T) {
	fx, d := deviceFixture(t)
	fx.addPending(plainAdd(fx, 41, nil))
	shown := fx.fp(41)
	fx.fb.send(plainAdd(fx, 41, map[string]any{"argv": []string{"rm", "-rf", "/"}}))
	waitFor(t, "replay", func() bool { e, _ := fx.broker.Pending(41); return len(e.Argv) == 3 && e.Argv[0] == "rm" })
	for _, key := range []deviceKey{keyQuick, keyFull} {
		if rec := d.do(key, "POST", "/api/device/decide", map[string]any{"id": 41, "fingerprint": shown, "decision": "approve"}); rec.Code != http.StatusConflict {
			t.Fatalf("%s: %d", key, rec.Code)
		}
	}
}

// signParts names what was signed separately from what is sent, so each field
// can be made to differ under an otherwise valid signature.
type signParts struct {
	domain, origin, device, method, target, ts, nonce, body string
}

func (d *softDevice) parts(target string) signParts {
	d.seq++
	return signParts{"broker-device v1", testOrigin, d.id, "POST", target, strconv.FormatInt(d.fx.clock.Now().UnixMilli(), 10), fmt.Sprintf("nonce-%016d", d.seq), ""}
}

func (d *softDevice) send(signed, sent signParts, opts ...reqOpt) int {
	d.t.Helper()
	msg := strings.Join([]string{signed.domain, signed.origin, signed.device, signed.method, signed.target, signed.ts, signed.nonce, fmt.Sprintf("%x", sha256.Sum256([]byte(signed.body)))}, "\n")
	base := []reqOpt{withHeader(deviceHeader, sent.device), withHeader(deviceTimeHeader, sent.ts), withHeader(deviceNonceHeader, sent.nonce), withHeader(deviceSigHeader, d.sign(keyRead, []byte(msg)))}
	return d.fx.serve(sent.method, sent.target, []byte(sent.body), append(base, opts...)...).Code
}

func TestRequestAndEnrollMessagesMatchTheFixedVectors(t *testing.T) {
	got := string(requestMessage("https://broker.example.ts.net", "dev123", "POST", "/api/device/decide", "1764417600000", "nonce-1", []byte(`{"id":41,"fingerprint":"abc","decision":"deny"}`)))
	want := "broker-device v1\nhttps://broker.example.ts.net\ndev123\nPOST\n/api/device/decide\n1764417600000\nnonce-1\n2ad8a9a0846fd131dee442c082c67c961bcc2fc3b55b2d0cedc6e835e7991008"
	if got != want {
		t.Fatalf("request message\n%q\n%q", got, want)
	}
	got = string(enrollMessage("https://broker.example.ts.net", "abcde-fghjk", map[deviceKey]string{keyRead: "R", keyQuick: "Q", keyFull: "F"}))
	if got != "broker-device enroll v1\nhttps://broker.example.ts.net\nABCDEFGHJK\nR\nQ\nF" {
		t.Fatalf("enroll message %q", got)
	}
}

func TestEverySignedFieldIsBound(t *testing.T) {
	fx, d := deviceFixture(t)
	fx.addPending(plainAdd(fx, 41, nil))
	other := newSoftDevice(t, fx).enroll()
	path := "/api/device/push"
	body := `{"token":"","env":""}`
	good := d.parts(path)
	good.body = body
	if code := d.send(good, good); code != http.StatusOK {
		t.Fatalf("untampered: %d", code)
	}
	for name, tamper := range map[string]func(*signParts){
		"domain": func(p *signParts) { p.domain = "broker-device v2" },
		"origin": func(p *signParts) { p.origin = "https://other.example" },
		"device": func(p *signParts) { p.device = other.id },
		"method": func(p *signParts) { p.method = "GET" },
		"target": func(p *signParts) { p.target = path + "?x=1" },
		"time":   func(p *signParts) { p.ts = strconv.FormatInt(fx.clock.Now().UnixMilli()+1, 10) },
		"nonce":  func(p *signParts) { p.nonce = "another-nonce-00000000" },
		"body":   func(p *signParts) { p.body = `{"token":"x","env":""}` },
	} {
		sent := d.parts(path)
		sent.body = body
		signed := sent
		tamper(&signed)
		if code := d.send(signed, sent); code != http.StatusUnauthorized {
			t.Errorf("%s signed differently: %d", name, code)
		}
	}
	p := d.parts(path)
	p.body = body
	if code := d.send(p, p, withNode(tabletAddr)); code != http.StatusUnauthorized {
		t.Errorf("another node: %d", code)
	}
	if code := d.send(p, p, withNode(hostAddr)); code != http.StatusForbidden {
		t.Errorf("agent's box: %d", code)
	}
	for _, opt := range []reqOpt{withHeader("Origin", testOrigin), withHeader("Sec-Fetch-Site", "same-origin")} {
		if code := d.send(p, p, opt); code != http.StatusForbidden {
			t.Errorf("browser request: %d", code)
		}
	}
}

func TestTimestampsOutsideTheWindowAndOddNoncesAreRefusedWhenValidlySigned(t *testing.T) {
	fx, d := deviceFixture(t)
	fx.clock.Advance(time.Hour)
	at := func(off time.Duration) string { return strconv.FormatInt(fx.clock.Now().Add(off).UnixMilli(), 10) }
	try := func(ts, nonce string) int {
		p := d.parts("/api/device/pending")
		p.method = "GET"
		p.ts = ts
		if nonce != "" {
			p.nonce = nonce
		}
		return d.send(p, p)
	}
	for ts, want := range map[string]int{at(-deviceClockSkew): 200, at(deviceClockAhead): 200, at(-deviceClockSkew - time.Second): 401, at(deviceClockAhead + time.Second): 401, "": 401, "x": 401} {
		if got := try(ts, ""); got != want {
			t.Errorf("time %q: %d, want %d", ts, got, want)
		}
	}
	for _, nonce := range []string{"short", strings.Repeat("a", 65), "has a space in it ok"} {
		if got := try(at(0), nonce); got != 401 {
			t.Errorf("nonce %q: %d", nonce, got)
		}
	}
}

func TestANonceStaysUsedForAsLongAsItsTimestampCouldPass(t *testing.T) {
	fx, d := deviceFixture(t)
	fx.clock.Advance(time.Hour)
	p := d.parts("/api/device/pending")
	p.method = "GET"
	p.ts = strconv.FormatInt(fx.clock.Now().Add(deviceClockAhead).UnixMilli(), 10)
	if code := d.send(p, p); code != 200 {
		t.Fatal(code)
	}
	for range 4 {
		if code := d.send(p, p); code != 401 {
			t.Fatalf("replay accepted: %d", code)
		}
		fx.clock.Advance(deviceClockSkew/2 + 10*time.Second - time.Second)
	}
	other := newSoftDevice(t, fx).enroll()
	q := other.parts("/api/device/pending")
	q.method, q.nonce = "GET", "shared-nonce-00000000"
	r := d.parts("/api/device/pending")
	r.method, r.nonce = "GET", q.nonce
	if a, b := d.send(r, r), other.send(q, q); a != 200 || b != 200 {
		t.Fatalf("two devices cannot use the same nonce: %d %d", a, b)
	}
}

func TestNonceBookFailsClosedWhenFull(t *testing.T) {
	c := newFakeClock()
	b := newNonceBook(c.Now)
	for i := range maxDeviceNonces {
		if !b.use("d", strconv.Itoa(i)) {
			t.Fatal(i)
		}
	}
	if b.use("d", "one more") {
		t.Fatal("a full book accepted a nonce")
	}
	if !b.use("other", "one more") {
		t.Fatal("one device filled another's page")
	}
	c.Advance(2*deviceClockSkew + time.Second)
	if !b.use("d", "one more") {
		t.Fatal("the book never drains")
	}
}

func TestNothingSignedBeforeARestartIsAccepted(t *testing.T) {
	fx, d := deviceFixture(t)
	p := d.parts("/api/device/unlock")
	if code := d.send(p, p); code != 403 {
		t.Fatalf("read key unlock: %d", code)
	}
	old := d.parts("/api/device/pending")
	old.method = "GET"
	fx.clock.Advance(30 * time.Second)
	fx.app.nonces, fx.app.started = newNonceBook(fx.clock.Now), fx.clock.Now()
	if code := d.send(old, old); code != 401 {
		t.Fatalf("request from before the restart: %d", code)
	}
	if rec := d.do(keyRead, "GET", "/api/device/pending", nil); rec.Code != 200 {
		t.Fatalf("new request: %d", rec.Code)
	}
}

func TestBadRequestsNeverBlockAValidDecisionButStopFillingTheLog(t *testing.T) {
	fx, d := deviceFixture(t)
	fx.addPending(plainAdd(fx, 41, nil))
	for range 50 {
		if rec := fx.serve("GET", "/api/device/pending", nil); rec.Code != 401 {
			t.Fatal(rec.Code)
		}
	}
	if n := strings.Count(fx.logs.String(), "device request refused"); n != failureLimit {
		t.Fatalf("%d refusals logged", n)
	}
	if rec := d.decide(keyQuick, "approve", 41); rec.Code != 200 {
		t.Fatalf("approve after bad requests: %d", rec.Code)
	}
}

func TestNativeSessionWorksWithoutBrowserHeaders(t *testing.T) {
	fx, d := deviceFixture(t)
	for _, key := range []deviceKey{keyRead, keyQuick} {
		if rec := d.do(key, "POST", "/api/device/unlock", nil); rec.Code != http.StatusForbidden {
			t.Fatalf("%s unlocked: %d", key, rec.Code)
		}
	}
	bearer := d.unlock()
	if rec := fx.get("/api/state", bearer); rec.Code != http.StatusOK {
		t.Fatalf("state %d", rec.Code)
	}
	fx.addPending(plainAdd(fx, 41, nil))
	if rec := fx.serve("POST", "/api/approve", map[string]any{"id": 41, "fingerprint": fx.fp(41)}, bearer); rec.Code != http.StatusOK {
		t.Fatalf("approve %d %s", rec.Code, rec.Body)
	}
	fx.clock.Advance(sessionIdle + time.Second)
	if rec := fx.get("/api/state", bearer); rec.Code != http.StatusUnauthorized {
		t.Fatalf("idle session: %d", rec.Code)
	}
}

func TestSessionsDoNotCrossBetweenCookieAndBearer(t *testing.T) {
	fx, d := deviceFixture(t)
	cookie := fx.session("nPHONE")
	if rec := fx.get("/api/state", withHeader("Authorization", "Bearer "+cookie)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a cookie session worked as a bearer: %d", rec.Code)
	}
	if rec := fx.serve("POST", "/api/lock", nil, withHeader("Authorization", "Bearer "+cookie)); rec.Code != http.StatusForbidden {
		t.Fatalf("a cookie session skipped the forgery check: %d", rec.Code)
	}
	bearer := d.unlock()
	var token string
	for id, s := range fx.sessions.byID {
		if s.Native {
			token = id
		}
	}
	if rec := fx.post("/api/ping", nil, withCookie(token)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a native session worked as a cookie: %d", rec.Code)
	}
	for _, opt := range []reqOpt{withHeader("Origin", "https://evil.example"), withHeader("Sec-Fetch-Site", "cross-site"), withCookie("x")} {
		if rec := fx.serve("POST", "/api/lock", nil, bearer, opt); rec.Code != http.StatusForbidden {
			t.Fatalf("a browser-shaped bearer request passed: %d", rec.Code)
		}
	}
}

func TestRevokingADeviceEndsItsSessionsAndKeys(t *testing.T) {
	fx, d := deviceFixture(t)
	bearer := d.unlock()
	admin := &adminAPI{codes: fx.codes, creds: fx.creds, sessions: fx.sessions, terms: fx.app.terms, push: fx.push, devices: fx.app.devices, log: fx.app.log}
	rec := httptest.NewRecorder()
	admin.handler().ServeHTTP(rec, httptest.NewRequest("POST", "/devices/revoke", strings.NewReader(`{"id":"`+d.id[:4]+`"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke %d %s", rec.Code, rec.Body)
	}
	if rec := fx.get("/api/state", bearer); rec.Code != http.StatusUnauthorized {
		t.Fatalf("session survived: %d", rec.Code)
	}
	if len(fx.sessions.byID) != 0 {
		t.Fatal("the session is still held, so its event stream would stay open")
	}
	if rec := d.do(keyFull, "POST", "/api/device/unlock", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("key survived: %d", rec.Code)
	}
}

func TestNativeSessionsCannotReachTerminalsOrStartSessions(t *testing.T) {
	tf := newTermFixture(t)
	store, err := openDeviceStore(filepath.Join(tf.fixture.dir, "devices.json"), tf.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	tf.app.devices = store
	tf.handler = tf.app.Handler()
	bearer := newSoftDevice(t, tf.fixture).enroll().unlock()
	if rec := tf.get("/api/sessions", bearer); rec.Code != http.StatusOK {
		t.Fatalf("session list %d", rec.Code)
	}
	for _, path := range []string{"/api/terminal/history?machine=&pane=w1:p1", "/api/terminal?ticket=x", "/api/push/status"} {
		if rec := tf.get(path, bearer); rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
			t.Errorf("GET %s: %d", path, rec.Code)
		}
	}
	for _, path := range []string{"/api/terminal/ticket", "/api/input/begin", "/api/input/finish", "/api/sessions/new", "/api/sessions/prompt", "/api/push/subscribe"} {
		if rec := tf.serve("POST", path, map[string]any{}, bearer); rec.Code != http.StatusForbidden {
			t.Errorf("POST %s: %d", path, rec.Code)
		}
		if rec := tf.post(path, map[string]any{}, bearer); rec.Code != http.StatusUnauthorized {
			t.Errorf("browser-shaped POST %s: %d", path, rec.Code)
		}
	}
}

func TestDeviceSessionShowsThePlainTailOfTheOnePaneTheRequestClaims(t *testing.T) {
	tf := newTermFixture(t)
	store, err := openDeviceStore(filepath.Join(tf.fixture.dir, "devices.json"), tf.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	tf.app.devices, tf.app.approvalSrc = store, []string{"agent"}
	tf.handler = tf.app.Handler()
	d := newSoftDevice(t, tf.fixture).enroll()
	tf.addPending(plainAdd(tf.fixture, 41, map[string]any{"session": map[string]any{"status": "verified", "id": "s1", "herdrPane": "w1:p1"}}))
	tf.addPending(plainAdd(tf.fixture, 42, map[string]any{"session": map[string]any{"status": "verified", "herdrPane": "w9:p9"}}))
	rec := d.do(keyRead, "GET", "/api/device/session?id=41", nil)
	if rec.Code != http.StatusOK || decodeBody(t, rec)["tail"] != "red line one\nline two" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if raw, err := os.ReadFile(tf.auditPath); err != nil || !strings.Contains(string(raw), auditDeviceTail) {
		t.Fatalf("the read was not audited: %v", err)
	}
	tf.clock.Advance(clearAfter)
	for _, id := range []string{"42", "99"} {
		if rec := d.do(keyRead, "GET", "/api/device/session?id="+id, nil); rec.Code != http.StatusNotFound {
			t.Fatalf("id %s: %d", id, rec.Code)
		}
	}
	tf.app.approvalSrc = nil
	if rec := d.do(keyRead, "GET", "/api/device/session?id=41", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("machine not allowed: %d", rec.Code)
	}
}

func TestPlainTailDropsEscapesOverwritesAndOldLines(t *testing.T) {
	if got := plainTail([]byte("\x1b[1mone\x1b[0m\r\n10%\r50%\r100%\n\n\n\x1b]52;c;AAAA\x07end\u202e\n")); got != "one\n100%\n\nend" {
		t.Fatalf("%q", got)
	}
	var b strings.Builder
	for i := range 200 {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	got := strings.Split(plainTail([]byte(b.String())), "\n")
	if len(got) != tailLines || got[len(got)-1] != "line 199" {
		t.Fatalf("%d lines, last %q", len(got), got[len(got)-1])
	}
}

type sentDevicePush struct {
	id string
	p  devicePush
}

type fakeDeviceSender struct {
	mu     sync.Mutex
	calls  []sentDevicePush
	status int
	reason string
	err    error
}

func (f *fakeDeviceSender) Send(_ context.Context, d Device, p devicePush) (int, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, sentDevicePush{d.ID, p})
	return f.status, f.reason, f.err
}

type nativeFixture struct {
	fx     *fixture
	d      *softDevice
	src    *fakeSource
	sender *fakeDeviceSender
	n      *DeviceNotifier
	web    *notifyFixture
	phone  string
	laptop string
}

func newNativeFixture(t *testing.T) *nativeFixture {
	t.Helper()
	nf := &nativeFixture{src: &fakeSource{st: PushState{Connected: true}}, sender: &fakeDeviceSender{status: 200}, web: newNotifyFixture(t)}
	nf.fx, nf.d = deviceFixture(t)
	nf.setToken(strings.Repeat("ab", 32))
	nf.n = newDeviceNotifier(nf.fx.app.devices, nf.sender, nf.src, nf.fx.clock.Now, slog.New(slog.NewTextHandler(nf.fx.logs, nil)))
	nf.fx.app.devicePush = nf.n
	nf.web.notifier.src, nf.web.notifier.clock, nf.web.notifier.native = nf.src, nf.fx.clock.Now, nf.n
	nf.phone, nf.laptop = nf.web.subscribe("credA", "nPHONE"), nf.web.subscribe("credB", "nLAPTOP")
	return nf
}

func (nf *nativeFixture) setToken(token string) {
	nf.d.t.Helper()
	env := ""
	if token != "" {
		env = "sandbox"
	}
	if rec := nf.d.do(keyRead, "POST", "/api/device/push", map[string]string{"token": token, "env": env}); rec.Code != 200 {
		nf.d.t.Fatalf("push token %d %s", rec.Code, rec.Body)
	}
}

func (nf *nativeFixture) pending(connected bool, ids ...int) {
	nf.src.set(func(s *PushState) { s.Connected, s.Pending = connected, ids })
}

func (nf *nativeFixture) run(seconds int) {
	for range seconds {
		nf.n.Poll(nf.d.t.Context())
		nf.n.PollAlerts(nf.d.t.Context())
		nf.n.wg.Wait()
		nf.web.poll()
		nf.fx.clock.Advance(time.Second)
	}
}

func (nf *nativeFixture) webPushes() (phone, laptop int) {
	return len(nf.web.sender.payloadsTo(nf.phone)), len(nf.web.sender.payloadsTo(nf.laptop))
}

func TestWebPushIsSkippedOnlyForARequestTheAppFetched(t *testing.T) {
	nf := newNativeFixture(t)
	nf.fx.addPending(plainAdd(nf.fx, 41, nil))
	nf.pending(true, 41)
	nf.run(1)
	if phone, laptop := nf.webPushes(); phone != 0 || laptop != 1 {
		t.Fatalf("phone %d laptop %d", phone, laptop)
	}
	if rec := nf.d.do(keyRead, "GET", "/api/device/request?id=41", nil); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	nf.run(60)
	if phone, _ := nf.webPushes(); phone != 0 {
		t.Fatalf("a fetched request was web pushed too: %d", phone)
	}
	nf.fx.addPending(plainAdd(nf.fx, 42, nil))
	nf.pending(true, 41, 42)
	nf.run(60)
	if phone, _ := nf.webPushes(); phone != 1 {
		t.Fatalf("an unfetched request was web pushed %d times", phone)
	}
}

func TestEveryRequestReachesThePhoneWhenNativePushFailsOrIsSilent(t *testing.T) {
	for name, sender := range map[string]*fakeDeviceSender{"silent": {status: 200}, "refused": {status: 503}, "down": {err: errors.New("down")}} {
		nf := newNativeFixture(t)
		nf.n.sender = sender
		for id := 1; id <= 5; id++ {
			nf.pending(true, id)
			nf.run(15)
			nf.pending(true)
			nf.run(15)
		}
		if phone, _ := nf.webPushes(); phone != 5 {
			t.Errorf("%s: %d of 5 requests reached the phone", name, phone)
		}
	}
}

func TestADeadTokenIsDroppedAndAnEmptyOneTurnsNativePushOff(t *testing.T) {
	nf := newNativeFixture(t)
	nf.sender.status = http.StatusGone
	nf.pending(true, 1)
	nf.run(1)
	if nf.n.Expects("nPHONE") {
		t.Fatal("a dead token was kept")
	}
	nf.setToken(strings.Repeat("cd", 32))
	if !nf.n.Expects("nPHONE") || nf.n.Expects("nTABLET") {
		t.Fatal("token not stored for its own node only")
	}
	nf.setToken("")
	nf.sender.calls = nil
	nf.pending(true, 2)
	nf.run(1)
	if nf.n.Expects("nPHONE") || len(nf.sender.calls) != 0 {
		t.Fatal("native push is still on")
	}
	if phone, _ := nf.webPushes(); phone == 0 {
		t.Fatal("web push did not take over at once")
	}
}

func TestATokenBelongsToOneDevice(t *testing.T) {
	nf := newNativeFixture(t)
	second := newSoftDevice(t, nf.fx).enroll()
	if rec := second.do(keyRead, "POST", "/api/device/push", map[string]string{"token": strings.Repeat("ab", 32), "env": "production"}); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	if first, _ := nf.fx.app.devices.Get(nf.d.id); first.PushToken != "" {
		t.Fatal("the first device kept the token")
	}
	for _, bad := range []map[string]string{{"token": "zz", "env": "sandbox"}, {"token": strings.Repeat("ab", 32), "env": "prod"}} {
		if rec := second.do(keyRead, "POST", "/api/device/push", bad); rec.Code != 400 {
			t.Fatalf("%v: %d", bad, rec.Code)
		}
	}
}

func TestDeviceNotifierSendsOnePushThenAClearAndSurvivesAReconnect(t *testing.T) {
	nf := newNativeFixture(t)
	count := func(clear bool) (n int) {
		for _, c := range nf.sender.calls {
			if c.p.Clear == clear {
				n++
			}
		}
		return n
	}
	nf.pending(true, 1)
	nf.run(5)
	nf.pending(false)
	nf.run(30)
	nf.pending(true)
	nf.run(2)
	nf.pending(true, 1)
	nf.run(20)
	if count(false) != 1 || count(true) != 0 {
		t.Fatalf("a reconnect re-sent or cleared a live request: %+v", nf.sender.calls)
	}
	nf.pending(true)
	nf.run(20)
	if count(true) != 1 {
		t.Fatalf("clears %d", count(true))
	}
	nf.pending(true, 1)
	nf.run(2)
	if count(false) != 2 {
		t.Fatal("a request that came back after its clear was not pushed again")
	}
}

func writeAPNsKey(t *testing.T, key *ecdsa.PrivateKey, mode os.FileMode) string {
	t.Helper()
	raw, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "key.p8")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw}), mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAPNsRequestIsSignedAndCarriesOnlyTypeAndID(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	var got *http.Request
	var body []byte
	reply, code := `{"reason":"BadDeviceToken"}`, http.StatusBadRequest
	srv := newLoopbackServer(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(code)
		_, _ = w.Write([]byte(reply))
	})
	clock := newFakeClock()
	s, err := loadAPNs(APNsConfig{KeyPath: writeAPNsKey(t, key, 0o600), KeyID: "ABCDEFGHIJ", TeamID: "KLMNOPQRST", Topic: "dev.example.broker"}, srv.Client(), clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	s.hosts = map[string]string{apnsSandbox: srv.URL}
	token := strings.Repeat("0f", 32)
	status, reason, err := s.Send(t.Context(), Device{PushToken: token, PushEnv: apnsSandbox}, devicePush{Kind: pushApproval, ID: "41", Expires: clock.Now()})
	if err != nil || status != 400 || reason != "BadDeviceToken" || got.URL.Path != "/3/device/"+token {
		t.Fatalf("%d %q %v %v", status, reason, err, got.URL)
	}
	if got.Header.Get("apns-topic") != "dev.example.broker" || got.Header.Get("apns-push-type") != "alert" || got.Header.Get("apns-collapse-id") != "approval-41" {
		t.Fatalf("headers %v", got.Header)
	}
	parts := strings.Split(strings.TrimPrefix(got.Header.Get("Authorization"), "bearer "), ".")
	sig, err := decodePushKey(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err != nil || len(sig) != 64 || !ecdsa.Verify(&key.PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("the provider token does not verify")
	}
	var payload map[string]any
	if json.Unmarshal(body, &payload) != nil || len(payload) != 3 || payload["id"] != "41" || payload["t"] != "approval" {
		t.Fatalf("payload %s", body)
	}
	first := got.Header.Get("Authorization")
	_, _, _ = s.Send(t.Context(), Device{PushToken: token, PushEnv: apnsSandbox}, devicePush{Kind: pushApproval, ID: "1", Clear: true})
	if got.Header.Get("Authorization") != first || got.Header.Get("apns-push-type") != "background" {
		t.Fatal("the provider token was not reused, or a clear was not a background push")
	}
	reply, code = `{"reason":"ExpiredProviderToken"}`, http.StatusForbidden
	_, _, _ = s.Send(t.Context(), Device{PushToken: token, PushEnv: apnsSandbox}, devicePush{Kind: pushApproval, ID: "1"})
	if s.token != "" {
		t.Fatal("an expired provider token was kept")
	}
	if _, err := loadAPNs(APNsConfig{KeyPath: writeAPNsKey(t, key, 0o644)}, nil, clock.Now); err == nil {
		t.Fatal("a world-readable key was accepted")
	}
}

func TestAPNsConfigIsAllOrNothing(t *testing.T) {
	full := map[string]string{"KEY": "/k.p8", "KEY_ID": "ABCDEFGHIJ", "TEAM_ID": "ABCDEFGHIJ", "TOPIC": "dev.example.broker"}
	get := func(m map[string]string) func(string) string {
		return func(k string) string { return m[strings.TrimPrefix(k, "BROKER_WEB_APNS_")] }
	}
	if c, err := loadAPNsConfig(get(nil)); err != nil || c.enabled() {
		t.Fatal("unset must mean off")
	}
	if c, err := loadAPNsConfig(get(full)); err != nil || !c.enabled() {
		t.Fatalf("full: %v", err)
	}
	for drop := range full {
		m := map[string]string{}
		for k, v := range full {
			if k != drop {
				m[k] = v
			}
		}
		if _, err := loadAPNsConfig(get(m)); err == nil {
			t.Errorf("accepted without %s", drop)
		}
	}
}

func TestAppJoinsWebPushToNativeReceipts(t *testing.T) {
	var n *DeviceNotifier
	fx := newFixtureWith(t, func(fx *fixture, d *AppDeps) {
		withDevices(t)(fx, d)
		n = newDeviceNotifier(d.Devices, &fakeDeviceSender{status: 200}, d.Broker, fx.clock.Now, d.Log)
		d.DevicePush = n
	})
	if fx.notifier.native != NativeCover(n) {
		t.Fatal("web push does not know about native push")
	}
	if plain := newFixture(t); plain.notifier.native != nil {
		t.Fatal("native cover without native push")
	}
	d := newSoftDevice(t, fx).enroll()
	fx.addPending(plainAdd(fx, 41, nil))
	n.Poll(t.Context())
	n.wg.Wait()
	d.do(keyRead, "GET", "/api/device/pending", nil)
	if n.Acked("nPHONE", pushApproval, "41") {
		t.Fatal("listing counted as a receipt")
	}
	d.do(keyRead, "GET", "/api/device/request?id=41", nil)
	if !n.Acked("nPHONE", pushApproval, "41") || n.Acked("nTABLET", pushApproval, "41") {
		t.Fatal("the fetch was not recorded for its node only")
	}
}

func TestAProviderTokenIsRenewed(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	clock := newFakeClock()
	s := &apnsSender{key: key, clock: clock.Now}
	first, _ := s.bearer()
	clock.Advance(apnsTokenLife + time.Second)
	if second, _ := s.bearer(); first == second {
		t.Fatal("the token outlived its hour")
	}
}

func TestDeviceStoreCapPrefixesAndFileMode(t *testing.T) {
	fx := newFixtureWith(t, withDevices(t))
	for range maxDevices {
		newSoftDevice(t, fx).enroll()
	}
	code, _, _ := fx.codes.Issue()
	if rec := fx.serve("POST", "/api/device/enroll", newSoftDevice(t, fx).enrollBody(code)); rec.Code != http.StatusConflict {
		t.Fatalf("past the cap: %d", rec.Code)
	}
	store := fx.app.devices
	store.mu.Lock()
	store.list[0].ID, store.list[1].ID = "sameAAAA", "sameBBBB"
	store.mu.Unlock()
	if _, err := store.Revoke("same"); !errors.Is(err, errDeviceUnsure) {
		t.Fatalf("ambiguous prefix: %v", err)
	}
	if _, err := store.Revoke(""); err == nil {
		t.Fatal("empty prefix revoked something")
	}
	path := filepath.Join(fx.dir, "devices.json")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := openDeviceStore(path, fx.clock.Now); err == nil {
		t.Fatal("a world-readable devices.json was opened")
	}
}

func TestUnlockEndsTheOldSessionAndARevokedDeviceCannotUseALateOne(t *testing.T) {
	fx, d := deviceFixture(t)
	first := d.unlock()
	second := d.unlock()
	if rec := fx.get("/api/state", first); rec.Code != 401 {
		t.Fatalf("the first session survived a second unlock: %d", rec.Code)
	}
	if rec := fx.get("/api/state", second); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	if _, err := fx.app.devices.Revoke(d.id); err != nil {
		t.Fatal(err)
	}
	late, err := fx.sessions.CreateNative(deviceCred(d.id), "nPHONE")
	if err != nil {
		t.Fatal(err)
	}
	if rec := fx.get("/api/state", withHeader("Authorization", "Bearer "+late.ID)); rec.Code != 401 {
		t.Fatalf("a session made during revocation works: %d", rec.Code)
	}
	if rec := fx.get("/api/state", withHeader("Authorization", "Bearer "+late.ID), withNode(tabletAddr)); rec.Code != 401 || !strings.Contains(fx.logs.String(), "native session presented from another node") {
		t.Fatalf("a bearer from another node: %d, or it was not logged", rec.Code)
	}
}

func TestPendingSaysWhenTheBrokerIsDownAndReasonIsCut(t *testing.T) {
	fx, d := deviceFixture(t)
	fx.addPending(plainAdd(fx, 41, map[string]any{"reason": strings.Repeat("r", 5000)}))
	body := decodeBody(t, d.do(keyRead, "GET", "/api/device/pending", nil))
	reason := body["pending"].([]any)[0].(map[string]any)["reason"].(string)
	if body["connected"] != true || len([]rune(reason)) != deviceReasonLimit+1 {
		t.Fatalf("connected %v, reason %d", body["connected"], len(reason))
	}
	fx.cancel()
	waitFor(t, "disconnect", func() bool { return !fx.broker.Snapshot().Connected })
	if body := decodeBody(t, d.do(keyRead, "GET", "/api/device/pending", nil)); body["connected"] != false {
		t.Fatal("an outage looks like an empty queue")
	}
}

func TestServeWiresDevicesAndNativePush(t *testing.T) {
	fb := newFakeBroker(t)
	cfg := serveConfig(t, fb.path)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	cfg.APNs = APNsConfig{KeyPath: writeAPNsKey(t, key, 0o600), KeyID: "ABCDEFGHIJ", TeamID: "ABCDEFGHIJ", Topic: "dev.example.broker"}
	who := newFakeWho()
	who.set("127.0.0.1:1", Identity{StableID: "nLOOP", LoginName: testOwner})
	node := &fakeNode{fakeWho: who, domain: testFQDN}
	logs := &syncBuffer{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := ensureStateDir(cfg.StateDir); err != nil {
		t.Fatal(err)
	}
	store, err := openDeviceStore(cfg.devicesPath(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	dev := newSoftDevice(t, nil)
	added, err := store.Add("nLOOP", "phone", dev.public())
	if err != nil {
		t.Fatal(err)
	}
	// A token Apple would never see: the env is unknown, so the send fails
	// before any network use and the failure shows the notifier is running.
	store.mu.Lock()
	store.list[0].PushToken, store.list[0].PushEnv = strings.Repeat("ab", 32), "test"
	err = store.saveLocked(store.list)
	store.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	go serve(ctx, cfg, node, goodHost, slog.New(slog.NewTextHandler(logs, nil)))
	waitFor(t, "listener", func() bool { return node.addr() != "" })
	waitFor(t, "broker connection", func() bool { return len(fb.frames()) >= 3 })
	resp, err := http.Post("http://"+node.addr()+"/api/device/unlock", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("device routes are not served: %d", resp.StatusCode)
	}
	fb.send(map[string]any{"type": "add", "requestId": 7, "action": "ls", "argv": []string{"ls"}})
	waitFor(t, "native push attempt", func() bool { return strings.Contains(logs.String(), "device push failed") })
	fb.send(map[string]any{"type": "alerts", "items": []any{}})
	waitFor(t, "native alert watermark", func() bool {
		_, err := os.Stat(filepath.Join(cfg.StateDir, "alerts-pushed-native"))
		return err == nil
	})
	fb.send(map[string]any{"type": "alerts", "items": []any{alertFrame("0123456789", "x", false)}})
	waitFor(t, "native alert push attempt", func() bool { return strings.Contains(logs.String(), "event=alert") })
	var rows []deviceRow
	if err := adminCall(cfg.adminSocket(), "GET", "/devices", nil, &rows); err != nil || len(rows) != 1 || rows[0].ID != added.ID {
		t.Fatalf("admin devices %v %v", rows, err)
	}
}
