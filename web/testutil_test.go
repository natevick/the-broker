package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/protocol/webauthncbor"
	"github.com/go-webauthn/webauthn/webauthn"
)

const (
	testOwner  = "nate@example.com"
	testFQDN   = "broker.tailnet-test.ts.net"
	testOrigin = "https://" + testFQDN
	phoneAddr  = "100.64.0.7:40001"
	tabletAddr = "100.64.0.8:40002"
	hostAddr   = "100.64.0.2:40003"
	selfAddr   = "100.64.0.9:40004"
)

func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "bw")
	if err != nil || len(dir) > 40 {
		if err == nil {
			os.RemoveAll(dir)
		}
		dir, err = os.MkdirTemp("/tmp", "bw")
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type fakeWho struct {
	mu  sync.Mutex
	ids map[string]Identity
	err map[string]error
}

func hostOf(remote string) string {
	ap, err := netip.ParseAddrPort(remote)
	if err != nil {
		return remote
	}
	return ap.Addr().String()
}

func (f *fakeWho) WhoIs(ctx context.Context, remote string) (Identity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := hostOf(remote)
	if err := f.err[key]; err != nil {
		return Identity{}, err
	}
	id, ok := f.ids[key]
	if !ok {
		return Identity{}, fmt.Errorf("no node at %s", key)
	}
	return id, nil
}

func (f *fakeWho) set(addr string, id Identity) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ids[hostOf(addr)] = id
}

func newFakeWho() *fakeWho {
	w := &fakeWho{ids: map[string]Identity{}, err: map[string]error{}}
	w.set(phoneAddr, Identity{StableID: "nPHONE", Name: "nates-iphone", LoginName: testOwner, Addrs: []netip.Addr{netip.MustParseAddr("100.64.0.7")}})
	w.set(tabletAddr, Identity{StableID: "nTABLET", LoginName: testOwner, Addrs: []netip.Addr{netip.MustParseAddr("100.64.0.8")}})
	w.set(hostAddr, Identity{StableID: "nHOST", LoginName: testOwner, Addrs: []netip.Addr{netip.MustParseAddr("100.64.0.2")}})
	return w
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type fakeBroker struct {
	t      *testing.T
	path   string
	ln     net.Listener
	mu     sync.Mutex
	conn   net.Conn
	lines  []string
	onLine func(f *fakeBroker, frame map[string]any)
	conns  int
}

func newFakeBroker(t *testing.T) *fakeBroker {
	t.Helper()
	path := filepath.Join(shortTempDir(t), "approve.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeBroker{t: t, path: path, ln: ln}
	t.Cleanup(func() {
		ln.Close()
		f.dropConn()
	})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.conn = conn
			f.conns++
			f.mu.Unlock()
			go f.read(conn)
		}
	}()
	return f
}

func (f *fakeBroker) read(conn net.Conn) {
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 1<<16), 1<<24)
	for sc.Scan() {
		line := sc.Text()
		f.mu.Lock()
		f.lines = append(f.lines, line)
		hook := f.onLine
		f.mu.Unlock()
		if hook != nil {
			var frame map[string]any
			if json.Unmarshal([]byte(line), &frame) == nil {
				hook(f, frame)
			}
		}
	}
}

func (f *fakeBroker) setHook(h func(f *fakeBroker, frame map[string]any)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onLine = h
}

func (f *fakeBroker) dropConn() {
	f.mu.Lock()
	c := f.conn
	f.conn = nil
	f.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

func (f *fakeBroker) sendRaw(line string) {
	f.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		f.mu.Lock()
		c := f.conn
		f.mu.Unlock()
		if c != nil {
			if _, err := c.Write([]byte(line + "\n")); err != nil {
				f.t.Fatalf("fake broker write: %v", err)
			}
			return
		}
		if time.Now().After(deadline) {
			f.t.Fatal("no client connected to fake approve.sock")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (f *fakeBroker) send(frame any) {
	f.t.Helper()
	raw, err := json.Marshal(frame)
	if err != nil {
		f.t.Fatal(err)
	}
	f.sendRaw(string(raw))
}

func (f *fakeBroker) frames() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, l := range f.lines {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

func (f *fakeBroker) rawLines() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.lines...)
}

func (f *fakeBroker) framesOfType(typ string) []map[string]any {
	var out []map[string]any
	for _, m := range f.frames() {
		if m["type"] == typ {
			out = append(out, m)
		}
	}
	return out
}

func (f *fakeBroker) decisions() []map[string]any {
	var out []map[string]any
	for _, m := range f.frames() {
		if _, ok := m["decision"]; ok {
			out = append(out, m)
		}
	}
	return out
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type fixture struct {
	t        *testing.T
	clock    *fakeClock
	who      *fakeWho
	gate     *Gate
	app      *App
	handler  http.Handler
	broker   *Broker
	fb       *fakeBroker
	creds    *CredStore
	push     *PushStore
	notifier *Notifier
	sender   *fakeSender
	codes    *EnrollCodes
	sessions *Sessions
	logs     *syncBuffer
	dir      string
	cancel   context.CancelFunc
}

func newFixture(t *testing.T) *fixture { return newFixtureWith(t, nil) }

func newFixtureWith(t *testing.T, tweak func(*fixture, *AppDeps)) *fixture {
	t.Helper()
	fx := &fixture{t: t, clock: newFakeClock(), who: newFakeWho(), logs: &syncBuffer{}, dir: shortTempDir(t)}
	log := slog.New(slog.NewTextHandler(fx.logs, nil))
	gate, err := newGate(fx.who, testOwner, HostIdentity{StableID: "nHOST", Addrs: []netip.Addr{netip.MustParseAddr("100.64.0.2")}},
		[]netip.Addr{netip.MustParseAddr("100.64.0.9")}, []string{"nREFUSED"}, log)
	if err != nil {
		t.Fatal(err)
	}
	fx.gate = gate
	fx.creds, err = openCredStore(filepath.Join(fx.dir, "credentials.json"), testOwner, fx.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	fx.codes = newEnrollCodes(fx.clock.Now)
	fx.sessions = newSessions(fx.clock.Now)
	fx.fb = newFakeBroker(t)
	fx.broker = newBroker(unixDialer(fx.fb.path), fx.clock.Now, log)
	ctx, cancel := context.WithCancel(context.Background())
	fx.cancel = cancel
	t.Cleanup(cancel)
	go fx.broker.Run(ctx)
	waitFor(t, "broker connect", func() bool { return fx.broker.Snapshot().Connected })
	waitFor(t, "subscribe frames", func() bool { return len(fx.fb.frames()) >= 3 })
	fx.push, err = openPushStore(filepath.Join(fx.dir, "push.json"), fx.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	fx.sender = &fakeSender{t: t}
	fx.notifier = newNotifier(fx.push, fx.sender, fx.broker, fx.creds, fx.clock.Now, log)
	deps := AppDeps{
		Origin: testOrigin, RPID: testFQDN, Gate: gate, Creds: fx.creds, Codes: fx.codes,
		Sessions: fx.sessions, Broker: fx.broker, Push: fx.push, Notifier: fx.notifier, VAPIDPub: "test-vapid-public",
		Clock: fx.clock.Now, Log: log,
	}
	if tweak != nil {
		tweak(fx, &deps)
	}
	fx.app, err = newApp(deps)
	if err != nil {
		t.Fatal(err)
	}
	fx.handler = fx.app.Handler()
	return fx
}

type reqOpt func(*http.Request)

func withNode(addr string) reqOpt { return func(r *http.Request) { r.RemoteAddr = addr } }
func withCookie(v string) reqOpt {
	return func(r *http.Request) { r.Header.Set("Cookie", sessionCookie+"="+v) }
}
func withHeader(k, v string) reqOpt { return func(r *http.Request) { r.Header.Set(k, v) } }
func withoutHeader(k string) reqOpt { return func(r *http.Request) { r.Header.Del(k) } }

func (fx *fixture) serve(method, path string, body any, opts ...reqOpt) *httptest.ResponseRecorder {
	fx.t.Helper()
	var rdr io.Reader
	switch b := body.(type) {
	case nil:
		rdr = bytes.NewReader(nil)
	case []byte:
		rdr = bytes.NewReader(b)
	case io.Reader:
		rdr = b
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			fx.t.Fatal(err)
		}
		rdr = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, "https://"+testFQDN+path, rdr)
	req.RemoteAddr = phoneAddr
	for _, o := range opts {
		o(req)
	}
	rec := httptest.NewRecorder()
	fx.handler.ServeHTTP(rec, req)
	return rec
}

func (fx *fixture) get(path string, opts ...reqOpt) *httptest.ResponseRecorder {
	fx.t.Helper()
	return fx.serve("GET", path, nil, opts...)
}

func (fx *fixture) post(path string, body any, opts ...reqOpt) *httptest.ResponseRecorder {
	fx.t.Helper()
	base := []reqOpt{
		withHeader("X-Broker-Web", "1"),
		withHeader("Origin", testOrigin),
		withHeader("Sec-Fetch-Site", "same-origin"),
		withHeader("Content-Type", "application/json"),
	}
	return fx.serve("POST", path, body, append(base, opts...)...)
}

func (fx *fixture) session(nodeID string) string {
	fx.t.Helper()
	s, err := fx.sessions.Create("credTEST", nodeID)
	if err != nil {
		fx.t.Fatal(err)
	}
	return s.ID
}

func (fx *fixture) phoneCookie() reqOpt { return withCookie(fx.session("nPHONE")) }

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return m
}

func (fx *fixture) addPending(frame map[string]any) {
	fx.t.Helper()
	frame["type"] = "add"
	fx.fb.send(frame)
	id := int(frame["requestId"].(int))
	waitFor(fx.t, "pending add", func() bool { _, ok := fx.broker.Pending(id); return ok })
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

type softAuthenticator struct {
	key    *ecdsa.PrivateKey
	credID []byte
	count  uint32
}

func newSoftAuthenticator(t *testing.T) *softAuthenticator {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		t.Fatal(err)
	}
	return &softAuthenticator{key: key, credID: id}
}

const (
	flagUP = 0x01
	flagUV = 0x04
	flagAT = 0x40
)

func (a *softAuthenticator) coseKey(t *testing.T) []byte {
	t.Helper()
	x := a.key.PublicKey.X.FillBytes(make([]byte, 32))
	y := a.key.PublicKey.Y.FillBytes(make([]byte, 32))
	raw, err := webauthncbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: x, -3: y})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func rpHash(rpID string) []byte {
	h := sha256.Sum256([]byte(rpID))
	return h[:]
}

func (a *softAuthenticator) register(t *testing.T, optionsJSON []byte, flags byte, origin string) []byte {
	t.Helper()
	var opts struct {
		PublicKey struct {
			Challenge string `json:"challenge"`
			RP        struct {
				ID string `json:"id"`
			} `json:"rp"`
		} `json:"publicKey"`
	}
	if err := json.Unmarshal(optionsJSON, &opts); err != nil {
		t.Fatal(err)
	}
	clientData, _ := json.Marshal(map[string]any{"type": "webauthn.create", "challenge": opts.PublicKey.Challenge, "origin": origin, "crossOrigin": false})
	authData := append(rpHash(opts.PublicKey.RP.ID), flags|flagAT)
	authData = binary.BigEndian.AppendUint32(authData, a.count)
	authData = append(authData, make([]byte, 16)...)
	authData = binary.BigEndian.AppendUint16(authData, uint16(len(a.credID)))
	authData = append(authData, a.credID...)
	authData = append(authData, a.coseKey(t)...)
	attObj, err := webauthncbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": authData})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{
		"id": b64(a.credID), "rawId": b64(a.credID), "type": "public-key",
		"response": map[string]any{"clientDataJSON": b64(clientData), "attestationObject": b64(attObj), "transports": []string{"internal", "hybrid"}},
	})
	return body
}

func (a *softAuthenticator) assert(t *testing.T, optionsJSON []byte, flags byte, origin string) []byte {
	t.Helper()
	var opts struct {
		PublicKey struct {
			Challenge string `json:"challenge"`
			RPID      string `json:"rpId"`
		} `json:"publicKey"`
	}
	if err := json.Unmarshal(optionsJSON, &opts); err != nil {
		t.Fatal(err)
	}
	a.count++
	clientData, _ := json.Marshal(map[string]any{"type": "webauthn.get", "challenge": opts.PublicKey.Challenge, "origin": origin, "crossOrigin": false})
	authData := append(rpHash(opts.PublicKey.RPID), flags)
	authData = binary.BigEndian.AppendUint32(authData, a.count)
	cdHash := sha256.Sum256(clientData)
	digest := sha256.Sum256(append(append([]byte(nil), authData...), cdHash[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, a.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{
		"id": b64(a.credID), "rawId": b64(a.credID), "type": "public-key",
		"response": map[string]any{
			"clientDataJSON": b64(clientData), "authenticatorData": b64(authData), "signature": b64(sig),
		},
	})
	return body
}

func (fx *fixture) enroll(auth *softAuthenticator, node string, flags byte) (begin, finish *httptest.ResponseRecorder) {
	fx.t.Helper()
	code, _, err := fx.codes.Issue()
	if err != nil {
		fx.t.Fatal(err)
	}
	begin = fx.post("/api/enroll/begin", map[string]string{"code": code, "label": "test key"}, withNode(node))
	if begin.Code != http.StatusOK {
		return begin, nil
	}
	finish = fx.post("/api/enroll/finish", auth.register(fx.t, begin.Body.Bytes(), flags, testOrigin), withNode(node))
	return begin, finish
}

func (fx *fixture) enrolled(node string) *softAuthenticator {
	fx.t.Helper()
	auth := newSoftAuthenticator(fx.t)
	_, finish := fx.enroll(auth, node, flagUP|flagUV)
	if finish == nil || finish.Code != http.StatusOK {
		fx.t.Fatalf("enroll failed: %v", finish)
	}
	return auth
}

func (fx *fixture) unlock(auth *softAuthenticator, node string, flags byte) (*httptest.ResponseRecorder, *httptest.ResponseRecorder) {
	fx.t.Helper()
	begin := fx.post("/api/auth/login/begin", map[string]any{}, withNode(node))
	if begin.Code != http.StatusOK {
		return begin, nil
	}
	return begin, fx.post("/api/auth/login/finish", auth.assert(fx.t, begin.Body.Bytes(), flags|flagUP, testOrigin), withNode(node))
}

func cookieNamed(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func containsAll(t *testing.T, s string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(s, w) {
			t.Fatalf("missing %q in %s", w, s)
		}
	}
}

func (fx *fixture) fp(id int) string {
	fx.broker.mu.Lock()
	defer fx.broker.mu.Unlock()
	e, ok := fx.broker.findPendingLocked(id)
	if !ok {
		return "no-such-request"
	}
	return fingerprintOf(e, fx.broker.gen)
}

func newSoftAuthenticatorCredential(t *testing.T) webauthn.Credential {
	t.Helper()
	a := newSoftAuthenticator(t)
	return webauthn.Credential{ID: a.credID, PublicKey: a.coseKey(t)}
}

func (fx *fixture) barrier() {
	fx.t.Helper()
	before := len(fx.fb.framesOfType("mode.get"))
	if err := fx.broker.send(map[string]any{"type": "mode.get", "ref": 0}); err != nil {
		fx.t.Fatal(err)
	}
	waitFor(fx.t, "barrier frame", func() bool { return len(fx.fb.framesOfType("mode.get")) > before })
}
