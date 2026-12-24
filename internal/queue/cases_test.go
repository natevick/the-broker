package queue

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"broker/internal/jscompat"
)

const (
	caseNow  = int64(1_793_966_400_000)
	caseHour = int64(60 * 60 * 1000)
)

type caseQueue struct {
	t       *testing.T
	dir     string
	now     int64
	next    int64
	seq     int
	file    string
	expired []*jscompat.Object
}

func newCaseQueue(t *testing.T) *caseQueue {
	return &caseQueue{t: t, dir: t.TempDir(), now: caseNow, next: 1000}
}

func (h *caseQueue) open(file string) *Store {
	s := New(file, Hooks{TTLMs: float64(24 * caseHour), OnExpired: func(e *jscompat.Object) { h.expired = append(h.expired, e) }})
	s.Clock = func() int64 { return h.now }
	s.Log = &bytes.Buffer{}
	return s
}

func (h *caseQueue) fresh() *Store {
	h.seq++
	h.file = filepath.Join(h.dir, "queue-"+jscompat.FormatNumber(float64(h.seq))+".jsonl")
	return h.open(h.file)
}

func (h *caseQueue) entry(kv ...any) *jscompat.Object {
	h.next++
	e := jscompat.NewObject()
	e.Set("id", float64(h.next))
	e.Set("command", "psql")
	e.Set("args", []any{"-c", "select pg_cancel_backend(1)"})
	e.Set("cwd", "/run/empty")
	e.Set("fullCommand", "psql -c select pg_cancel_backend(1)")
	e.Set("queuedAt", iso(h.now))
	for at := 0; at < len(kv); at += 2 {
		if _, drop := kv[at+1].(jscompat.Undefined); drop {
			e.Delete(kv[at].(string))
			continue
		}
		e.Set(kv[at].(string), kv[at+1])
	}
	return e
}

func (h *caseQueue) write(id float64) *jscompat.Object {
	target := jscompat.NewObject()
	target.Set("path", "/x")
	target.Set("content", "same")
	return h.entry("id", id, "command", "", "args", jscompat.Undefined{}, "cwd", jscompat.Undefined{}, "fullCommand", "write /x", "writeFile", target)
}

func (h *caseQueue) add(s *Store, e *jscompat.Object) AddResult {
	h.t.Helper()
	r, err := s.Add(e)
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

func (h *caseQueue) list(s *Store) []*jscompat.Object {
	h.t.Helper()
	out, err := s.List()
	if err != nil {
		h.t.Fatal(err)
	}
	return out
}

func (h *caseQueue) seed(entries ...*jscompat.Object) {
	h.t.Helper()
	raw := ""
	for _, e := range entries {
		text, err := jscompat.Marshal(e)
		if err != nil {
			h.t.Fatal(err)
		}
		raw += text + "\n"
	}
	if err := os.WriteFile(h.file, []byte(raw), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func idOf(e *jscompat.Object) float64 {
	if e == nil {
		return -1
	}
	v, _ := e.Get("id")
	f, _ := v.(float64)
	return f
}

func TestCaseQueueDuplicates(t *testing.T) {
	h := newCaseQueue(t)
	s := h.fresh()
	changes := 0
	s.OnChange(func() { changes++ })
	first := h.add(s, h.entry())
	if first.Status != "added" || len(h.list(s)) != 1 || changes != 1 {
		t.Fatalf("D1: a first add is stored: %s %d %d", first.Status, len(h.list(s)), changes)
	}
	again := h.add(s, h.entry("reason", "second reason"))
	if again.Status != "duplicate" || idOf(again.Entry) != idOf(first.Entry) || len(h.list(s)) != 1 {
		t.Errorf("D2: the same argv, cwd, profile and creds is not queued twice and returns the existing id: %s %v", again.Status, idOf(again.Entry))
	}
	if _, has := h.list(s)[0].Get("reason"); changes != 1 || has {
		t.Errorf("D3: a duplicate changes nothing and keeps the first reason: %d changes", changes)
	}

	for _, c := range []struct {
		label      string
		key        string
		value      any
		credential bool
	}{
		{"another argument", "args", []any{"-c", "select pg_cancel_backend(2)"}, false},
		{"no arguments", "args", jscompat.Undefined{}, false},
		{"another command", "command", "psql2", false},
		{"another cwd", "cwd", "/elsewhere", false},
		{"a profile", "profile", "workco", false},
		{"an AWS profile", "awsProfile", "corp-rw", false},
		{"credentials", "credentials", []any{"PGPASSWORD"}, true},
	} {
		v := h.fresh()
		h.add(v, h.entry())
		if r := h.add(v, h.entry(c.key, c.value)); r.Status != "added" || len(h.list(v)) != 2 {
			t.Errorf("D4: %s is a different request and is queued: %s", c.label, r.Status)
		}
	}

	creds := h.fresh()
	h.add(creds, h.entry("profile", "p", "credentials", []any{"A", "B"}))
	if r := h.add(creds, h.entry("profile", "p", "credentials", []any{"B", "A"})); r.Status != "duplicate" {
		t.Errorf("D5: the same credentials in another order are the same request: %s", r.Status)
	}
	if r := h.add(creds, h.entry("profile", "p", "credentials", []any{"A"})); r.Status != "added" {
		t.Errorf("D6: a subset of the credentials is a different request: %s", r.Status)
	}

	decided := h.fresh()
	one := h.add(decided, h.entry())
	if _, err := decided.Remove(idOf(one.Entry)); err != nil {
		t.Fatal(err)
	}
	if r := h.add(decided, h.entry()); r.Status != "added" {
		t.Errorf("D7: once the first item is decided the same argv queues again: %s", r.Status)
	}

	writes := h.fresh()
	h.add(writes, h.write(1))
	if r := h.add(writes, h.write(2)); r.Status != "added" || len(h.list(writes)) != 2 {
		t.Errorf("D8: two writes to the same path are not deduplicated: %s", r.Status)
	}
}

func TestCaseQueueExpiry(t *testing.T) {
	h := newCaseQueue(t)
	s := h.fresh()
	kept := h.entry("queuedAt", iso(caseNow))
	h.add(s, kept)
	changes := 0
	s.OnChange(func() { changes++ })
	h.now = caseNow + 24*caseHour - 1
	if len(h.list(s)) != 1 || len(h.expired) != 0 {
		t.Errorf("E1: an item one millisecond short of the TTL is still listed and not expired: %d expired", len(h.expired))
	}
	h.now = caseNow + 24*caseHour
	got, err := s.Get(idOf(kept))
	if err != nil || got != nil {
		t.Errorf("E2: at the TTL get does not return the item, so an approve cannot run it: %v %v", got, err)
	}
	if len(h.expired) != 1 || idOf(h.expired[0]) != idOf(kept) {
		t.Fatalf("E3: it is reported once to the expiry hook: %d", len(h.expired))
	}
	if changes != 1 {
		t.Errorf("E4: listeners are told so the card list refreshes: %d", changes)
	}
	if n := len(h.list(s)); n != 0 {
		t.Errorf("E5: the item has dropped off the list: %d", n)
	}
	if len(h.list(s)) != 0 || len(h.expired) != 1 {
		t.Errorf("E6: a second look does not report it again: %d", len(h.expired))
	}
	if raw, err := os.ReadFile(h.file); err != nil || string(raw) != "" {
		t.Errorf("E7: the removal is on disk: %q %v", raw, err)
	}

	h.now = caseNow
	mixed := h.fresh()
	old := h.entry("queuedAt", iso(caseNow-25*caseHour))
	recent := h.entry("args", []any{"other"}, "queuedAt", iso(caseNow-caseHour))
	before := len(h.expired)
	h.seed(old, recent)
	if list := h.list(mixed); len(list) != 1 || idOf(list[0]) != idOf(recent) || len(h.expired) != before+1 || idOf(h.expired[before]) != idOf(old) {
		t.Errorf("E8: only the old item expires; the recent one stays: %d listed, %d expired", len(list), len(h.expired)-before)
	}

	bad := h.fresh()
	garbled := h.entry("queuedAt", "not a date")
	h.seed(garbled)
	if len(h.list(bad)) != 0 || idOf(h.expired[len(h.expired)-1]) != idOf(garbled) {
		t.Errorf("E9: an item whose time cannot be read is expired, not kept forever: %v", idOf(h.expired[len(h.expired)-1]))
	}

	sweep := h.fresh()
	h.add(sweep, h.entry())
	h.now = caseNow + 24*caseHour
	swept, err := sweep.Prune()
	if err != nil || len(swept) != 1 || len(h.list(sweep)) != 0 {
		t.Errorf("E10: prune alone, with nobody listing, removes and reports it: %d %v", len(swept), err)
	}

	h.now = caseNow
	reopened := h.fresh()
	h.add(reopened, h.entry("id", 5000.0))
	h.now = caseNow + 30*caseHour
	if n := len(h.list(h.open(h.file))); n != 0 {
		t.Errorf("E11: an item that aged out while the broker was down is expired on the next look: %d", n)
	}
}

func TestCaseQueueCap(t *testing.T) {
	h := newCaseQueue(t)
	s := h.fresh()
	for i := 0; i < 25; i++ {
		h.add(s, h.entry("args", []any{"q" + jscompat.FormatNumber(float64(i))}))
	}
	if n := len(h.list(s)); n != 25 {
		t.Fatalf("C1: the queue holds exactly QUEUE_MAX_PENDING items: %d", n)
	}
	if r := h.add(s, h.entry("args", []any{"one-too-many"})); r.Status != "full" || len(h.list(s)) != 25 {
		t.Errorf("C2: one more distinct item is refused as full: %s", r.Status)
	}
	if r := h.add(s, h.entry("args", []any{"q3"})); r.Status != "duplicate" {
		t.Errorf("C3: a duplicate of a pending item is still answered at the cap: %s", r.Status)
	}
	if r := h.add(s, h.write(9)); r.Status != "full" {
		t.Errorf("C4: a write is refused at the cap too: %s", r.Status)
	}
	h.now = caseNow + 24*caseHour
	if r := h.add(s, h.entry("args", []any{"fresh"}, "queuedAt", iso(h.now))); r.Status != "added" || len(h.list(s)) != 1 {
		t.Errorf("C5: expiry frees the room: %s", r.Status)
	}
}
