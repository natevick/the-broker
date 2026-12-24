package platform

import (
	"reflect"
	"testing"
)

func TestParsePSArgs(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"plain", "claude --session-id abc\n", []string{"claude", "--session-id", "abc"}},
		{"no trailing newline", "claude -p", []string{"claude", "-p"}},
		{"empty arguments are dropped like cmdline NUL runs", "claude --session-id  abc\n", []string{"claude", "--session-id", "abc"}},
		{"escapes stay escaped", "x tab\\011here nl\\012line ctl^Ax\n", []string{"x", "tab\\011here", "nl\\012line", "ctl^Ax"}},
		{"only one newline is stripped", "x\n\n", []string{"x\n"}},
		{"empty", "\n", []string{}},
	}
	for _, c := range cases {
		if got := ParsePSArgs(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestParsePSArgsCannotKeepAnArgumentWithSpacesTogether(t *testing.T) {
	trueArgv := []string{"claude", "--prompt", "hello --session-id VICTIM", "--session-id", "real-1"}
	joined := "claude --prompt hello --session-id VICTIM --session-id real-1\n"
	got := ParsePSArgs(joined)
	if reflect.DeepEqual(got, trueArgv) {
		t.Fatal("ps text cannot carry argument boundaries, so the split must differ from the true argv")
	}
	if first := firstFlagValue(got, "--session-id"); first != "VICTIM" {
		t.Errorf("the split sees %q first", first)
	}
	if first := firstFlagValue(trueArgv, "--session-id"); first != "real-1" {
		t.Errorf("the true argv gives %q first", first)
	}
}

func firstFlagValue(argv []string, flag string) string {
	for i, arg := range argv {
		if arg == flag && i+1 < len(argv) {
			return argv[i+1]
		}
	}
	return ""
}
