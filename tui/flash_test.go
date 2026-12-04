package main

import (
	"strings"
	"testing"
	"time"
)

func TestFlashExpiresAfterFiveSeconds(t *testing.T) {
	at := time.Unix(1_700_000_000, 0)
	pinClock(t, at)
	m := quietModel(t)
	m.setFlash(flashErr, "boom")
	m = step(m, tickMsg(at))
	pinClock(t, at.Add(flashFor-time.Millisecond))
	m = step(m, tickMsg(at))
	if m.flash != "boom" {
		t.Fatalf("flash cleared early: %q", m.flash)
	}
	pinClock(t, at.Add(flashFor))
	m = step(m, tickMsg(at))
	if m.flash != "" || strings.Contains(m.View(), "boom") {
		t.Fatalf("flash outlived its window: %q", m.flash)
	}
}

func TestFlashClearsOnTabChangeAndEditorOpenClose(t *testing.T) {
	m := quietModel(t)
	m.reqs = []event{{RequestID: 1, Grantable: true, Argv: []string{"ls"}}}
	m.selID = 1
	m.setFlash(flashErr, "stale")
	m, _ = press(m, "tab")
	if m.flash != "" {
		t.Fatalf("tab kept %q", m.flash)
	}
	m.setFlash(flashErr, "stale")
	m, _ = press(m, "1")
	if m.flash != "" {
		t.Fatalf("digit kept %q", m.flash)
	}
	m.setFlash(flashErr, "stale")
	m, _ = press(m, "g")
	if m.editor == nil || m.flash != "" {
		t.Fatalf("editor open kept %q", m.flash)
	}
	m.setFlash(flashErr, "stale")
	m, _ = press(m, "esc")
	if m.editor != nil || m.flash != "" {
		t.Fatalf("editor close kept %q", m.flash)
	}
}

func TestFlashColorFollowsKind(t *testing.T) {
	withColor(t)
	m := quietModel(t)
	for kind, style := range map[flashKind]string{flashOK: cGreen.Render("✓ done"), flashErr: cRed.Render("✗ nope"), flashInfo: cYellow.Render("note")} {
		text := strings.TrimSpace(stripANSI(style))
		m.setFlash(kind, text)
		if !strings.Contains(m.View(), style) {
			t.Fatalf("kind %d not rendered as %q\n%s", kind, style, m.View())
		}
	}
}

func TestEditorErrorStaysInsideTheEditor(t *testing.T) {
	m, _ := windowClient(t)
	m.tab = tabGrants
	m, _ = press(m, "c")
	m, _ = press(m, "ctrl+s")
	m = step(m, grantResultMsg{Ref: m.editor.ref, OK: false, Error: "pattern is blank"})
	if m.flash != "" || m.editor.err != "pattern is blank" {
		t.Fatalf("flash %q err %q", m.flash, m.editor.err)
	}
	m, _ = press(m, "ctrl+s")
	if m.editor.err != "" {
		t.Fatalf("resubmit kept the old error %q", m.editor.err)
	}
	m, _ = press(m, "esc")
	m = step(m, grantResultMsg{Ref: 99, OK: false, Error: "revoke failed"})
	if m.flash != "revoke failed" || m.flashKind != flashErr {
		t.Fatalf("flash %q", m.flash)
	}
}
