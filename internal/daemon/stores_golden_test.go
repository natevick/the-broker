package daemon

import (
	"bytes"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"broker/internal/alerts"
	"broker/internal/asks"
	"broker/internal/grants"
	"broker/internal/jscompat"
	"broker/internal/policy"
	"broker/internal/queue"
)

const (
	sgStart  = int64(1_797_760_800_000)
	sgSecond = int64(1000)
	sgMinute = 60 * sgSecond
	sgHour   = 60 * sgMinute
	sgDay    = 24 * sgHour
	sgBootA  = "0123abcd-0123-4abc-8abc-0123456789ab"
	sgBootB  = "ffffffff-0123-4abc-8abc-0123456789ab"
)

func sgRead(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "stores", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func sgJSON(t *testing.T, text string) *jscompat.Object {
	t.Helper()
	parsed, err := jscompat.Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.(*jscompat.Object)
}

func sgStrings(o *jscompat.Object, key string) []string {
	v, _ := o.Get(key)
	out := []string{}
	for _, item := range v.([]any) {
		out = append(out, item.(string))
	}
	return out
}

func sgList(items []*jscompat.Object) []any {
	out := []any{}
	for _, item := range items {
		out = append(out, item)
	}
	return out
}

func sgOrNull(item *jscompat.Object) any {
	if item == nil {
		return nil
	}
	return item
}

func sgSame(t *testing.T, label string, want *jscompat.Object, key string, got any) {
	t.Helper()
	expected, _ := want.Get(key)
	a, errA := jscompat.Marshal(expected)
	b, errB := jscompat.Marshal(got)
	if errA != nil || errB != nil || a != b {
		t.Errorf("%s: %s differ (%v %v)\n  ts: %s\n  go: %s", label, key, errA, errB, a, b)
	}
}

func sgSameFile(t *testing.T, label, file string, want string) {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil || string(raw) != want {
		t.Errorf("%s: the files differ (%v)\n  ts: %s\n  go: %s", label, err, want, raw)
	}
}

func sgSeed(t *testing.T, content []byte) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "seeded")
	if err := os.WriteFile(file, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

type sgGrants struct {
	t      *testing.T
	now    int64
	boot   string
	engine *policy.Engine
	events []any
}

func newSgGrants(t *testing.T) *sgGrants {
	file := filepath.Join(t.TempDir(), "policy.yaml")
	text := "default: ask\nrules:\n  - match: \"echo *\"\n    action: allow\n  - match: \"ls*\"\n    action: allow\n"
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return &sgGrants{t: t, now: sgStart, boot: sgBootA, engine: policy.NewEngine(file, io.Discard), events: []any{}}
}

func (h *sgGrants) open(file string) *grants.Store {
	s := grants.New(file, grants.Hooks{
		AwsAllowed: func(name string) bool { return h.engine.EvaluateAwsProfile(name) != policy.Deny },
		FileAction: func(argv []string) policy.Action {
			return h.engine.FileAction(policy.Argv(argv), policy.CredentialRequest{})
		},
		SessionAlive: func(pid, starttime int64) bool { return pid == 4242 && starttime == 99 },
		OnEvent: func(op string, g *jscompat.Object, requestID *int64) {
			id, _ := g.Get("id")
			var request any
			if requestID != nil {
				request = float64(*requestID)
			}
			h.events = append(h.events, []any{op, id, request})
		},
	})
	s.Clock = func() int64 { return h.now }
	s.BootID = func() string { return h.boot }
	s.Log = &bytes.Buffer{}
	return s
}

func sgPinned() (*grants.Source, *grants.SessionMatch) {
	boot := sgBootA
	identity := &grants.Identity{Pid: 4242, Starttime: 99, BootID: &boot}
	source := &grants.Source{Action: "echo pinned", Creds: []string{}, Session: &grants.RequestSession{Status: "verified", Identity: identity, ShortID: "abc12345"}}
	return source, &grants.SessionMatch{Status: "verified", Identity: identity}
}

func TestCaseGrantStoreRoundTrip(t *testing.T) {
	want := sgJSON(t, string(sgRead(t, "grants.read.json")))
	written := sgRead(t, "grants.written.json")
	ids := sgStrings(want, "ids")
	source, session := sgPinned()

	h := newSgGrants(t)
	file := filepath.Join(t.TempDir(), "grants.json")
	s := h.open(file)
	random, err := hex.DecodeString(strings.Join(ids, ""))
	if err != nil {
		t.Fatal(err)
	}
	s.Rand = bytes.NewReader(random)
	create := func(body string, from *grants.Source, requestID *int64) {
		t.Helper()
		if r := s.Apply("create", sgJSON(t, body), from, requestID); !r.OK {
			t.Fatalf("create %s: %s", body, r.Error)
		}
	}
	seven := int64(7)
	create(`{"match":"echo hi","duration":"15m","note":"short"}`, nil, nil)
	create(`{"match":"ls *","duration":"8h","creds":["B","A"],"profile":"p"}`, nil, nil)
	create(`{"match":"echo forever","duration":"indefinite"}`, nil, nil)
	create(`{"match":"echo brief","duration":5000}`, nil, nil)
	create(`{"match":"echo pinned"}`, source, &seven)
	s.Use(ids[0], 8)
	s.Apply("revoke", object("id", ids[2]), nil, nil)
	s.Apply("extend", object("id", ids[1], "duration", "1h"), nil, nil)
	sgSameFile(t, "an empty store written by TS and by Go ends in the same file", file, string(written))

	read := func(label, boot string, golden *jscompat.Object, script func(*sgGrants, string) []any) {
		t.Helper()
		h := newSgGrants(t)
		h.boot = boot
		file := sgSeed(t, written)
		results := script(h, file)
		sgSame(t, label, golden, "results", results)
		sgSame(t, label, golden, "events", h.events)
		final, _ := golden.Get("final")
		sgSameFile(t, label, file, final.(string))
	}
	section := func(key string) *jscompat.Object {
		v, _ := want.Get(key)
		return v.(*jscompat.Object)
	}
	pinned := []string{"echo", "pinned"}
	read("TS wrote, Go reads", sgBootA, section("main"), func(h *sgGrants, file string) []any {
		s := h.open(file)
		out := []any{}
		void := func(run func()) { run(); out = append(out, nil) }
		list := func() { out = append(out, sgList(s.List())) }
		find := func(request *grants.SessionMatch) {
			out = append(out, sgOrNull(s.Find(pinned, grants.Context{Creds: []string{}}, false, request)))
		}
		void(s.Load)
		list()
		find(session)
		find(nil)
		void(func() { h.now += 6000 })
		list()
		void(func() { h.now += 16 * sgMinute })
		list()
		void(s.Prune)
		void(func() { s = h.open(file) })
		void(s.Load)
		list()
		void(func() { h.now += 2 * sgHour })
		list()
		void(s.Prune)
		list()
		return out
	})
	read("a grant pinned to another boot is never found and drops out on load", sgBootB, section("other"), func(h *sgGrants, file string) []any {
		s := h.open(file)
		s.Load()
		return []any{nil, sgOrNull(s.Find(pinned, grants.Context{Creds: []string{}}, false, session)), sgList(s.List())}
	})
}

func TestCaseQueueStoreRoundTrip(t *testing.T) {
	want := sgJSON(t, string(sgRead(t, "queue.read.json")))
	written := sgRead(t, "queue.written.jsonl")
	now := sgStart
	expired := []any{}
	open := func(file string) *queue.Store {
		s := queue.New(file, queue.Hooks{TTLMs: float64(sgHour), OnExpired: func(e *jscompat.Object) { expired = append(expired, e) }})
		s.Clock = func() int64 { return now }
		s.Log = &bytes.Buffer{}
		return s
	}
	file := filepath.Join(t.TempDir(), "queue.jsonl")
	s := open(file)
	for _, entry := range []string{
		`{"id":1,"command":"git","args":["push1"],"fullCommand":"git push1","reason":"ship","queuedAt":"2026-12-20T09:59:00.000Z"}`,
		`{"id":2,"command":"git","args":["push2"],"fullCommand":"git push2","reason":"ship","queuedAt":"2026-12-20T09:58:00.000Z","profile":"p","credentials":["B","A"]}`,
		`{"id":3,"command":"git","args":["push3"],"fullCommand":"git push3","reason":"ship","queuedAt":"2026-12-20T08:00:00.000Z"}`,
		`{"id":1,"command":"git","args":["push1"],"fullCommand":"git push1","reason":"ship","queuedAt":"2026-12-20T09:59:00.000Z"}`,
		`{"id":4,"command":"","fullCommand":"write /srv/x","queuedAt":"2026-12-20T10:00:00.000Z","writeFile":{"path":"/srv/x","content":"é😀"}}`,
	} {
		if _, err := s.Add(sgJSON(t, entry)); err != nil {
			t.Fatal(err)
		}
	}
	sgSameFile(t, "an empty store written by TS and by Go ends in the same file", file, string(written))

	now, expired = sgStart, []any{}
	file = sgSeed(t, written)
	s = open(file)
	results := []any{}
	list := func() {
		items, err := s.List()
		if err != nil {
			t.Fatal(err)
		}
		results = append(results, sgList(items))
	}
	tick := func(by int64) { now += by; results = append(results, nil) }
	list()
	got, err := s.Get(2)
	if err != nil {
		t.Fatal(err)
	}
	results = append(results, sgOrNull(got))
	tick(30 * sgMinute)
	list()
	swept, err := s.Prune()
	if err != nil {
		t.Fatal(err)
	}
	results = append(results, sgList(swept))
	tick(40 * sgMinute)
	list()
	removed, err := s.Remove(4)
	if err != nil {
		t.Fatal(err)
	}
	results = append(results, removed)
	tick(sgDay)
	list()
	sgSame(t, "TS wrote, Go reads", want, "results", results)
	sgSame(t, "TS wrote, Go reads", want, "events", expired)
	final, _ := want.Get("final")
	sgSameFile(t, "TS wrote, Go reads", file, final.(string))
}

func TestCaseAlertStoreRoundTrip(t *testing.T) {
	want := sgJSON(t, string(sgRead(t, "alerts.read.json")))
	written := sgRead(t, "alerts.written.jsonl")
	now := sgStart
	random := func(key string) io.Reader {
		raw, err := hex.DecodeString(strings.Join(sgStrings(want, key), ""))
		if err != nil {
			t.Fatal(err)
		}
		return bytes.NewReader(raw)
	}
	source := random("ids")
	open := func(file string) *alerts.Store {
		s := alerts.New(file)
		s.Clock = func() int64 { return now }
		s.Rand = source
		s.Log = &bytes.Buffer{}
		return s
	}
	peer := func() *jscompat.Object { return object("status", "verified", "id", "abc12345") }
	add := func(s *alerts.Store, text string, from *jscompat.Object, key string) *jscompat.Object {
		t.Helper()
		entry, ok, err := s.Add(text, from, key)
		if err != nil || !ok {
			t.Fatalf("add %s: %v %v", text, ok, err)
		}
		return entry
	}
	ids := sgStrings(want, "ids")
	file := filepath.Join(t.TempDir(), "alerts.jsonl")
	s := open(file)
	add(s, "first", peer(), "k1")
	now += sgSecond
	add(s, "second 😀", object("status", "unverified", "herdrPane", "p1"), "k2")
	now += sgSecond
	add(s, "third", peer(), "k1")
	if _, err := s.Dismiss(ids[1]); err != nil {
		t.Fatal(err)
	}
	sgSameFile(t, "an empty store written by TS and by Go ends in the same file", file, string(written))

	now, source = sgStart, random("readIds")
	file = sgSeed(t, written)
	s = open(file)
	results := []any{}
	list := func() { results = append(results, sgList(s.List())) }
	added := func(text string) {
		entry := add(s, text, peer(), "k1")
		results = append(results, object("ok", true, "entry", entry))
	}
	list()
	added("fourth")
	s = open(file)
	results = append(results, nil)
	list()
	dismissed, err := s.Dismiss(ids[0])
	if err != nil {
		t.Fatal(err)
	}
	results = append(results, dismissed)
	now += 11 * sgMinute
	results = append(results, nil)
	added("fifth")
	list()
	sgSame(t, "TS wrote, Go reads", want, "results", results)
	final, _ := want.Get("final")
	sgSameFile(t, "TS wrote, Go reads", file, final.(string))
}

func TestCaseAskStoreRoundTrip(t *testing.T) {
	want := sgJSON(t, string(sgRead(t, "asks.read.json")))
	written := sgRead(t, "asks.written.jsonl")
	ids, leases := sgStrings(want, "ids"), sgStrings(want, "leases")
	now := sgStart
	events := []any{}
	filer := asks.Filer{Unit: "/system.slice/agent-webhooks.service", Pid: 77}
	open := func(file string) *asks.Store {
		s := asks.New(file, asks.Hooks{
			TTLMs:      float64(2 * sgHour),
			FilerUnits: []string{filer.Unit},
			Refusal:    func() string { return "" },
			OnRefused:  func(f asks.Filer, message string) { events = append(events, []any{"refused", f.Unit, message}) },
			OnEvent: func(kind string, ask *jscompat.Object, detail string) {
				id, _ := ask.Get("id")
				events = append(events, []any{kind, id, detail})
			},
		})
		s.Clock = func() int64 { return now }
		s.Log = &bytes.Buffer{}
		return s
	}
	var random []byte
	for _, id := range ids {
		for _, letter := range []byte(id) {
			random = append(random, byte(strings.IndexByte(asks.IDAlphabet, letter)))
		}
	}
	lease, err := hex.DecodeString(leases[0])
	if err != nil {
		t.Fatal(err)
	}
	later, err := hex.DecodeString(leases[1])
	if err != nil {
		t.Fatal(err)
	}
	random = append(append(random, lease...), later...)

	file := filepath.Join(t.TempDir(), "asks.jsonl")
	s := open(file)
	s.Rand = bytes.NewReader(random)
	submit := func(n, title string) {
		t.Helper()
		input := object("subject", "hb-fault:000000000000000"+n, "source", "hb-fault", "title", title, "body", "Body\n"+n+" é😀", "link", "https://app.honeybadger.io/projects/1/faults/1?a=b c")
		if r, err := s.Submit(input, filer); err != nil || !r.OK {
			t.Fatalf("submit %s: %+v %v", n, r, err)
		}
	}
	submit("1", "Fault 1")
	submit("2", "Fault 2")
	submit("3", "Fault 3")
	submit("1", "again")
	undefined := jscompat.Undefined{}
	s.Approve(ids[1])
	s.Settle(ids[1], "p1", undefined, leases[0])
	s.Deny(ids[2])
	s.Approve(ids[3])
	sgSameFile(t, "an empty store written by TS and by Go ends in the same file", file, string(written))

	now, events = sgStart, []any{}
	file = sgSeed(t, written)
	s = open(file)
	results := []any{}
	void := func(run func()) { run(); results = append(results, nil) }
	list := func() { results = append(results, sgList(s.List())) }
	tick := func(by int64) { void(func() { now += by }) }
	void(s.Load)
	list()
	tick(6 * sgMinute)
	list()
	tick(sgHour)
	list()
	void(func() { s = open(file); s.Load() })
	list()
	tick(2 * sgHour)
	list()
	tick(8 * sgDay)
	list()
	sgSame(t, "TS wrote, Go reads", want, "results", results)
	sgSame(t, "TS wrote, Go reads", want, "events", events)
	final, _ := want.Get("final")
	sgSameFile(t, "TS wrote, Go reads", file, final.(string))
}
