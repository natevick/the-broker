package main

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func verifiedSession() *approvalSession {
	return &approvalSession{ID: "abcd1234", Status: "verified", HerdrPane: "w1:p1"}
}

func pressCtrlT(m model) (model, tea.Cmd) {
	m.guardUntil, m.lastKey = time.Time{}, ""
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlT})
	return next.(model), cmd
}

func focusScope(m model) model {
	for !m.editor.onSubmit() && m.editor.fields[m.editor.focus] != fieldScope {
		m, _ = press(m, "tab")
	}
	return m
}

func TestSessionScopeDefaultsToTheRequestingSession(t *testing.T) {
	m, sent := windowClient(t)
	m.reqs = []event{{
		RequestID: 7, Grantable: true,
		Argv:    []string{"git", "status"},
		Session: verifiedSession(),
	}}
	m.selID = m.reqs[0].RequestID
	m, _ = press(m, "g")
	view := flatPane(m)
	if !strings.Contains(view, "Scope this session abcd1234 · all sessions") || !strings.Contains(flatPane(m), "from this session abcd1234") {
		t.Fatalf("default scope:\n%s", m.View())
	}
	if m.editor.focus != 0 {
		t.Fatalf("focus moved to %d", m.editor.focus)
	}
	before := m.editor.pattern()
	m = typeText(m, "s")
	if m.editor.pattern() != before+"s" {
		t.Fatalf("s did not type: %q", m.editor.pattern())
	}
	m = focusScope(m)
	if !strings.Contains(m.View(), "←/→ choices") {
		t.Fatalf("no chip hint on the scope row:\n%s", m.View())
	}
	m, _ = press(m, "right")
	if !strings.Contains(flatPane(m), "from all sessions") || strings.Contains(flatPane(m), "from this session") || m.editor.scopeThis {
		t.Fatalf("toggle off:\n%s", m.View())
	}
	if m.editor.pattern() != before+"s" {
		t.Fatalf("right typed into the pattern: %q", m.editor.pattern())
	}
	m, _ = pressCtrlT(m)
	if m.editor.scopeThis || m.editor.pattern() != before+"s" {
		t.Fatalf("ctrl+t still does something: this %v pattern %q", m.editor.scopeThis, m.editor.pattern())
	}
	m, _ = press(m, "left")
	if !strings.Contains(flatPane(m), "from this session abcd1234") || !m.editor.scopeThis {
		t.Fatalf("left back:\n%s", m.View())
	}
	m, _ = press(m, "ctrl+s")
	body := decodeLine(t, waitLines(t, sent, 1)[0])
	if body["scope"] != "request" || body["requestId"] != float64(7) || body["match"] != "git statuss" {
		t.Fatalf("%#v", body)
	}
	for _, k := range []string{"pid", "starttime", "session", "profile"} {
		if _, ok := body[k]; ok {
			t.Fatalf("from-pending sent %s: %#v", k, body)
		}
	}
}

func TestSessionScopeChipSubmitsAll(t *testing.T) {
	m, sent := windowClient(t)
	m.reqs = []event{{RequestID: 7, Grantable: true, Argv: []string{"git", "status"}, Session: verifiedSession()}}
	m.selID = m.reqs[0].RequestID
	m, _ = press(m, "g")
	m = focusScope(m)
	m, _ = press(m, "right")
	m, _ = press(m, "ctrl+s")
	body := decodeLine(t, waitLines(t, sent, 1)[0])
	if body["scope"] != "all" || body["requestId"] != float64(7) {
		t.Fatalf("%#v", body)
	}
}

func TestMismatchSessionStillDefaultsToThisSession(t *testing.T) {
	m, _ := windowClient(t)
	m.reqs = []event{{
		RequestID: 7, Grantable: true,
		Argv:    []string{"git", "status"},
		Session: &approvalSession{ID: "abcd\u202e1234", Status: "mismatch"},
	}}
	m.selID = m.reqs[0].RequestID
	m, _ = press(m, "g")
	view := m.View()
	assertNoTerminalControls(t, view)
	if flat := flatPane(m); !strings.Contains(flat, "this session abcd1234") || !strings.Contains(flat, "ID mismatch") {
		t.Fatalf("mismatch scope:\n%s", view)
	}
	claimed := quietModel(t)
	claimed.reqs = []event{{
		RequestID: 8, Grantable: true,
		Argv:    []string{"git", "status"},
		Session: &approvalSession{ID: "e284de28", Status: "mismatch", Claims: "53e0c4dc"},
	}}
	claimed.selID = claimed.reqs[0].RequestID
	claimed, _ = press(claimed, "g")
	if flat := flatPane(claimed); !strings.Contains(flat, "this session e284de28") || !strings.Contains(flat, "ID mismatch · claims 53e0c4dc") {
		t.Fatalf("claim scope:\n%s", claimed.View())
	}
	if phrase := sessionPhrase(claimed.reqs[0].Session); phrase != "session e284de28 ID mismatch claims 53e0c4dc" {
		t.Fatalf("phrase %q", phrase)
	}
	if !m.editor.scopeThis || m.editor.scopeFixed {
		t.Fatalf("this %v fixed %v", m.editor.scopeThis, m.editor.scopeFixed)
	}
}

func TestUnverifiedAndDirectCreateStayOnAllSessions(t *testing.T) {
	m, sent := windowClient(t)
	m.reqs = []event{{RequestID: 7, Grantable: true, Argv: []string{"git", "status"}, Session: &approvalSession{Status: "unverified", ID: "abcd1234"}}}
	m.selID = m.reqs[0].RequestID
	m, _ = press(m, "g")
	if !strings.Contains(m.View(), "Scope: all sessions (request unverified)") || strings.Contains(m.View(), "this session") {
		t.Fatalf("unverified:\n%s", m.View())
	}
	for _, id := range m.editor.fields {
		if id == fieldScope {
			t.Fatal("an unverified request got a scope chip")
		}
	}
	m, _ = pressCtrlT(m)
	if !strings.Contains(m.View(), "Scope: all sessions (request unverified)") {
		t.Fatalf("ctrl+t moved an unverified request:\n%s", m.View())
	}
	m, _ = press(m, "ctrl+s")
	body := decodeLine(t, waitLines(t, sent, 1)[0])
	if body["scope"] != "all" {
		t.Fatalf("%#v", body)
	}

	m.editor = nil
	m.reqs = []event{{RequestID: 8, Grantable: true, Argv: []string{"ls"}}}
	m.selID = m.reqs[0].RequestID
	m, _ = press(m, "g")
	if !strings.Contains(m.View(), "Scope: all sessions (request unverified)") {
		t.Fatalf("missing session:\n%s", m.View())
	}

	m.editor = nil
	m.tab = tabGrants
	m, _ = press(m, "c")
	if !strings.Contains(m.View(), "Scope: all sessions (no session selected)") || strings.Contains(m.View(), "this session") {
		t.Fatalf("direct create:\n%s", m.View())
	}
	m, _ = pressCtrlT(m)
	m = typeText(m, "ls")
	m, _ = press(m, "ctrl+s")
	body = decodeLine(t, waitLines(t, sent, 2)[1])
	if body["scope"] != "all" || body["match"] != "ls" || body["type"] != "grant.create" {
		t.Fatalf("%#v", body)
	}
	if _, ok := body["requestId"]; ok {
		t.Fatalf("direct create sent a request: %#v", body)
	}
}

func TestEditAndExtendDoNotSendScope(t *testing.T) {
	m, sent := windowClient(t)
	m.tab = tabGrants
	m.grants = []grant{{ID: "g1", Match: "ls", Note: "n"}}
	m, _ = press(m, "e")
	if strings.Contains(m.View(), "Scope:") || strings.Contains(m.View(), "duration") {
		t.Fatalf("edit shows scope or duration:\n%s", m.View())
	}
	m, _ = press(m, "ctrl+s")
	body := decodeLine(t, waitLines(t, sent, 1)[0])
	if _, ok := body["scope"]; ok || body["type"] != "grant.edit" {
		t.Fatalf("%#v", body)
	}
	m = step(m, grantResultMsg{Ref: m.editor.ref, OK: true})
	m, _ = press(m, "x")
	if strings.Contains(m.View(), "Scope:") {
		t.Fatalf("extend shows scope:\n%s", m.View())
	}
	m, _ = press(m, "ctrl+s")
	body = decodeLine(t, waitLines(t, sent, 2)[1])
	if _, ok := body["scope"]; ok || body["type"] != "grant.extend" {
		t.Fatalf("%#v", body)
	}
}

func TestQueueAndOverlayShowTheCleanedSession(t *testing.T) {
	m := quietModel(t)
	added := decodeWire(`{"type":"add","requestId":4,"action":"git status","session":{"id":"abcd\u001b\u202e1234","status":"verified","herdrPane":"w1\u009bp1","pid":424242,"starttime":50}}`)
	m = step(m, added)
	assertNoTerminalControls(t, m.View())
	if !strings.Contains(m.View(), "abcd1234 ✓ verified · pane w1p1") || strings.Contains(m.View(), "424242") {
		t.Fatalf("queue detail:\n%s", m.View())
	}
	m.overlay = true
	plain := quietModel(t)
	plain.overlay = true
	plain.reqs = []event{{RequestID: 4, Action: "git status"}}
	plain.selID = plain.reqs[0].RequestID
	with := plain
	with.reqs = []event{{RequestID: 4, Action: "git status", Session: &approvalSession{ID: "abcd1234", Status: "mismatch", HerdrPane: "w9:p1"}}}
	with.selID = with.reqs[0].RequestID
	plainView := plain.overlayView()
	withView := with.overlayView()
	if !strings.Contains(strings.Join(strings.Fields(plainView), " "), "Session none") {
		t.Fatalf("sessionless overlay:\n%s", plainView)
	}
	if !strings.Contains(withView, "abcd1234 ✗ ID mismatch · pane w9:p1 (claimed)") {
		t.Fatalf("overlay session:\n%s", withView)
	}
	assertNoTerminalControls(t, m.overlayView())
}

func TestGrantScopeDisplayAndMalformedSession(t *testing.T) {
	line := `{"type":"grants","op":"list","grants":[` +
		`{"id":"star","match":"ls","expiresAt":null,"uses":0,"creds":[],"session":"*"},` +
		`{"id":"old","match":"pwd","expiresAt":null,"uses":0,"creds":[]},` +
		`{"id":"pin","match":"git status","expiresAt":null,"uses":1,"creds":[],"session":{"pid":8,"starttime":50,"label":"abcd\u202e1234","mismatch":true}},` +
		`{"id":"dead","match":"true","expiresAt":null,"uses":0,"creds":[],"session":{"pid":8,"starttime":50,"ended":true,"label":"abcd1234"}},` +
		`{"id":"bad","match":"false","expiresAt":null,"uses":0,"creds":[],"session":{"pid":1,"starttime":0}}]}`
	msg := decodeWire(line).(grantsBroadcastMsg)
	if len(msg.Grants) != 5 {
		t.Fatalf("%d grants", len(msg.Grants))
	}
	if msg.Grants[0].Session.Pinned || msg.Grants[1].Session.Pinned {
		t.Fatal("star and legacy grants are not all-sessions")
	}
	pin := msg.Grants[2].Session
	if !pin.Pinned || pin.PID != 8 || pin.Starttime != 50 || pin.Ended || !pin.Mismatch {
		t.Fatalf("%#v", pin)
	}
	if phrase := grantScopePhrase(msg.Grants[2]); phrase != "session abcd1234 ID mismatch" {
		t.Fatalf("pin phrase %q", phrase)
	}
	if grantScopePhrase(msg.Grants[3]) != "session ended" || grantScopePhrase(msg.Grants[4]) != "session ended" {
		t.Fatalf("ended %q bad %q", grantScopePhrase(msg.Grants[3]), grantScopePhrase(msg.Grants[4]))
	}
	if grantScopePhrase(grant{}) != "all sessions" {
		t.Fatal("zero grant")
	}
	m := quietModel(t)
	m.tab = tabGrants
	m = step(m, msg)
	view := m.View()
	assertNoTerminalControls(t, view)
	for _, want := range []string{"all sessions", "session abcd1234 ID mismatch", "session ended", "uses 1"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q in %s", want, view)
		}
	}
}

func TestActivityLineCarriesTheSessionLabel(t *testing.T) {
	plain := formatActivity(`{"timestamp":"t","decision":"allow","action":"ls"}`)
	if plain != "✓ ls\nallow" {
		t.Fatalf("%q", plain)
	}
	got := formatActivity(`{"timestamp":"t","decision":"allow","action":"ls","session":{"id":"abcd\u202e1234","status":"verified","herdrPane":"w1:p1","pid":4242}}`)
	if got != "✓ ls\nallow  session abcd1234 verified pane w1:p1" || strings.Contains(got, "4242") || strings.Contains(got, "\u202e") {
		t.Fatalf("%q", got)
	}
}

func viewText(s string) string {
	return s
}
