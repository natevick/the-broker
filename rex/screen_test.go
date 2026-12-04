package main

import (
	"strings"
	"testing"
	"time"
)

func TestScreenBlockedReasonMatchesKnownDialogs(t *testing.T) {
	cases := map[string]bool{
		"Is this a project you created or one you trust?":   true,
		"  Enter to confirm · Esc to cancel":                true,
		"Select login method:":                              true,
		"IS THIS A PROJECT YOU CREATED OR ONE YOU TRUST?":   true,
		"❯ Try \"refactor <filepath>\"":                     false,
		"Overwrite the file? (y/n) was in the conversation": false,
		"": false,
	}
	for text, want := range cases {
		if got := screenBlockedReason(text) != ""; got != want {
			t.Errorf("%q: blocked=%v want %v", text, got, want)
		}
	}
}

func TestLastTextLinesKeepsTheTail(t *testing.T) {
	got := lastTextLines("a\r\nb\r\nc\r\nd", 2)
	if got != "c\nd" {
		t.Fatalf("got %q", got)
	}
}

func TestScreenTailReadsTheEndOfALargeScrollback(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	s.writeConfig(t, map[string]any{"shell": "/bin/sh"})
	b := s.newBlock(t, "screen-tail", "")
	c, ctx := s.client(t)
	typeInto(t, c, ctx, b, "seq 1 20000; echo TAIL-MARKER\r")
	waitFor(t, 15*time.Second, "output finished", func() bool {
		return strings.Contains(screenText(t, c, ctx, b), "TAIL-MARKER")
	})
	got, err := c.screenTail(ctx, blockRef{Session: b.Session, Block: b.Block})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "TAIL-MARKER") || !strings.Contains(got, "20000") {
		t.Fatalf("tail missed the end of the output: %q", got[max(0, len(got)-200):])
	}
	if strings.Count(got, "\n") > screenTailLines {
		t.Fatalf("tail has %d lines", strings.Count(got, "\n"))
	}
}

func TestBlockedScreenReasonFindsTheDialogAtTheEndOfAnEscapeHeavyScrollback(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	s.writeConfig(t, map[string]any{"shell": "/bin/sh"})
	b := s.newBlock(t, "screen-dialog", "")
	c, ctx := s.client(t)
	typeInto(t, c, ctx, b, "yes '<<<&&&>>> é日本語' | head -n 6000; printf 'Is this a project you created or one you %s?\\n' trust\r")
	waitFor(t, 15*time.Second, "the dialog text on screen", func() bool {
		return strings.Contains(screenText(t, c, ctx, b), "one you trust?")
	})
	ref := blockRef{Session: b.Session, Block: b.Block}
	if reason := c.blockedScreenReason(ctx, ref); reason == "" {
		got, _ := c.screenTail(ctx, ref)
		t.Fatalf("the dialog at the end of the scrollback was missed; tail ends %q", got[max(0, len(got)-120):])
	}
}
