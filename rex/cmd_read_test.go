package main

import (
	"os"
	"strings"
	"testing"
)

func TestLastLinesKeepsTheTailAndDropsTrailingBlankLines(t *testing.T) {
	raw := "one\r\ntwo\r\n\x1b[0m\x1b[31mthree\x1b[0m\r\n\r\n\x1b[0m   \r\n"
	if got := lastLines(raw, 2, true); got != "two\r\n\x1b[0m\x1b[31mthree\x1b[0m\r\n" {
		t.Fatalf("ansi tail %q", got)
	}
	if got := lastLines(raw, 10, false); got != "one\ntwo\n\x1b[0m\x1b[31mthree\x1b[0m\n" {
		t.Fatalf("text %q", got)
	}
	if got := lastLines("\r\n\r\n", 5, true); got != "" {
		t.Fatalf("blank %q", got)
	}
}

func TestLastLinesMatchesTheHerdrGoldenFraming(t *testing.T) {
	golden, err := os.ReadFile("testdata/herdr/pane-read.ansi")
	if err != nil {
		t.Fatal(err)
	}
	got := lastLines(string(golden), 50, true)
	if !strings.HasSuffix(string(golden), "\r\n") || !strings.HasSuffix(got, "\r\n") || strings.Contains(strings.ReplaceAll(got, "\r\n", ""), "\n") {
		t.Fatalf("framing differs from herdr: %q", got)
	}
}

func readPane(t *testing.T, pane string, lines string) string {
	t.Helper()
	out, errOut, code := runCLI(t, "pane", "read", pane, "--source", "recent-unwrapped", "--lines", lines, "--format", "ansi")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	return out
}

func TestPaneReadReturnsUnwrappedColouredLines(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	b := s.newBlock(t, "read", "")
	c, ctx := s.client(t)
	typeInto(t, c, ctx, b, `printf '\033[31mred line\033[0m\n\033[38;2;1;2;3mtruecolor\033[0m\nwide %0200d\n' 7`+"\r")
	waitScreen(t, c, ctx, b, "wide 000000")
	out := readPane(t, b.Block, "50")
	for _, want := range []string{"\x1b[38;5;1mred line\x1b[0m", "\x1b[38;2;1;2;3mtruecolor", "wide " + strings.Repeat("0", 199) + "7\r\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}
	if strings.Contains(strings.ReplaceAll(out, "\r\n", ""), "\n") || strings.Contains(out, "\x1b[H") {
		t.Errorf("output is not line-oriented: %q", out)
	}
	wrapped, _, _ := runCLI(t, "pane", "read", b.Block, "--source", "recent", "--lines", "50", "--format", "ansi")
	if strings.Contains(wrapped, "wide "+strings.Repeat("0", 199)+"7") {
		t.Error("recent (wrapped) must keep the terminal's own wrapping")
	}
}

func TestPaneReadHonoursLineLimit(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	b := s.newBlock(t, "read-n", "")
	c, ctx := s.client(t)
	typeInto(t, c, ctx, b, `i=0; while [ $i -lt 60 ]; do echo "row $i"; i=$((i+1)); done`+"\r")
	waitScreen(t, c, ctx, b, "row 59")
	out := readPane(t, b.Block, "5")
	lines := strings.Split(strings.TrimSuffix(out, "\r\n"), "\r\n")
	if len(lines) != 5 {
		t.Fatalf("got %d lines: %q", len(lines), out)
	}
	if !strings.Contains(out, "row 59") {
		t.Fatalf("tail missing: %q", out)
	}
}

func TestPaneReadTailsAnOversizedResult(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	oldTail, oldFirst := readTailBytes, readFirstBytes
	readTailBytes, readFirstBytes = 600, 100
	t.Cleanup(func() { readTailBytes, readFirstBytes = oldTail, oldFirst })
	b := s.newBlock(t, "read-big", "")
	c, ctx := s.client(t)
	typeInto(t, c, ctx, b, `i=0; while [ $i -lt 80 ]; do echo "row-$i-é"; i=$((i+1)); done`+"\r")
	waitScreen(t, c, ctx, b, "row-79")
	out := readPane(t, b.Block, "1000")
	if !strings.Contains(out, "row-79-é\r\n") || !strings.Contains(out, "row-78-é\r\n") {
		t.Fatalf("tail end wrong: %q", out)
	}
	first := strings.SplitN(out, "\r\n", 2)[0]
	if !strings.HasPrefix(first, "row-") && !strings.HasPrefix(first, "\x1b") && !strings.HasPrefix(first, "$") {
		t.Fatalf("first line is a fragment: %q", first)
	}
	if len(out) > 700 {
		t.Fatalf("tail not limited: %d bytes", len(out))
	}
}

func TestPaneReadRejectsUnsupportedOptions(t *testing.T) {
	for _, args := range [][]string{
		{"pane", "read", "block:x", "--source", "detection"},
		{"pane", "read", "block:x", "--lines", "0"},
		{"pane", "read", "block:x", "--format", "html"},
		{"pane", "read", "block:x", "--raw"},
		{"pane", "read"},
	} {
		if _, _, code := runCLI(t, args...); code != exitUsage {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}
