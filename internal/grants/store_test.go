package grants

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"broker/internal/jscompat"
	"broker/internal/policy"
)

const (
	bootA = "0123abcd-0123-4abc-8abc-0123456789ab"
	bootB = "ffffffff-0123-4abc-8abc-0123456789ab"
	t0    = int64(1_797_760_800_000)
	min   = int64(60_000)
)

type env struct {
	t      *testing.T
	file   string
	now    int64
	boot   string
	alive  bool
	events []string
}

func newEnv(t *testing.T) *env {
	return &env{t: t, file: filepath.Join(t.TempDir(), "grants.json"), now: t0, boot: bootA, alive: true}
}

func (e *env) open() *Store {
	s := New(e.file, Hooks{
		FileAction:   func(argv []string) policy.Action { return policy.Ask },
		AwsAllowed:   func(string) bool { return true },
		SessionAlive: func(pid, start int64) bool { return e.alive && pid == 4242 && start == 99 },
		OnEvent: func(op string, g *jscompat.Object, _ *int64) {
			id, _ := g.Get("id")
			e.events = append(e.events, op+":"+id.(string))
		},
	})
	s.Clock = func() int64 { return e.now }
	s.BootID = func() string { return e.boot }
	s.Log = &bytes.Buffer{}
	return s
}

func obj(kv ...any) *jscompat.Object {
	o := jscompat.NewObject()
	for i := 0; i < len(kv); i += 2 {
		o.Set(kv[i].(string), kv[i+1])
	}
	return o
}

func idOf(t *testing.T, r Reply) string {
	t.Helper()
	if !r.OK || r.Grant == nil {
		t.Fatalf("not ok: %+v", r)
	}
	id, _ := r.Grant.Get("id")
	return id.(string)
}

func bp(s string) *string { return &s }

func pinnedSource() *Source {
	return &Source{Action: "echo pinned", Session: &RequestSession{Status: "verified", ShortID: "abc12345", Identity: &Identity{Pid: 4242, Starttime: 99, BootID: bp(bootA)}}}
}

func request(boot string) *SessionMatch {
	return &SessionMatch{Status: "verified", Identity: &Identity{Pid: 4242, Starttime: 99, BootID: bp(boot)}}
}

func find(s *Store, argv ...string) *jscompat.Object { return s.Find(argv, Context{}, false, nil) }

func TestAGrantNeverOutlivesItsExpiry(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	s.Apply("create", obj("match", "echo hi", "duration", "15m"), nil, nil)
	e.now = t0 + 15*min - 1
	if find(s, "echo", "hi") == nil {
		t.Fatal("a grant is usable until its expiry")
	}
	e.now = t0 + 15*min
	if find(s, "echo", "hi") != nil {
		t.Fatal("a grant must not be found at its expiry instant")
	}
	if len(s.List()) != 0 {
		t.Fatal("an expired grant must not be listed")
	}
	if raw, _ := os.ReadFile(e.file); strings.Contains(string(raw), "echo hi") {
		t.Fatalf("an expired grant must be gone from the file: %s", raw)
	}
	expires := 0
	for _, ev := range e.events {
		if strings.HasPrefix(ev, "expire:") {
			expires++
		}
	}
	if expires != 1 {
		t.Fatalf("expire events: %v", e.events)
	}
}

func TestAnExpiredGrantInTheFileIsDroppedOnLoad(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	s.Apply("create", obj("match", "echo hi", "duration", 5000.0), nil, nil)
	e.now = t0 + 5000
	restarted := e.open()
	restarted.Load()
	if len(restarted.List()) != 0 {
		t.Fatal("a grant that expired while the broker was down must not come back")
	}
}

func TestAnIndefiniteGrantHasNoExpiryAndSurvivesTime(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	s.Apply("create", obj("match", "echo hi", "duration", "indefinite"), nil, nil)
	e.now = t0 + 400*24*60*min
	if find(s, "echo", "hi") == nil {
		t.Fatal("an indefinite grant must not lapse")
	}
}

func TestAPinnedGrantIsFoundForItsOwnSessionOnItsOwnBoot(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	id := idOf(t, s.Apply("create", obj("match", "echo pinned"), pinnedSource(), nil))
	g := s.Find([]string{"echo", "pinned"}, Context{}, false, request(bootA))
	if g == nil {
		t.Fatal("the control case must find the grant")
	}
	if got, _ := g.Get("id"); got != id {
		t.Fatalf("found %v", got)
	}
}

func TestAGrantPinnedToABootIsNotFoundForARequestFromAnotherBoot(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	s.Apply("create", obj("match", "echo pinned"), pinnedSource(), nil)
	if s.Find([]string{"echo", "pinned"}, Context{}, false, request(bootB)) != nil {
		t.Fatal("the request identity names another boot, so the pin must not match")
	}
	upper := strings.ToUpper(bootA)
	if s.Find([]string{"echo", "pinned"}, Context{}, false, request(upper)) == nil {
		t.Fatal("boot ids compare case-insensitively")
	}
}

func TestAGrantPinnedToABootIsNotFoundOnceTheBrokerHasRebooted(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	s.Apply("create", obj("match", "echo pinned"), pinnedSource(), nil)
	e.boot = bootB
	if s.Find([]string{"echo", "pinned"}, Context{}, false, request(bootA)) != nil {
		t.Fatal("the pin names a boot that is over, even though the request claims it")
	}
	e.boot = bootA
	e.alive = false
	if s.Find([]string{"echo", "pinned"}, Context{}, false, request(bootA)) != nil {
		t.Fatal("a pinned grant needs its session process alive")
	}
}

func TestPinAliveRequiresMatchingWellFormedBootIdsAndALiveProcess(t *testing.T) {
	alive := func(pid, start int64) bool { return pid == 1 && start == 2 }
	cases := []struct {
		name string
		pin  *string
		boot string
		want bool
	}{
		{"same boot", bp(bootA), bootA, true},
		{"case differs", bp(strings.ToUpper(bootA)), bootA, true},
		{"other boot", bp(bootA), bootB, false},
		{"pin without boot id", nil, bootA, false},
		{"empty pin", bp(""), bootA, false},
		{"unknown current boot", bp(bootA), "", false},
		{"malformed on both sides", bp("nope"), "nope", false},
	}
	for _, c := range cases {
		if got := PinAlive(1, 2, c.pin, alive, c.boot); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
	if PinAlive(1, 3, bp(bootA), alive, bootA) {
		t.Error("a dead process is not alive")
	}
	if PinAlive(1, 2, bp(bootA), func(int64, int64) bool { panic("boom") }, bootA) {
		t.Error("a panicking liveness probe is not alive")
	}
}

func TestAFileThatIsNotMode0600IsRefused(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	s.Apply("create", obj("match", "echo hi", "duration", "indefinite"), nil, nil)
	os.Chmod(e.file, 0o644)
	reopened := e.open()
	reopened.Load()
	if len(reopened.List()) != 0 {
		t.Fatal("a group-readable grants file must be refused")
	}
	if _, err := os.Stat(e.file); err != nil {
		t.Fatal("a refused file is left where it is")
	}
}

func TestACorruptFileIsQuarantinedAndTheStoreStartsEmpty(t *testing.T) {
	e := newEnv(t)
	os.WriteFile(e.file, []byte("{not json"), 0o600)
	s := e.open()
	s.Load()
	if len(s.List()) != 0 {
		t.Fatal("corrupt file must load as empty")
	}
	if _, err := os.Stat(e.file + ".corrupt"); err != nil {
		t.Fatalf("corrupt file not quarantined: %v", err)
	}
}

func TestTheFileIsPrettyPrintedWithTwoSpacesInVersionedFormatAtMode0600(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	id := idOf(t, s.Apply("create", obj("match", "echo hi", "duration", "indefinite", "note", "n"), nil, nil))
	want := "{\n  \"version\": 1,\n  \"grants\": [\n    {\n      \"id\": \"" + id + "\",\n      \"match\": \"echo hi\",\n      \"creds\": [],\n      \"expiresAt\": null,\n      \"note\": \"n\",\n      \"createdAt\": 1797760800000,\n      \"uses\": 0,\n      \"session\": \"*\"\n    }\n  ],\n  \"revoked\": []\n}"
	raw, _ := os.ReadFile(e.file)
	if string(raw) != want {
		t.Fatalf("file:\n%s\nwant:\n%s", raw, want)
	}
	if info, _ := os.Stat(e.file); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode().Perm())
	}
	if matches, _ := filepath.Glob(e.file + ".*.tmp"); len(matches) != 0 {
		t.Fatalf("temp files left behind: %v", matches)
	}
}

func TestARevokedGrantIsGoneAndItsIdIsTombstoned(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	id := idOf(t, s.Apply("create", obj("match", "echo hi", "duration", "indefinite"), nil, nil))
	if r := s.Apply("revoke", obj("id", id), nil, nil); !r.OK {
		t.Fatalf("revoke: %+v", r)
	}
	if find(s, "echo", "hi") != nil {
		t.Fatal("a revoked grant must not match")
	}
	raw, _ := os.ReadFile(e.file)
	if !strings.Contains(string(raw), `"revoked": [`+"\n    \""+id+"\"") {
		t.Fatalf("tombstone missing: %s", raw)
	}
}

func TestAGrantTheDenyRulesRefuseIsNotCreated(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	s.hooks.FileAction = func(argv []string) policy.Action {
		if len(argv) > 0 && argv[0] == "rm" {
			return policy.Deny
		}
		return policy.Ask
	}
	if r := s.Apply("create", obj("match", "rm -rf x"), nil, nil); r.OK {
		t.Fatal("a command the policy denies cannot be granted")
	}
	if len(s.List()) != 0 {
		t.Fatal("nothing may be stored")
	}
}

func TestUseCountsAndRecordsTheRequestThatUsedTheGrant(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	id := idOf(t, s.Apply("create", obj("match", "echo hi", "duration", "indefinite"), nil, nil))
	s.Use(id, 5)
	s.Use(id, 6)
	if uses, _ := s.List()[0].Get("uses"); uses != float64(2) {
		t.Fatalf("uses %v", uses)
	}
	if raw, _ := os.ReadFile(e.file); !strings.Contains(string(raw), `"uses": 2`) {
		t.Fatalf("uses not persisted: %s", raw)
	}
}

func TestACredentialedGrantIsSkippedForAutonomousRequests(t *testing.T) {
	e := newEnv(t)
	s := e.open()
	if r := s.Apply("create", obj("match", "echo hi", "duration", "indefinite", "profile", "personal", "creds", []any{"GH_TOKEN"}), nil, nil); !r.OK {
		t.Fatalf("create: %+v", r)
	}
	ctx := Context{Profile: bp("personal"), Creds: []string{"GH_TOKEN"}}
	if s.Find([]string{"echo", "hi"}, ctx, false, nil) == nil {
		t.Fatal("control")
	}
	if s.Find([]string{"echo", "hi"}, ctx, true, nil) != nil {
		t.Fatal("an autonomous request must not use a credentialed grant")
	}
}
