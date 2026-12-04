package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func (tf *termFixture) history(query string, opts ...reqOpt) (int, string) {
	tf.t.Helper()
	rec := tf.get("/api/terminal/history?"+query, append([]reqOpt{withCookie(tf.cookie)}, opts...)...)
	return rec.Code, rec.Body.String()
}

func (tf *termFixture) reads() [][]string {
	var out [][]string
	for _, argv := range tf.argvs() {
		if slices.Contains(argv, "read") {
			out = append(out, argv)
		}
	}
	return out
}

func TestHistoryReadsRecentUnwrappedWithFixedArgvAndKeepsColors(t *testing.T) {
	tf := newTermFixture(t)
	code, body := tf.history("machine=&pane=w1:p1")
	if code != http.StatusOK || body != fakeHistory {
		t.Fatalf("%d %q", code, body)
	}
	if code, _ := tf.history("machine=agent&pane=w1:p1&lines=300"); code != http.StatusOK {
		t.Fatal(code)
	}
	want := [][]string{
		{"pane", "read", "w1:p1", "--source", "recent-unwrapped", "--lines", "2000", "--format", "ansi"},
		{"--machine", "agent", "pane", "read", "w1:p1", "--source", "recent-unwrapped", "--lines", "300", "--format", "ansi"},
	}
	if got := tf.reads(); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("argv\n got %q\nwant %q", got, want)
	}
}

func TestHistoryIsViewLevelAndNeedsAnUnlockedSession(t *testing.T) {
	tf := newTermFixture(t)
	if tf.sessionOf(tf.cookie).InputGranted {
		t.Fatal("the fixture session already has input")
	}
	if code, _ := tf.history("machine=&pane=w1:p1"); code != http.StatusOK {
		t.Fatalf("view level: %d", code)
	}
	if rec := tf.get("/api/terminal/history?machine=&pane=w1:p1"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("locked: %d", rec.Code)
	}
}

func TestHistoryRefusesWhatTheTicketRefusesBeforeRunningHerdr(t *testing.T) {
	tf := newTermFixture(t)
	for name, query := range map[string]string{
		"unknown machine": "machine=nope&pane=w1:p1",
		"empty pane":      "machine=&pane=",
		"flag-like pane":  "machine=&pane=--help",
		"space in pane":   "machine=&pane=w1%20p1",
		"shell in pane":   "machine=&pane=w1:p1;id",
		"long pane":       "machine=&pane=" + strings.Repeat("a", 65),
	} {
		if code, _ := tf.history(query); code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, code)
		}
	}
	if code, _ := tf.history("machine=&pane=w9:p9"); code != http.StatusNotFound {
		t.Errorf("unknown pane: %d", code)
	}
	if code, _ := tf.history("machine=agent&pane=w1:p2"); code != http.StatusNotFound {
		t.Errorf("pane on another machine: %d", code)
	}
	if got := tf.reads(); len(got) != 0 {
		t.Fatalf("herdr read ran: %q", got)
	}
}

func TestHistoryLinesAreClampedAndDefaulted(t *testing.T) {
	for raw, want := range map[string]int{"": 2000, "abc": 2000, "-5": 100, "0": 100, "99": 100, "100": 100, "2500": 2500, "5000": 5000, "5001": 5000, "99999999999999999999": 2000} {
		if got := historyLines(raw); got != want {
			t.Errorf("lines=%q: %d, want %d", raw, got, want)
		}
	}
}

func TestStripEscapesRemovesStringSequencesAndKeepsColorsAndCursorMoves(t *testing.T) {
	cases := map[string][2]string{
		"osc52 bel":         {"a\x1b]52;c;SGVsbG8=\x07b", "ab"},
		"osc52 st":          {"a\x1b]52;c;SGVsbG8=\x1b\\b", "ab"},
		"osc8 link":         {"a\x1b]8;;https://evil.example\x1b\\click\x1b]8;;\x1b\\b", "aclickb"},
		"dcs":               {"a\x1bP$qm\x1b\\b", "ab"},
		"apc":               {"a\x1b_Gi=1;payload\x1b\\b", "ab"},
		"pm":                {"a\x1b^private\x1b\\b", "ab"},
		"sos":               {"a\x1bXstring\x1b\\b", "ab"},
		"unterminated osc":  {"a\x1b]52;c;AAAA\nb", "a\nb"},
		"c1 osc":            {"a\u009d52;c;AAAA\u009cb", "a52;c;AAAAb"},
		"csi query":         {"a\x1b[c\x1b[6n\x1b[?1049h\x1b[>0q\x1b[8;5;5tb", "ab"},
		"charset and reset": {"a\x1b(B\x1bc\x1b7b", "ab"},
		"bell and nul":      {"a\x00\x07\x0e\x0f\x7fb", "ab"},
	}
	for name, c := range cases {
		if got := string(stripEscapes([]byte(c[0]))); got != c[1] {
			t.Errorf("%s: %q, want %q", name, got, c[1])
		}
	}
	keep := "\x1b[0m\x1b[1;31mbold\x1b[38;2;1;2;3m\x1b[48;5;12m\x1b[38:2::1:2:3m\x1b[2A\x1b[3B\x1b[4C\x1b[5D\x1b[H\x1b[2J\x1b[K\x1b[10;20Hx\r\n\ttext é世"
	if got := string(stripEscapes([]byte(keep))); got != keep {
		t.Fatalf("kept text changed\n got %q\nwant %q", got, keep)
	}
	if got := stripEscapes([]byte("ok\x1b")); string(got) != "ok" {
		t.Fatalf("trailing ESC: %q", got)
	}
	if got := stripEscapes([]byte("ok\x1b[31")); string(got) != "ok" {
		t.Fatalf("truncated CSI: %q", got)
	}
	if got := stripEscapes([]byte("a\xffb")); string(got) != "ab" {
		t.Fatalf("invalid utf-8: %q", got)
	}
}

func TestHistorySendsNoStringSequenceOverTheWire(t *testing.T) {
	tf := newTermFixture(t)
	tf.dir.write("pane-read.out", "\x1b]52;c;SGVsbG8=\x07\x1b]8;;http://x\x1b\\\x1bPq\x1b\\\x1b[32mgreen\x1b[0m\r\n")
	code, body := tf.history("machine=&pane=w1:p1")
	if code != http.StatusOK || body != "\x1b[32mgreen\x1b[0m\r\n" {
		t.Fatalf("%d %q", code, body)
	}
}

func TestHistoryKeepsTheTailWhenTheOutputIsOverTheCap(t *testing.T) {
	tf := newTermFixture(t)
	var all strings.Builder
	for i := 0; all.Len() < historyMaxBytes+(1<<20); i++ {
		fmt.Fprintf(&all, "line %07d %s\r\n", i, strings.Repeat("x", 80))
	}
	if err := os.WriteFile(filepath.Join(tf.dir.dir, "pane-read.out"), []byte(all.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	code, body := tf.history("machine=&pane=w1:p1&lines=5000")
	if code != http.StatusOK {
		t.Fatal(code)
	}
	if len(body) > historyMaxBytes || len(body) < historyMaxBytes-200 {
		t.Fatalf("%d bytes, cap %d", len(body), historyMaxBytes)
	}
	if !strings.HasPrefix(body, "line ") || !strings.HasSuffix(body, all.String()[len(all.String())-100:]) {
		t.Fatalf("the cut is not on a line boundary at the head, or the tail was lost: %q ... %q", body[:30], body[len(body)-30:])
	}
}

func TestHistoryUnderTheCapIsNotTrimmed(t *testing.T) {
	var buf tailBuffer
	buf.max = 10
	_, _ = buf.Write([]byte("0123456789"))
	if string(buf.bytes()) != "0123456789" || buf.truncated {
		t.Fatalf("%q %v", buf.bytes(), buf.truncated)
	}
	_, _ = buf.Write([]byte("\nabc"))
	if got := string(buf.bytes()); got != "abc" {
		t.Fatalf("%q", got)
	}
}

func TestHistoryIsRateLimitedPerCredentialAfterValidation(t *testing.T) {
	tf := newTermFixture(t)
	for i := 0; i < historyLimit; i++ {
		if code, _ := tf.history("machine=&pane=w1:p1"); code != http.StatusOK {
			t.Fatalf("request %d: %d", i, code)
		}
	}
	before := len(tf.reads())
	if code, _ := tf.history("machine=&pane=w1:p1"); code != http.StatusTooManyRequests {
		t.Fatalf("over the limit: %d", code)
	}
	if code, _ := tf.history("machine=&pane=w9:p9"); code != http.StatusNotFound {
		t.Fatalf("invalid requests answer before counting: %d", code)
	}
	if len(tf.reads()) != before {
		t.Fatal("herdr ran over the limit")
	}
	tf.clock.Advance(historySpan + time.Minute)
	tf.cookie = tf.reunlock()
	if code, _ := tf.history("machine=&pane=w1:p1"); code != http.StatusOK {
		t.Fatalf("after the window: %d", code)
	}
}

func TestHistoryWritesATerminalHistoryAuditLine(t *testing.T) {
	tf := newTermFixture(t)
	if code, _ := tf.history("machine=agent&pane=w1:p1&lines=250"); code != http.StatusOK {
		t.Fatal(code)
	}
	lines := tf.auditLines()
	last := lines[len(lines)-1]
	if last["event"] != "terminal.history" || last["machine"] != "agent" || last["pane"] != "w1:p1" || last["lines"] != float64(250) || last["bytes"] != float64(len(fakeHistory)) || last["credential"] != tf.cred {
		t.Fatalf("audit %v", last)
	}
}

func TestHistoryHidesHerdrFailureDetail(t *testing.T) {
	tf := newTermFixture(t)
	tf.dir.setEnv(tf.herdr, "BW_FAKE_FAIL=agent")
	code, body := tf.history("machine=agent&pane=w1:p1")
	if code != http.StatusBadGateway || strings.Contains(body, "secret") {
		t.Fatalf("%d %q", code, body)
	}
	for _, line := range tf.auditLines() {
		if line["event"] == "terminal.history" {
			t.Fatalf("a failed read was audited as served: %v", line)
		}
	}
}
