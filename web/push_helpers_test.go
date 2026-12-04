package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"testing"
)

type sentPush struct {
	sub     PushSub
	payload []byte
	opts    pushOptions
}

type fakeSender struct {
	mu        sync.Mutex
	t         *testing.T
	calls     []sentPush
	statusFor map[string]int
	errFor    map[string]error
}

var payloadIDShape = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

func (f *fakeSender) Send(_ context.Context, sub PushSub, payload []byte, opts pushOptions) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, sentPush{sub, bytes.Clone(payload), opts})
	if f.t != nil {
		assertPayloadShape(f.t, payload)
	}
	if err := f.errFor[sub.Endpoint]; err != nil {
		return 0, err
	}
	if status, ok := f.statusFor[sub.Endpoint]; ok {
		return status, nil
	}
	return 201, nil
}

func (f *fakeSender) sent() []sentPush {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakeSender) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = nil
}

func (f *fakeSender) payloadsTo(endpoint string) []PushPayload {
	var out []PushPayload
	for _, c := range f.sent() {
		if c.sub.Endpoint == endpoint {
			var p PushPayload
			_ = json.Unmarshal(c.payload, &p)
			out = append(out, p)
		}
	}
	return out
}

func assertPayloadShape(t *testing.T, raw []byte) {
	t.Helper()
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Errorf("payload is not a JSON object: %q", raw)
		return
	}
	for k := range generic {
		if k != "t" && k != "id" && k != "n" {
			t.Errorf("payload has the field %q: %s", k, raw)
		}
	}
	kind, _ := generic["t"].(string)
	if !slices.Contains([]string{pushApproval, pushGrant, pushBroker, pushWaiting, pushTest, pushAlert, pushDeviceCode, pushAsk, pushQueued}, kind) {
		t.Errorf("payload has the type %q: %s", kind, raw)
	}
	if id, ok := generic["id"].(string); ok && !payloadIDShape.MatchString(id) {
		t.Errorf("payload id %q is not an opaque token: %s", id, raw)
	}
	if _, ok := generic["n"].(float64); ok && kind != pushApproval && kind != pushAlert {
		t.Errorf("only approvals and alerts carry a count: %s", raw)
	}
}

type fakeSource struct {
	mu sync.Mutex
	st PushState
}

func (f *fakeSource) PushState() PushState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.st
}

func (f *fakeSource) set(change func(*PushState)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(&f.st)
}

type credSet map[string]bool

func (c credSet) Has(id string) bool { return c[id] }

type notifyFixture struct {
	t        *testing.T
	clock    *fakeClock
	store    *PushStore
	sender   *fakeSender
	src      *fakeSource
	creds    credSet
	logs     *syncBuffer
	notifier *Notifier
	seq      int
}

func newNotifyFixture(t *testing.T) *notifyFixture {
	t.Helper()
	nf := &notifyFixture{t: t, clock: newFakeClock(), logs: &syncBuffer{}, src: &fakeSource{st: PushState{Connected: true}}, creds: credSet{"credA": true, "credB": true}}
	var err error
	nf.store, err = openPushStore(filepath.Join(shortTempDir(t), "push.json"), nf.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	nf.sender = &fakeSender{t: t, statusFor: map[string]int{}, errFor: map[string]error{}}
	nf.notifier = newNotifier(nf.store, nf.sender, nf.src, nf.creds, nf.clock.Now, slog.New(slog.NewTextHandler(nf.logs, nil)))
	return nf
}

func (nf *notifyFixture) subscribe(cred, node string) string {
	nf.t.Helper()
	nf.seq++
	endpoint := fmt.Sprintf("https://fcm.googleapis.com/fcm/send/device-%d-secret-token", nf.seq)
	p256dh, auth := testSubscriptionKeys(nf.t)
	if err := nf.store.Add(cred, node, endpoint, p256dh, auth); err != nil {
		nf.t.Fatal(err)
	}
	return endpoint
}

func (nf *notifyFixture) poll() { nf.notifier.Poll(nf.t.Context()) }

func testSubscriptionKeys(t *testing.T) (p256dh, auth string) {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	secret := make([]byte, 16)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(secret)
}

func (nf *notifyFixture) pending(ids ...int) {
	nf.src.set(func(s *PushState) { s.Pending = ids })
}

func slogTo(w *syncBuffer) *slog.Logger { return slog.New(slog.NewTextHandler(w, nil)) }

func newLoopbackServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}
