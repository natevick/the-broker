package main

import (
	"strings"
	"testing"
)

func nestedFuncBody(t *testing.T, src, signature string) string {
	t.Helper()
	at := strings.Index(src, "  "+signature)
	if at < 0 {
		t.Fatalf("no %s", signature)
	}
	body := src[at:]
	end := strings.Index(body, "\n  }\n")
	if end < 0 {
		t.Fatalf("%s is not closed", signature)
	}
	return body[:end]
}

func TestOnlyPasteJSReadsTheClipboardAndTheTerminalModulesStillNeverDo(t *testing.T) {
	files := staticFiles(t, ".js")
	for name, src := range files {
		if strings.Contains(src, "readText") && name != "paste.js" {
			t.Errorf("%s reads the clipboard; only paste.js may", name)
		}
	}
	containsAll(t, files["paste.js"], "navigator.clipboard", "readText", "sheet.show(")
	containsAll(t, files["sw.js"], `"/paste.js"`)
	for _, name := range []string{"terminal.js", "termlib.js"} {
		if strings.Contains(files[name], "navigator.clipboard") {
			t.Errorf("%s touches the clipboard API itself", name)
		}
	}
}

func TestTerminalPasteAndAttachAreTypedOnlyThroughXtermPasteAfterTheInputModeCheck(t *testing.T) {
	terminal := staticFiles(t, ".js")["terminal.js"]
	if n := strings.Count(terminal, "term.paste("); n != 1 {
		t.Fatalf("term.paste is called %d times, want only inside typeIn", n)
	}
	typeIn := nestedFuncBody(t, terminal, "function typeIn(")
	check, userEvent, paste := strings.Index(typeIn, "!canType()"), strings.Index(typeIn, "gate.userEvent()"), strings.Index(typeIn, "term.paste(text)")
	if check < 0 || userEvent < check || paste < userEvent {
		t.Fatalf("typeIn must refuse outside Input mode before it opens the gate and pastes: %s", typeIn)
	}
	containsAll(t, nestedFuncBody(t, terminal, "function canType("), "canTypeNow({ mode, ended, open: isOpen() })")
	if n := strings.Count(terminal, "gate.userEvent()"); n != 2 {
		t.Errorf("gate.userEvent() appears %d times; only the host's own events and typeIn may open the gate", n)
	}
	for _, fn := range []string{"function typeIn(", "function deliverText(", "async function pasteFromClipboard(", "async function attachFiles("} {
		body := nestedFuncBody(t, terminal, fn)
		if strings.Contains(body, "socket.send") || strings.Contains(body, "sendBytes(") {
			t.Errorf("%s bypasses the paste path", fn)
		}
	}
	containsAll(t, nestedFuncBody(t, terminal, "function deliverText("), "preparePaste(text)")
	containsAll(t, nestedFuncBody(t, terminal, "async function pasteFromClipboard("), "if (!canType())", "readClipboard()", "pasteSheet()")
	containsAll(t, nestedFuncBody(t, terminal, "async function attachFiles("), "if (!canType())", "precheck(files, 0)", "uploadFile(file)", "terminalPaste(paths)", "typeIn(text)")
	containsAll(t, terminal, `host.addEventListener(
    "paste",`, "pasteIntent(e.clipboardData)", "e.stopPropagation()", "PASTE_KEYS.paste.label", "PASTE_KEYS.attach.label", `type: "file", multiple: true`)
	if !strings.Contains(terminal, `keybar = h("div", { class: "keybar", role: "group", "aria-label": "Terminal keys", hidden: true }`) {
		t.Fatal("the key bar must stay hidden outside Input mode")
	}
}

func TestNoPermissionsPolicyBlocksTheClipboardForThisPage(t *testing.T) {
	fx := newFixture(t)
	for _, path := range []string{"/", "/app.js", "/api/auth/status"} {
		rec := fx.get(path)
		if pp := rec.Header().Get("Permissions-Policy"); strings.Contains(pp, "clipboard-read=()") || strings.Contains(pp, "clipboard-read=none") {
			t.Errorf("%s blocks clipboard-read: %q", path, pp)
		}
		if fp := rec.Header().Get("Feature-Policy"); strings.Contains(fp, "clipboard-read") {
			t.Errorf("%s sets a Feature-Policy for the clipboard: %q", path, fp)
		}
	}
}
