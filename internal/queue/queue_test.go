package queue

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"broker/internal/jscompat"
)

const hour = 60 * 60 * 1000

var t0 = int64(1_797_768_000_000)

type fixture struct {
	t       *testing.T
	file    string
	now     int64
	expired []*jscompat.Object
}

func newFixture(t *testing.T) *fixture {
	return &fixture{t: t, file: filepath.Join(t.TempDir(), "state", "queue.jsonl"), now: t0}
}

func (f *fixture) open() *Store {
	s := New(f.file, Hooks{TTLMs: hour, OnExpired: func(e *jscompat.Object) { f.expired = append(f.expired, e) }})
	s.Clock = func() int64 { return f.now }
	s.Log = &bytes.Buffer{}
	return s
}

func iso(ms int64) string {
	text, _ := jscompat.ISOString(float64(ms))
	return text
}

func command(id int64, queuedAt int64) *jscompat.Object {
	return CommandEntry(id, "git", []any{"push", float64(id)}, Unset(), Unset(), Unset(), Unset(), "git push", "why", iso(queuedAt))
}

func Unset() any { return jscompat.Undefined{} }

func ids(t *testing.T, s *Store) []float64 {
	t.Helper()
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	out := []float64{}
	for _, e := range list {
		id, _ := e.Get("id")
		out = append(out, id.(float64))
	}
	return out
}

func TestEntriesKeepTheirOrderAcrossARestart(t *testing.T) {
	f := newFixture(t)
	s := f.open()
	for _, id := range []int64{5, 3, 9, 1} {
		if r, err := s.Add(command(id, f.now-1000)); err != nil || r.Status != "added" {
			t.Fatalf("add %d: %+v %v", id, r, err)
		}
	}
	restarted := f.open()
	got := ids(t, restarted)
	want := []float64{5, 3, 9, 1}
	if len(got) != 4 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] || got[3] != want[3] {
		t.Fatalf("order after restart: %v", got)
	}
}

func TestTheFileIsOneJSONLinePerEntryInKeyOrderWithMode0600(t *testing.T) {
	f := newFixture(t)
	s := f.open()
	if _, err := s.Add(command(1, t0-1000)); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(f.file)
	want := `{"id":1,"command":"git","args":["push",1],"fullCommand":"git push","reason":"why","queuedAt":"` + iso(t0-1000) + `"}` + "\n"
	if string(raw) != want {
		t.Fatalf("file %q", raw)
	}
	if info, _ := os.Stat(f.file); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode().Perm())
	}
}

func TestAnEntryExpiresAtTheTTLAndTheHookNamesItOnce(t *testing.T) {
	f := newFixture(t)
	s := f.open()
	s.Add(command(1, t0))
	f.now = t0 + hour - 1
	if got := ids(t, s); len(got) != 1 {
		t.Fatalf("an entry younger than the TTL is still pending: %v", got)
	}
	f.now = t0 + hour
	if got := ids(t, s); len(got) != 0 {
		t.Fatalf("expired entry listed: %v", got)
	}
	if len(f.expired) != 1 {
		t.Fatalf("hook ran %d times", len(f.expired))
	}
	if _, err := s.Prune(); err != nil || len(f.expired) != 1 {
		t.Fatalf("a second prune must not repeat the hook: %d %v", len(f.expired), err)
	}
}

func TestAnIdenticalEntryIsADuplicateAndTheQueueIsCapped(t *testing.T) {
	f := newFixture(t)
	s := f.open()
	s.Add(command(1, t0))
	dup, _ := s.Add(CommandEntry(2, "git", []any{"push", float64(1)}, Unset(), Unset(), Unset(), Unset(), "git push", "other reason", iso(t0)))
	if dup.Status != "duplicate" {
		t.Fatalf("status %s", dup.Status)
	}
	if id, _ := dup.Entry.Get("id"); id != float64(1) {
		t.Fatalf("duplicate must name the first entry: %v", id)
	}
	for i := int64(3); len(ids(t, s)) < MaxPending; i++ {
		e := CommandEntry(i, "git", []any{"push", i}, Unset(), Unset(), Unset(), Unset(), "git push", "why", iso(t0))
		if r, _ := s.Add(e); r.Status != "added" {
			t.Fatalf("add %d: %s", i, r.Status)
		}
	}
	if r, _ := s.Add(CommandEntry(99, "git", []any{"other"}, Unset(), Unset(), Unset(), Unset(), "git other", "", iso(t0))); r.Status != "full" {
		t.Fatalf("status %s", r.Status)
	}
}

func TestCredentialOrderDoesNotMakeADifferentDuplicateKey(t *testing.T) {
	a := CommandEntry(1, "git", []any{}, Unset(), Unset(), []any{"B", "A"}, Unset(), "git", Unset(), iso(t0))
	b := CommandEntry(2, "git", []any{}, Unset(), Unset(), []any{"A", "B"}, Unset(), "git", Unset(), iso(t0))
	ka, _ := DuplicateKey(a)
	kb, _ := DuplicateKey(b)
	if ka != kb {
		t.Fatalf("%q != %q", ka, kb)
	}
}

func TestAnUnreadableFileIsAnEmptyQueueNotACrash(t *testing.T) {
	f := newFixture(t)
	os.MkdirAll(filepath.Dir(f.file), 0o700)
	os.WriteFile(f.file, []byte("{bad\n"+`{"id":1}`+"\n"), 0o600)
	if got := ids(t, f.open()); len(got) != 0 {
		t.Fatalf("a bad line makes the whole file read as empty: %v", got)
	}
}

func TestRemoveDropsOnlyThatEntryAndGetFindsIt(t *testing.T) {
	f := newFixture(t)
	s := f.open()
	s.Add(command(1, t0))
	s.Add(CommandEntry(2, "git", []any{"x"}, Unset(), Unset(), Unset(), Unset(), "git x", Unset(), iso(t0)))
	if e, _ := s.Get(2); e == nil {
		t.Fatal("get 2")
	}
	if ok, _ := s.Remove(1); !ok {
		t.Fatal("remove 1")
	}
	if ok, _ := s.Remove(1); ok {
		t.Fatal("removing twice")
	}
	if got := ids(t, s); len(got) != 1 || got[0] != 2 {
		t.Fatalf("left %v", got)
	}
	raw, _ := os.ReadFile(f.file)
	if strings.Count(string(raw), "\n") != 1 {
		t.Fatalf("file %q", raw)
	}
}

func TestChangeListenersRunAfterTheStoreLockIsReleased(t *testing.T) {
	f := newFixture(t)
	s := f.open()
	seen := 0
	s.OnChange(func() { ids(t, s); seen++ })
	s.Add(command(1, t0))
	s.Remove(1)
	if seen != 2 {
		t.Fatalf("listener ran %d times", seen)
	}
}

func TestAGcpProfileMakesADifferentDuplicateKeyAndAPlainEntryKeepsItsOldKey(t *testing.T) {
	plain := CommandEntry(1, "gcloud", []any{"config", "list"}, Unset(), Unset(), []any{}, Unset(), "gcloud config list", Unset(), iso(t0))
	ro := CommandEntry(2, "gcloud", []any{"config", "list"}, Unset(), Unset(), []any{}, Unset(), "gcloud config list", Unset(), iso(t0))
	ro.Set("gcpProfile", "prod-ro")
	rw := CommandEntry(3, "gcloud", []any{"config", "list"}, Unset(), Unset(), []any{}, Unset(), "gcloud config list", Unset(), iso(t0))
	rw.Set("gcpProfile", "prod-rw")
	again := CommandEntry(4, "gcloud", []any{"config", "list"}, Unset(), Unset(), []any{}, Unset(), "gcloud config list", Unset(), iso(t0))
	again.Set("gcpProfile", "prod-ro")
	keys := map[string]string{}
	for name, e := range map[string]*jscompat.Object{"plain": plain, "ro": ro, "rw": rw, "again": again} {
		key, _ := DuplicateKey(e)
		keys[name] = key
	}
	if keys["plain"] == keys["ro"] || keys["ro"] == keys["rw"] || keys["ro"] != keys["again"] {
		t.Errorf("%v", keys)
	}
	if !strings.HasSuffix(keys["plain"], `,[]]`) || strings.Contains(keys["plain"], "prod") {
		t.Errorf("a plain entry's key is unchanged: %s", keys["plain"])
	}
}
