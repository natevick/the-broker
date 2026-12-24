package alerts

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"broker/internal/jscompat"
)

func caseAlert(t *testing.T, s *Store, text, key string) *jscompat.Object {
	t.Helper()
	entry, ok, err := s.Add(text, peerOf("abcd1234"), key)
	if err != nil || !ok {
		t.Fatalf("add %q: %v %v", text, ok, err)
	}
	return entry
}

func valueOf(entry *jscompat.Object, key string) any {
	v, _ := entry.Get(key)
	return v
}

func TestCaseAlertIdsDiskAndCopies(t *testing.T) {
	f := newFixture(t)
	s := f.open()
	first := caseAlert(t, s, "first", "k1")
	if id, _ := valueOf(first, "id").(string); !regexp.MustCompile(`^[0-9a-f]{10}$`).MatchString(id) {
		t.Errorf("S1: an alert gets a generated id: %q", id)
	}
	second := caseAlert(t, s, "second", "k1")
	if valueOf(first, "id") == valueOf(second, "id") {
		t.Errorf("S3: two alerts get different ids: %v", valueOf(first, "id"))
	}
	caseAlert(t, s, strings.Repeat("y", TextMax+500), "k1")
	raw, err := os.ReadFile(f.file)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	stored, err := jscompat.Parse(lines[0])
	if err != nil || len(lines) != 3 || valueOf(stored.(*jscompat.Object), "text") != "first" {
		t.Errorf("S8: every entry is on disk: %d lines %v", len(lines), err)
	}
	s.List()[0].Set("read", true)
	if valueOf(s.List()[0], "read") != false {
		t.Error("S10: list returns copies, not the live entries")
	}

	restarted := f.open().List()
	if len(restarted) != 3 || valueOf(restarted[1], "id") != valueOf(second, "id") {
		t.Errorf("P1: a new store reads the entries back after a restart: %d", len(restarted))
	}
}

func TestCaseAlertChangeNotices(t *testing.T) {
	s := newFixture(t).open()
	first := caseAlert(t, s, "first", "k1")
	second := caseAlert(t, s, "second", "k1")
	if ok, err := s.Dismiss(valueOf(second, "id").(string)); !ok || err != nil {
		t.Fatalf("dismiss: %v %v", ok, err)
	}
	changes := 0
	s.OnChange(func() { changes++ })
	s.Dismiss(valueOf(second, "id").(string))
	if changes != 0 {
		t.Errorf("P5: dismissing an already-read alert changes nothing: %d", changes)
	}
	s.Dismiss(valueOf(first, "id").(string))
	if changes != 1 {
		t.Errorf("P6: a real dismiss fires onChange once: %d", changes)
	}
	caseAlert(t, s, "x", "k9")
	if changes != 2 {
		t.Errorf("P7: an add fires onChange once: %d", changes)
	}
}

func TestCaseAlertOldestAreDropped(t *testing.T) {
	f := newFixture(t)
	s := f.open()
	added := 0
	for added < 505 {
		for i := 0; i < 20 && added < 505; i++ {
			caseAlert(t, s, "t"+jscompat.FormatNumber(float64(added)), "bulk")
			added++
		}
		f.now += LimitWindowMs + 1
	}
	items := s.List()
	if len(items) != 500 || valueOf(items[0], "text") != "t5" || valueOf(items[len(items)-1], "text") != "t504" {
		t.Errorf("B2: the oldest were the ones dropped: %d items, %v first", len(items), valueOf(items[0], "text"))
	}
}

func TestCaseAlertMissingFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "never")
	s := New(filepath.Join(dir, "made.jsonl"))
	s.Log = &bytes.Buffer{}
	info, err := os.Stat(dir)
	if len(s.List()) != 0 || err != nil || !info.IsDir() {
		t.Errorf("D2: a missing file is an empty store, and its directory is created: %d %v", len(s.List()), err)
	}
}

func TestCaseAlertLargestFrameStaysUnderTheWebLimit(t *testing.T) {
	text := strings.Repeat("\x01", TextMax)
	worst := make([]any, Keep)
	for i := range worst {
		number := jscompat.FormatNumber(float64(i))
		entry := jscompat.NewObject()
		entry.Set("id", strings.Repeat("0", 10-len(number))+number)
		entry.Set("at", "2026-11-05T12:00:00.000Z")
		entry.Set("text", text)
		entry.Set("peer", peerOf("abcd1234"))
		entry.Set("read", false)
		worst[i] = entry
	}
	frame := jscompat.NewObject()
	frame.Set("type", "alerts")
	frame.Set("items", worst)
	frame.Set("deviceCodes", []any{})
	encoded, err := jscompat.Marshal(frame)
	if err != nil || Keep != 500 || TextMax != 4000 || len(encoded) >= 16*1024*1024*8/10 {
		t.Errorf("F1: the largest possible alerts frame stays well under broker-web's 16 MiB frame limit: %d bytes %v", len(encoded), err)
	}
}

func TestCaseDeviceCodeRemovedTwiceIsQuiet(t *testing.T) {
	d := NewDeviceCodes(DeviceCodeTTL)
	d.Log = &bytes.Buffer{}
	d.After = func(time.Duration, func()) func() { return func() {} }
	changes := 0
	d.OnChange(func() { changes++ })
	d.Add("dc1", "ops", DeviceCode{VerificationURL: "https://device.sso.us-east-1.amazonaws.com/", UserCode: "WXYZ-ABCD"})
	d.Remove("dc1")
	d.Remove("dc1")
	if len(d.List()) != 0 || changes != 2 {
		t.Errorf("C4: removing twice is quiet: %d changes", changes)
	}
}

func TestCaseDeviceCodeExpiresOnItsOwnTimer(t *testing.T) {
	d := NewDeviceCodes(1)
	d.Log = &bytes.Buffer{}
	changed := make(chan int, 4)
	d.OnChange(func() { changed <- len(d.List()) })
	d.Add("dc2", "ops", DeviceCode{VerificationURL: "https://device.sso.us-east-1.amazonaws.com/", UserCode: "AAAA-BBBB"})
	deadline := time.After(10 * time.Second)
	for {
		select {
		case held := <-changed:
			if held == 0 {
				return
			}
		case <-deadline:
			t.Fatalf("C5: an unfinished login's code expires by itself, with a change event: %d held", len(d.List()))
		}
	}
}
