package main

import (
	"regexp"
	"slices"
	"testing"
)

func TestChatFrontendBuildsAgentTextOnlyFromPlainNodes(t *testing.T) {
	files := staticFiles(t, ".js")
	chat, lib := files["chat.js"], files["chatlib.js"]
	unsafe := regexp.MustCompile(`h\(\s*"(a|img|picture|source|iframe|frame|object|embed|script|style|link|svg|video|audio|form|base|meta)"|\bhref\b|\bsrc\s*:|\bsrcset\b|createElement|insertAdjacent|\.innerText\s*=|\.outerHTML`)
	if m := unsafe.FindString(chat); m != "" {
		t.Fatalf("chat.js builds something that can link, load or run: %q", m)
	}
	if m := regexp.MustCompile(`\b(document|window|navigator|Node|Element)\b`).FindString(lib); m != "" {
		t.Fatalf("chatlib.js is meant to be pure but touches %q", m)
	}
	containsAll(t, chat, `"code", { class: "md-inline", text: n.text }`, `"pre", { class: "md-plain", text: b.text }`, `h("code", { text: b.text })`)
}

func TestChatFrontendCallsOnlyTheChatEndpoints(t *testing.T) {
	chat := staticFiles(t, ".js")["chat.js"]
	var got []string
	for _, m := range regexp.MustCompile("`?\"?(/api/[a-z/]+)").FindAllStringSubmatch(chat, -1) {
		if !slices.Contains(got, m[1]) {
			got = append(got, m[1])
		}
	}
	slices.Sort(got)
	want := []string{"/api/auth/status", "/api/chat", "/api/chat/delete", "/api/chat/events", "/api/chat/messages", "/api/chat/new", "/api/chat/send", "/api/chat/stop"}
	if !slices.Equal(got, want) {
		t.Fatalf("endpoints %v, want %v", got, want)
	}
}

func TestChatModulesArePrecachedAndTheShellHidesTheTabUntilEnabled(t *testing.T) {
	files := staticFiles(t, ".js")
	containsAll(t, files["sw.js"], `"/chat.js"`, `"/chatlib.js"`)
	containsAll(t, files["app.js"], `import { createChat } from "./chat.js"`, `state.chat.enabled`, `visibleTabs(state.chat.enabled).includes(name)`, `data.enabled === true`)
}

func TestAChatCanBeDeletedFromTheOpenConversationHeaderOnATouchScreen(t *testing.T) {
	files := staticFiles(t, ".js")
	containsAll(t, files["chat.js"], `"aria-label": "Delete chat", onclick: () => confirmDelete(openId)`, `h("div", { class: "chat-head" }, backButton, titleEl, workingEl, deleteButton)`, `title: "Delete chat?"`)
	css := staticFiles(t, ".css")["style.css"]
	if !regexp.MustCompile(`\.chat-head \.btn\.icon \{[^}]*min-width: 44px`).MatchString(css) {
		t.Fatal("the header buttons are smaller than a 44px touch target")
	}
}
