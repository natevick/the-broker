package asks

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"broker/internal/jscompat"
)

const (
	t0   = int64(1_797_760_800_000)
	hour = int64(60 * 60 * 1000)
	unit = "/system.slice/agent-webhooks.service"
)

type env struct {
	t      *testing.T
	file   string
	now    int64
	lock   bool
	events []string
}

func newEnv(t *testing.T) *env {
	return &env{t: t, file: filepath.Join(t.TempDir(), "state", "asks.jsonl"), now: t0}
}

func (e *env) open() *Store {
	s := New(e.file, Hooks{
		TTLMs:      float64(hour),
		FilerUnits: []string{unit},
		Refusal: func() string {
			if e.lock {
				return "Proxy is in lockdown mode"
			}
			return ""
		},
		OnEvent: func(kind string, ask *jscompat.Object, detail string) {
			id, _ := ask.Get("id")
			e.events = append(e.events, kind+":"+id.(string))
		},
	})
	s.Clock = func() int64 { return e.now }
	s.Log = &bytes.Buffer{}
	return s
}

func input(n int, kv ...any) *jscompat.Object {
	o := jscompat.NewObject()
	o.Set("subject", "hb-fault:"+strings.Repeat("0", 15)+string("0123456789abcdef"[n%16]))
	o.Set("source", "hb-fault")
	o.Set("title", "Fault")
	o.Set("body", "Body\nline")
	for i := 0; i < len(kv); i += 2 {
		o.Set(kv[i].(string), kv[i+1])
	}
	return o
}

var filer = Filer{Unit: unit, Pid: 77}

func submit(t *testing.T, s *Store, in any) FileResult {
	t.Helper()
	r, err := s.Submit(in, filer)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestAnAskWithControlCharactersIsRefused(t *testing.T) {
	bad := []string{"a\x00b", "a\tb", "a\x7fb", "a\u0085b", "a\u2028b", "a\u200bb", "a\u00adb", "a\ue000b", "a\u0378b", "a\U0010ffffb", "a\ufeffb", "a\u202eb"}
	for _, text := range bad {
		if _, msg := Validate(input(1, "title", text)); msg == "" {
			t.Errorf("title %q must be refused", text)
		}
		if _, msg := Validate(input(1, "body", "ok\n"+text)); msg == "" {
			t.Errorf("body %q must be refused", text)
		}
	}
	for _, text := range []string{"plain", "é", "日本語", "😀", "a b"} {
		if _, msg := Validate(input(1, "title", text)); msg != "" {
			t.Errorf("title %q refused: %s", text, msg)
		}
	}
}

func TestAnAskWithALoneSurrogateIsRefusedInTitleAndBody(t *testing.T) {
	for _, units := range [][]uint16{{'a', 0xd800}, {0xdc00, 'a'}, {0xd83d}, {0xde00, 0xd83d}} {
		lone := jscompat.FromUnits(units)
		if _, msg := Validate(input(1, "title", lone)); msg == "" {
			t.Errorf("title %v must be refused", units)
		}
		if _, msg := Validate(input(1, "body", lone)); msg == "" {
			t.Errorf("body %v must be refused", units)
		}
	}
	pair := jscompat.FromUnits([]uint16{0xd83d, 0xde00})
	if _, msg := Validate(input(1, "title", pair)); msg != "" {
		t.Errorf("a well-formed pair is fine: %s", msg)
	}
}

func TestSubmitRefusesAnUnsafeAskWith400AndStoresNothing(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	r := submit(t, s, input(1, "title", "bad\x00"))
	if r.OK || r.Status != 400 {
		t.Fatalf("%+v", r)
	}
	if len(s.List()) != 0 {
		t.Fatal("an unsafe ask must not be stored")
	}
}

func TestValidateChecksSubjectSourceLengthsAndKeepsOnlyTheFourFieldsAndAnAllowedLink(t *testing.T) {
	cases := []struct {
		name string
		in   *jscompat.Object
		ok   bool
	}{
		{"valid", input(1), true},
		{"subject for another source", input(1, "source", "nr"), false},
		{"subject shape", input(1, "subject", "hb-fault:xyz"), false},
		{"unknown source", input(1, "source", "x", "subject", "x:0123456789abcdef"), false},
		{"blank title", input(1, "title", "  "), false},
		{"title 120 units", input(1, "title", strings.Repeat("a", 120)), true},
		{"title 121 units", input(1, "title", strings.Repeat("a", 121)), false},
		{"body 2000 units", input(1, "body", strings.Repeat("a", 2000)), true},
		{"body 2001 units", input(1, "body", strings.Repeat("a", 2001)), false},
	}
	for _, c := range cases {
		if _, msg := Validate(c.in); (msg == "") != c.ok {
			t.Errorf("%s: %q", c.name, msg)
		}
	}
	parsed, _ := Validate(input(1, "extra", "x", "link", "https://app.honeybadger.io/a b"))
	text, _ := jscompat.Marshal(parsed)
	want := `{"subject":"hb-fault:0000000000000001","source":"hb-fault","title":"Fault","body":"Body\nline","link":"https://app.honeybadger.io/a%20b"}`
	if text != want {
		t.Fatalf("got %s", text)
	}
}

func TestOnlyAllowedHostsKeepTheirLink(t *testing.T) {
	keep := map[string]string{
		"https://app.honeybadger.io/x":        "https://app.honeybadger.io/x",
		"HTTPS://APP.HONEYBADGER.IO:443/x":    "https://app.honeybadger.io/x",
		"https://one.newrelic.com/a/../b#c d": "https://one.newrelic.com/b#c%20d",
		"https://app.honeybadger.io/a^b|c":    "https://app.honeybadger.io/a^b|c",
	}
	for in, want := range keep {
		if got, ok := AllowedLink(in); !ok || got != want {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
	for _, in := range []string{"http://app.honeybadger.io/", "https://evil.com/", "https://app.honeybadger.io.evil.com/", "https://u@app.honeybadger.io/", "https://u:p@app.honeybadger.io/", "https://app.honeybadger.io:8443/", "javascript:alert(1)", "", "https://app.honeybadger.io@evil.com/"} {
		if got, ok := AllowedLink(in); ok {
			t.Errorf("%q must be refused, kept %q", in, got)
		}
	}
}

func TestAllowedLinkResolvesDotSegmentsByTheSpec(t *testing.T) {
	for in, want := range map[string]string{
		"https://app.honeybadger.io/C/.b/../":   "https://app.honeybadger.io/C/",
		"https://app.honeybadger.io/a/./b/../c": "https://app.honeybadger.io/a/c",
		"https://app.honeybadger.io/a/%2e%2E/b": "https://app.honeybadger.io/b",
	} {
		if got, ok := AllowedLink(in); !ok || got != want {
			t.Errorf("%q: %q %v, want %q", in, got, ok, want)
		}
	}
}

func TestAllowedLinkRefusesHostsNeedingNormalization(t *testing.T) {
	for _, in := range []string{"https://%61pp.honeybadger.io/", "https://\uff41pp.honeybadger.io/", "https://app.honeybadger.io%2f@evil.com/", "https://app\u2024honeybadger\u2024io/", "https://app.honeybadger.io\u3002/"} {
		if got, ok := AllowedLink(in); ok {
			t.Errorf("%q must be refused (the port is never looser than new URL), kept %q", in, got)
		}
	}
}

func TestACallerThatIsNotAnAllowedFilerIsRefusedWith403(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	r, _ := s.Submit(input(1), Filer{Unit: "/other.service", Pid: 5})
	if r.OK || r.Status != 403 {
		t.Fatalf("%+v", r)
	}
}

func TestSubmittingTheSameSubjectAgainSupersedesTheOpenAsk(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	first := submit(t, s, input(1))
	second := submit(t, s, input(1, "title", "again"))
	if !second.OK || second.Superseded != first.ID {
		t.Fatalf("%+v", second)
	}
	if got := s.Get(first.ID); got == nil || str(got, "state") != StateSuper {
		t.Fatalf("first ask: %v", got)
	}
}

func TestTwentySixOpenAsksAreRefusedWith429(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	for i := 0; i < OpenCap; i++ {
		in := input(i)
		in.Set("subject", "hb-fault:"+strings.Repeat("0", 14)+string("0123456789abcdef"[i/16])+string("0123456789abcdef"[i%16]))
		if r := submit(t, s, in); !r.OK {
			t.Fatalf("ask %d: %+v", i, r)
		}
	}
	in := input(0)
	in.Set("subject", "hb-fault:ffffffffffffffff")
	if r := submit(t, s, in); r.OK || r.Status != 429 {
		t.Fatalf("%+v", r)
	}
}

func TestApproveHoldsALeaseOnlyTheHolderMaySettleAndALapsedLeaseReturnsToPending(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	id := submit(t, s, input(1)).ID
	step, _ := s.Approve(id)
	if !step.OK || step.Lease == "" {
		t.Fatalf("%+v", step)
	}
	if again, _ := s.Approve(id); again.OK {
		t.Fatal("an ask being approved cannot be approved again")
	}
	if wrong, _ := s.Settle(id, "p1", jscompat.Undefined{}, "wrong"); wrong.OK {
		t.Fatal("only the lease holder may settle")
	}
	e.now += LeaseMs + 1
	s.Prune()
	if got := str(s.Get(id), "state"); got != StatePend {
		t.Fatalf("a lapsed lease returns the ask to pending, got %s", got)
	}
	if late, _ := s.Settle(id, "p1", jscompat.Undefined{}, step.Lease); late.OK {
		t.Fatal("a lapsed lease must not settle")
	}
}

func TestARestartReturnsAnInFlightApprovalToPendingAndKeepsOrder(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	ids := []string{}
	for i := 1; i <= 3; i++ {
		ids = append(ids, submit(t, s, input(i)).ID)
	}
	s.Approve(ids[1])
	restarted := e.open()
	restarted.Load()
	list := restarted.List()
	if len(list) != 3 {
		t.Fatalf("%d asks", len(list))
	}
	for i, ask := range list {
		if str(ask, "id") != ids[i] || str(ask, "state") != StatePend {
			t.Fatalf("ask %d: %s %s", i, str(ask, "id"), str(ask, "state"))
		}
	}
}

func TestAnOpenAskExpiresAtItsTTLAndASettledOneIsKeptSevenDays(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	open := submit(t, s, input(1)).ID
	closed := submit(t, s, input(2)).ID
	s.Deny(closed)
	e.now = t0 + hour
	s.Prune()
	if got := str(s.Get(open), "state"); got != StateExp {
		t.Fatalf("open ask %s", got)
	}
	if s.Get(closed) == nil {
		t.Fatal("a denied ask is retained")
	}
	e.now = t0 + hour + RetainMs + 1
	s.Prune()
	if s.Get(closed) != nil {
		t.Fatal("closed asks are dropped after the retention period")
	}
}

func TestLockdownRefusesApproveAndSettle(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	id := submit(t, s, input(1)).ID
	step, _ := s.Approve(id)
	e.lock = true
	if r, _ := s.Settle(id, "p1", jscompat.Undefined{}, step.Lease); r.OK || !strings.Contains(r.Error, "lockdown") {
		t.Fatalf("%+v", r)
	}
}

func TestTheFileIsOneJSONLinePerAskAtMode0600(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	submit(t, s, input(1))
	raw, _ := os.ReadFile(e.file)
	if !strings.HasPrefix(string(raw), `{"id":"`) || !strings.HasSuffix(string(raw), "\n") || strings.Count(string(raw), "\n") != 1 {
		t.Fatalf("file %q", raw)
	}
	if info, _ := os.Stat(e.file); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode().Perm())
	}
}

func TestHandleFilesAnAskShowsItAndRefusesBadBodies(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	who := func() (Filer, bool) { return filer, true }
	body := func(text string) func() ([]byte, error) { return func() ([]byte, error) { return []byte(text), nil } }
	payload, _ := jscompat.Marshal(input(1))
	filed, err := Handle(s, "/ask", who, body(payload))
	if err != nil || filed.Status != 201 {
		t.Fatalf("%+v %v", filed, err)
	}
	id, _ := filed.Body.(*jscompat.Object).Get("id")
	if shown, _ := Handle(s, "/ask/"+id.(string), who, nil); shown.Status != 200 {
		t.Fatalf("%+v", shown)
	}
	if bad, _ := Handle(s, "/ask/zz", who, nil); bad.Status != 400 {
		t.Fatalf("%+v", bad)
	}
	if missing, _ := Handle(s, "/ask/ABCD", who, nil); missing.Status != 404 {
		t.Fatalf("%+v", missing)
	}
	if notJSON, _ := Handle(s, "/ask", who, body("{nope")); notJSON.Status != 400 {
		t.Fatalf("%+v", notJSON)
	}
	lone := `{"subject":"hb-fault:0000000000000001","source":"hb-fault","title":"a\ud800","body":""}`
	if refused, _ := Handle(s, "/ask", who, body(lone)); refused.Status != 400 {
		t.Fatalf("a lone surrogate escape in a body must be refused: %+v", refused)
	}
	if denied, _ := Handle(s, "/ask", func() (Filer, bool) { return Filer{}, false }, body(payload)); denied.Status != 403 {
		t.Fatalf("%+v", denied)
	}
}

func TestIsRouteMatchesOnMethodAndShape(t *testing.T) {
	cases := []struct {
		method, url string
		want        bool
	}{
		{"POST", "/ask", true}, {"GET", "/ask", false}, {"GET", "/ask/ABCD", true}, {"POST", "/ask/ABCD", false},
		{"GET", "/ask/", true}, {"GET", "/ask/a/b", false}, {"GET", "/ask?x=1", false}, {"GET", "/asks", false},
	}
	for _, c := range cases {
		if got := IsRoute(c.method, c.url); got != c.want {
			t.Errorf("%s %s: %v", c.method, c.url, got)
		}
	}
}
