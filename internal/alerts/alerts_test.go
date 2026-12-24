package alerts

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"broker/internal/jscompat"
)

type fixture struct {
	file string
	now  int64
}

func newFixture(t *testing.T) *fixture {
	return &fixture{file: filepath.Join(t.TempDir(), "state", "alerts.jsonl"), now: 1_797_760_800_000}
}

func (f *fixture) open() *Store {
	s := New(f.file)
	s.Clock = func() int64 { return f.now }
	s.Log = &bytes.Buffer{}
	return s
}

func sp(s string) *string { return &s }

func peerOf(id string) *jscompat.Object { return Peer(Label{ID: sp(id), Status: "verified"}) }

func TestAnAlertIsStoredWithAnIdTimestampAndUnreadFlag(t *testing.T) {
	f := newFixture(t)
	s := f.open()
	entry, ok, err := s.Add("hello", peerOf("abc"), "abc")
	if err != nil || !ok {
		t.Fatalf("add: %v %v", ok, err)
	}
	id, _ := entry.Get("id")
	if len(id.(string)) != 10 {
		t.Fatalf("id %v", id)
	}
	text, _ := jscompat.Marshal(entry)
	want := `{"id":"` + id.(string) + `","at":"2026-12-20T10:00:00.000Z","text":"hello","peer":{"id":"abc","status":"verified"},"read":false}`
	if text != want {
		t.Fatalf("entry %s", text)
	}
	if info, _ := os.Stat(f.file); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode().Perm())
	}
}

func TestTextIsCappedAtFourThousandUnitsWithAnEllipsis(t *testing.T) {
	s := newFixture(t).open()
	long := strings.Repeat("😀", 2500)
	entry, _, _ := s.Add(long, peerOf("a"), "a")
	got, _ := entry.Get("text")
	text := got.(string)
	if jscompat.Len(text) != TextMax || !strings.HasSuffix(text, "…") {
		t.Fatalf("len %d, suffix %q", jscompat.Len(text), text[len(text)-3:])
	}
	exact := strings.Repeat("a", TextMax)
	entry, _, _ = s.Add(exact, peerOf("b"), "b")
	if got, _ := entry.Get("text"); got != exact {
		t.Fatal("a text of exactly the cap must be kept whole")
	}
}

func TestACallerIsLimitedToTwentyAlertsInTheWindowAndTheWindowSlides(t *testing.T) {
	f := newFixture(t)
	s := f.open()
	for i := 0; i < CallerLimit; i++ {
		if _, ok, _ := s.Add("x", peerOf("a"), "a"); !ok {
			t.Fatalf("alert %d refused", i)
		}
	}
	if _, ok, _ := s.Add("x", peerOf("a"), "a"); ok {
		t.Fatal("the 21st alert from one caller must be refused")
	}
	if _, ok, _ := s.Add("x", peerOf("b"), "b"); !ok {
		t.Fatal("another caller is not affected")
	}
	f.now += LimitWindowMs
	if _, ok, _ := s.Add("x", peerOf("a"), "a"); !ok {
		t.Fatal("after the window the caller may file again")
	}
}

func TestAllCallersTogetherAreLimitedToSixtyInTheWindow(t *testing.T) {
	f := newFixture(t)
	s := f.open()
	accepted := 0
	for i := 0; i < 70; i++ {
		key := string(rune('a' + i%10))
		if _, ok, _ := s.Add("x", peerOf(key), key); ok {
			accepted++
		}
	}
	if accepted != GlobalLimit {
		t.Fatalf("accepted %d", accepted)
	}
}

func TestOnlyTheNewestFiveHundredAlertsAreKept(t *testing.T) {
	f := newFixture(t)
	s := f.open()
	for i := 0; i < Keep+10; i++ {
		f.now += LimitWindowMs + 1
		s.Add("n", peerOf("a"), "a")
	}
	if got := len(s.List()); got != Keep {
		t.Fatalf("kept %d", got)
	}
	if got := len(f.open().List()); got != Keep {
		t.Fatalf("kept %d after a restart", got)
	}
}

func TestDismissMarksReadAndSurvivesARestart(t *testing.T) {
	f := newFixture(t)
	s := f.open()
	entry, _, _ := s.Add("x", peerOf("a"), "a")
	id, _ := entry.Get("id")
	if ok, _ := s.Dismiss(id.(string)); !ok {
		t.Fatal("dismiss")
	}
	if ok, _ := s.Dismiss("nope"); ok {
		t.Fatal("an unknown id is not dismissed")
	}
	got := f.open().List()
	if read, _ := got[0].Get("read"); read != true {
		t.Fatalf("read %v", read)
	}
}

func TestUnreadableLinesAreSkippedNotFatal(t *testing.T) {
	f := newFixture(t)
	os.MkdirAll(filepath.Dir(f.file), 0o700)
	os.WriteFile(f.file, []byte(`{"id":"a1"}`+"\n{bad\n\n"+`{"id":"a2"}`+"\n"), 0o600)
	if got := len(f.open().List()); got != 2 {
		t.Fatalf("loaded %d", got)
	}
}

func TestPeerAndCallerKeyNameTheVerifiedSessionOrUnverified(t *testing.T) {
	if CallerKey(Label{Status: "unverified"}) != "unverified" || CallerKey(Label{ID: sp("abc"), Status: "verified"}) != "abc" {
		t.Fatal("caller key")
	}
	text, _ := jscompat.Marshal(Peer(Label{Status: "unverified", HerdrPane: sp("p1")}))
	if text != `{"status":"unverified","herdrPane":"p1"}` {
		t.Fatalf("peer %s", text)
	}
}

type fakeTimer struct {
	after time.Duration
	fire  func()
	stop  bool
}

func TestADeviceCodeIsHeldUntilItsTTLThenDropped(t *testing.T) {
	now := int64(1_797_760_800_000)
	var timers []*fakeTimer
	d := NewDeviceCodes(DeviceCodeTTL)
	d.Clock = func() int64 { return now }
	d.Log = &bytes.Buffer{}
	d.After = func(after time.Duration, fire func()) func() {
		ft := &fakeTimer{after: after, fire: fire}
		timers = append(timers, ft)
		return func() { ft.stop = true }
	}
	changes := 0
	d.OnChange(func() { changes++ })
	d.Add("s1", "sess", DeviceCode{VerificationURL: "https://x/y", UserCode: "ABCD-1234"})
	if len(d.List()) != 1 || timers[0].after != 10*time.Minute {
		t.Fatalf("held %d, timer %v", len(d.List()), timers[0].after)
	}
	text, _ := jscompat.Marshal(d.List()[0])
	want := `{"id":"s1","session":"sess","verificationUrl":"https://x/y","userCode":"ABCD-1234","at":"2026-12-20T10:00:00.000Z","expiresAt":"2026-12-20T10:10:00.000Z"}`
	if text != want {
		t.Fatalf("entry %s", text)
	}
	d.Add("s1", "sess", DeviceCode{VerificationURL: "https://x/z", UserCode: "EFGH-5678"})
	if !timers[0].stop || len(d.List()) != 1 {
		t.Fatal("re-adding replaces the entry and cancels its timer")
	}
	timers[1].fire()
	if len(d.List()) != 0 || changes != 4 {
		t.Fatalf("after expiry: held %d, changes %d", len(d.List()), changes)
	}
}

func TestAGcpLoginLinkIsHeldLikeADeviceCodeWithAKindAndNoUserCode(t *testing.T) {
	now := int64(1_797_760_800_000)
	d := NewDeviceCodes(DeviceCodeTTL)
	d.Clock = func() int64 { return now }
	d.Log = &bytes.Buffer{}
	d.After = func(time.Duration, func()) func() { return func() {} }
	d.AddLogin("gl1", "gcp", "https://accounts.google.com/o/oauth2/auth?x=1")
	text, _ := jscompat.Marshal(d.List()[0])
	want := `{"id":"gl1","session":"gcp","verificationUrl":"https://accounts.google.com/o/oauth2/auth?x=1","userCode":"","at":"2026-12-20T10:00:00.000Z","expiresAt":"2026-12-20T10:10:00.000Z","kind":"gcp-login"}`
	if text != want {
		t.Errorf("%s", text)
	}
	d.Add("s1", "sess", DeviceCode{VerificationURL: "https://x/y", UserCode: "ABCD-1234"})
	if again, _ := jscompat.Marshal(d.List()[1]); strings.Contains(again, "kind") {
		t.Errorf("an AWS device code has no kind: %s", again)
	}
	d.Remove("gl1")
	if len(d.List()) != 1 {
		t.Error("removed like any device code")
	}
}
