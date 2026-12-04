package main

import (
	"regexp"
	"strings"
	"testing"
)

func TestUploadLibIsPureAndOnlyTheUploadModuleKnowsTheEndpoint(t *testing.T) {
	files := staticFiles(t, ".js")
	if m := regexp.MustCompile(`\b(document|window|navigator|Node|Element)\b`).FindString(files["uploadlib.js"]); m != "" {
		t.Fatalf("uploadlib.js is meant to be pure but touches %q", m)
	}
	for name, src := range files {
		if strings.Contains(src, "/api/chat/upload") && name != "upload.js" {
			t.Errorf("%s names the upload endpoint; only upload.js may", name)
		}
	}
	containsAll(t, files["upload.js"], "`/api/chat/upload${uploadQuery(file.name)}`", "apiUpload(", "createQueue()")
	containsAll(t, files["api.js"], `"X-Broker-Web": "1", "Content-Type": raw.type`)
}

func TestChatComposerHasAPaperclipAFileInputPasteAndDropAndChipsWithLabels(t *testing.T) {
	files := staticFiles(t, ".js")
	chat := files["chat.js"]
	containsAll(t, chat, `"aria-label": "Attach files"`, `type: "file", multiple: true`, `input.addEventListener("paste"`, `conv.addEventListener("drop"`, `conv.addEventListener("dragover"`,
		"`Remove ${chip.name}`", "`Retry ${chip.name}`", "composeState(input.value, chips)", "attachmentsFor(chips)", "precheck(files, chipsOf(id).length)", `icon("paperclip", 20)`)
	if strings.Contains(chat, "FileReader") || strings.Contains(chat, "createObjectURL") {
		t.Error("chat.js reads or previews a file's content; attachments are chips only")
	}
	if !strings.Contains(staticFiles(t, ".svg")["icons.svg"], `<symbol id="paperclip"`) {
		t.Error("icons.svg has no paperclip")
	}
	containsAll(t, files["sw.js"], `"/upload.js"`, `"/uploadlib.js"`)
}

func TestPhoneComposerKeepsTheInputUsableAndChipsInOneScrollingRow(t *testing.T) {
	css := staticFiles(t, ".css")["style.css"]
	containsAll(t, css, ".chat-attach { flex: none; width: 44px;", ".chat-chips { display: flex; flex-wrap: nowrap;", "overflow-x: auto;", ".chat-input { flex: 1; min-width: 0;", ".chat-chip-btn {")
	if !regexp.MustCompile(`\.chat-chip-btn \{[^}]*min-width: 32px; min-height: 32px`).MatchString(css) {
		t.Error("a chip's remove button is smaller than 32px")
	}
}
