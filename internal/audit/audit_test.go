package audit

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"broker/internal/jscompat"
)

func logLine(t *testing.T, ctx context.Context, entry *Entry) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "sub", "audit.jsonl")
	l := NewLogger(file, &bytes.Buffer{})
	l.Log(ctx, entry)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(raw), "\n") {
		t.Fatalf("a line ends in a newline: %q", raw)
	}
	return strings.TrimSuffix(string(raw), "\n")
}

func head() *Entry {
	return Head("2026-12-20T10:00:00.000Z", 7, "git status", "why", "personal", "allow", "ok", "normal")
}

func TestEntryKeyOrderIsTheCallSitesLiteralOrder(t *testing.T) {
	got := logLine(t, nil, head())
	want := `{"timestamp":"2026-12-20T10:00:00.000Z","requestId":7,"action":"git status","reason":"why","profile":"personal","decision":"allow","decisionReason":"ok","mode":"normal"}`
	if got != want {
		t.Fatalf("got %s", got)
	}
}

func TestUnsetFieldsAreOmittedAndLaterSpreadsWin(t *testing.T) {
	e := Head("t", 1, "a", Unset, Unset, "allow", "r", "normal")
	e.Set("awsProfile", "rw").Spread(NewEntry().Set("awsProfile", "ro").Set("argv", []string{"a b"}))
	got := logLine(t, nil, e)
	want := `{"timestamp":"t","requestId":1,"action":"a","decision":"allow","decisionReason":"r","mode":"normal","awsProfile":"ro","argv":["a b"]}`
	if got != want {
		t.Fatalf("got %s", got)
	}
}

func TestDelC1LineSeparatorsAndFormatCharactersAreEscapedAsUnits(t *testing.T) {
	e := Plain("t", 0, "a\u007fb\u0085c\u2028d\u2029e\u200bf\U000e0001g\U0001f600", "allow", "x", "normal")
	got := logLine(t, nil, e)
	for _, raw := range []string{"\u007f", "\u0085", "\u2028", "\u2029", "\u200b", "\U000e0001"} {
		if strings.Contains(got, raw) {
			t.Fatalf("raw %U reached the file: %s", []rune(raw)[0], got)
		}
	}
	for _, want := range []string{`\u007f`, `\u0085`, `\u2028`, `\u2029`, `\u200b`, `\udb40\udc01`, "\U0001f600"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %s", want, got)
		}
	}
}

func TestALoneSurrogateIsEscapedNotReplaced(t *testing.T) {
	lone := jscompat.FromUnits([]uint16{'x', 0xd800})
	got := logLine(t, nil, Plain("t", 0, lone, "allow", "x", "normal"))
	if !strings.Contains(got, `x\ud800`) {
		t.Fatalf("got %s", got)
	}
}

func TestANonStringReasonIsDroppedAndAStringReasonKept(t *testing.T) {
	for _, reason := range []any{5.0, nil, true, jscompat.NewObject(), []any{"x"}} {
		got := logLine(t, nil, Head("t", 1, "a", reason, Unset, "allow", "r", "normal"))
		if strings.Contains(got, `"reason"`) {
			t.Fatalf("reason %v was kept: %s", reason, got)
		}
	}
	if got := logLine(t, nil, Head("t", 1, "a", "", Unset, "allow", "r", "normal")); !strings.Contains(got, `"reason":""`) {
		t.Fatalf("an empty string reason stays: %s", got)
	}
}

func strp(s string) *string { return &s }

func TestTheAmbientSessionIsTheLastKeyInTheOrderTheHolderIsAssigned(t *testing.T) {
	ctx := WithSession(context.Background(), &Session{Status: "verified", ID: strp("abc"), Claims: strp("c"), HerdrPane: strp("p")})
	got := logLine(t, ctx, head())
	if !strings.HasSuffix(got, `"session":{"status":"verified","id":"abc","claims":"c","herdrPane":"p"}}`) {
		t.Fatalf("got %s", got)
	}
}

func TestGrantAndModeLinesDoNotCarryTheRequestsSession(t *testing.T) {
	ctx := WithSession(context.Background(), &Session{Status: "verified"})
	for _, decision := range []string{"grant-create", "grant-use", "mode"} {
		got := logLine(t, ctx, Plain("t", 0, "x", decision, "r", "normal"))
		if strings.Contains(got, `"session"`) {
			t.Fatalf("%s carried a session: %s", decision, got)
		}
	}
	if got := logLine(t, ctx, Plain("t", 0, "x", "queued", "r", "normal")); !strings.Contains(got, `"session":{"status":"verified"}`) {
		t.Fatalf("an ordinary line carries it: %s", got)
	}
}

func TestACommandResultClampsDurationAndCapsOutputAtOneThousandUnits(t *testing.T) {
	long := strings.Repeat("a", 999) + "\U0001f600tail"
	r := CommandResult(2.0, &long, nil, 1000, 2500.9)
	text, _ := jscompat.Marshal(r)
	want := `{"exitCode":2,"durationMs":1500,"stdout":"` + strings.Repeat("a", 999) + `\ud83d"}`
	if text != want {
		t.Fatalf("got %s", text)
	}
	if backwards := CommandResult(0.0, nil, nil, 5000, 1000); backwards != nil {
		if d, _ := backwards.Get("durationMs"); d != 0.0 {
			t.Fatalf("a clock that runs backwards records %v", d)
		}
	}
}

func TestArgvIsRecordedOnlyWhenATokenIsEmptyOrHasWhitespace(t *testing.T) {
	if _, has := ArgvAudit([]string{"git", "status"}).Get("argv"); has {
		t.Fatal("plain argv must not be recorded")
	}
	for _, argv := range [][]string{{"echo", ""}, {"echo", "a b"}, {"a\tb"}, {"\u00a0"}, {"\u2028"}} {
		if _, has := ArgvAudit(argv).Get("argv"); !has {
			t.Fatalf("%q must be recorded", argv)
		}
	}
}

func TestFollowersSeeTheExactLineAfterTheWriteAndAFailedWriteIsNotDelivered(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "audit.jsonl")
	var stderr bytes.Buffer
	l := NewLogger(file, &stderr)
	var seen []string
	stop := l.Follow(func(line string) { seen = append(seen, line) })
	l.Log(nil, head())
	raw, _ := os.ReadFile(file)
	if len(seen) != 1 || seen[0]+"\n" != string(raw) {
		t.Fatalf("follower got %q, file has %q", seen, raw)
	}
	stop()
	l.Log(nil, head())
	if len(seen) != 1 {
		t.Fatal("a stopped follower must not be called")
	}
	os.Remove(file)
	os.Mkdir(file, 0o700)
	l.Follow(func(line string) { seen = append(seen, line) })
	l.Log(nil, head())
	if len(seen) != 1 || !strings.Contains(stderr.String(), "[audit] write failed:") {
		t.Fatalf("a failed write must be reported and not delivered: %q %q", seen, stderr.String())
	}
}

func TestAListenerThatPanicsDoesNotStopTheNext(t *testing.T) {
	l := NewLogger(filepath.Join(t.TempDir(), "a.jsonl"), &bytes.Buffer{})
	got := 0
	l.Follow(func(string) { panic("boom") })
	l.Follow(func(string) { got++ })
	l.Log(nil, head())
	if got != 1 {
		t.Fatalf("second follower ran %d times", got)
	}
}

func TestTailReturnsTheLastCompleteLinesAndDropsAPartialFirstLine(t *testing.T) {
	file := filepath.Join(t.TempDir(), "audit.jsonl")
	l := NewLogger(file, &bytes.Buffer{})
	for i := 0; i < 5; i++ {
		l.Log(nil, Plain("t", int64(i), "a", "allow", "r", "normal"))
	}
	if got := l.Tail(2); len(got) != 2 || !strings.Contains(got[1], `"requestId":4`) {
		t.Fatalf("tail: %q", got)
	}
	if got := l.Tail(0); len(got) != 0 {
		t.Fatalf("tail(0): %q", got)
	}
	big := strings.Repeat("x", 300*1024)
	f, _ := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"big":"` + big + `"}` + "\n")
	f.Close()
	if got := l.Tail(10); len(got) != 0 {
		t.Fatalf("a line longer than the read window is dropped whole: %d lines", len(got))
	}
}

func TestTheFileIsCreatedWithItsDirectoryAndAppendedTo(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a", "b", "audit.jsonl")
	l := NewLogger(file, &bytes.Buffer{})
	l.Log(nil, head())
	l.Log(nil, head())
	raw, err := os.ReadFile(file)
	if err != nil || strings.Count(string(raw), "\n") != 2 {
		t.Fatalf("file: %q %v", raw, err)
	}
}
