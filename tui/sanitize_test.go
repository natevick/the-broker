package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func assertNoTerminalControls(t *testing.T, view string) {
	t.Helper()
	for _, bad := range []string{"\x1b", "\u009b", "\u202e"} {
		if strings.Contains(view, bad) {
			t.Fatalf("view contains %q\n%s", bad, view)
		}
	}
}

func TestCleanDropsTerminalControls(t *testing.T) {
	in := "+\tok\n\u001b[2J\u001b]52;c;cm0gLXJmIH4K\u0007\u009b\u202e\u007f"
	got := clean(in)
	assertNoTerminalControls(t, got)
	if strings.Contains(got, "\u007f") || !strings.Contains(got, "\n") || !strings.Contains(got, "+ ok") {
		t.Fatalf("%q", got)
	}
	if strings.Contains(cleanLine("a\nb\u202e"), "\n") || strings.Contains(cleanLine("a\nb\u202e"), "\u202e") {
		t.Fatal(cleanLine("a\nb\u202e"))
	}
	if clean("café") != "café" || clean("git status") != "git status" {
		t.Fatal("clean changed a literal")
	}
}

func TestViewStripsTerminalControls(t *testing.T) {
	joined := "\u001b[2J" + "\u001b]52;c;cm0gLXJmIH4K\u0007" + "\u009b" + "\u202e"
	payload := func(action, reason, cwd, context, details, profile string) addMsg {
		return addMsg{
			RequestID: 7, Action: action, Reason: reason, Cwd: cwd, Context: context,
			Details: details, Profile: profile, Credentials: []string{"TOK" + joined},
			AWS:       &awsID{Profile: "aws" + joined, AccountID: "id" + joined, RoleName: "role" + joined},
			Argv:      []string{"git", "status" + joined},
			Grantable: true,
		}
	}

	m := quietModel(t)
	m = step(m, payload("git "+joined, "why"+joined, "/x"+joined, "ctx"+joined, "diff\n"+joined, "p"+joined))
	assertNoTerminalControls(t, m.View())
	if pat, note := patternPrefill(m.reqs[0].Argv); !strings.HasPrefix(pat, "git ") || note == "" || strings.ContainsAny(pat, "\x1b\u009b\u202e\u0007") {
		t.Fatalf("prefill %q %q", pat, note)
	}
	m, _ = press(m, "g")
	assertNoTerminalControls(t, m.View())
	if m.editor == nil || m.editor.pattern() == "" || strings.ContainsAny(m.editor.pattern(), "\x1b\u009b\u202e\u0007") {
		t.Fatalf("pattern %q", m.editor.pattern())
	}

	m = quietModel(t)
	line, err := json.Marshal(map[string]string{
		"timestamp": "t" + joined, "decision": "ask", "action": "echo " + joined,
		"decisionReason": "r" + joined, "grantId": "g" + joined,
	})
	if err != nil {
		t.Fatal(err)
	}
	m = step(m, activityLineMsg{line: string(line)})
	m = step(m, activityLineMsg{line: "not json " + joined})
	m.tab = tabActivity
	assertNoTerminalControls(t, m.View())

	m = quietModel(t)
	m.tab = tabSessions
	m = step(m, sessionsMsg{rows: []paneSession{{
		Machine: joined, Workspace: "ws" + joined, WorkspaceID: "id" + joined,
		PaneID: "p" + joined, Agent: "claude" + joined, Status: "working" + joined, Title: "t" + joined,
	}}})
	assertNoTerminalControls(t, m.View())
	m = step(m, sessionsMsg{err: errors.New("herdr " + joined)})
	assertNoTerminalControls(t, m.View())

	m = quietModel(t)
	m.tab = tabGrants
	m = step(m, grantsBroadcastMsg{Grants: []grant{{
		ID: "g" + joined, Match: "git " + joined, Note: "n" + joined,
		Profile: "p" + joined, AWSProfile: "a" + joined, AWSAccountID: "id" + joined, AWSRoleName: "role" + joined,
		Creds: []string{"C" + joined},
	}}})
	m.gdetail = true
	assertNoTerminalControls(t, m.View())
	m = step(m, flashMsg{text: "err" + joined})
	assertNoTerminalControls(t, m.View())
	ok := false
	m = step(m, modeStatusMsg{OK: &ok, Error: "mode " + joined})
	assertNoTerminalControls(t, m.View())
	m = step(m, grantResultMsg{OK: false, Error: "grant " + joined})
	assertNoTerminalControls(t, m.View())
	m.tab = tabMode
	m = step(m, modeStatusMsg{Mode: "lockdown" + joined})
	assertNoTerminalControls(t, m.View())

	m = quietModel(t)
	m.overlay = true
	m.opened = time.Now().Add(-2 * time.Second)
	m = step(m, payload("git "+joined, "why"+joined, "/x"+joined, "ctx"+joined, joined, "p"+joined))
	assertNoTerminalControls(t, m.View())

	m = quietModel(t)
	m = step(m, errMsg{err: errors.New("dial " + joined)})
	assertNoTerminalControls(t, m.View())
}

func TestQuoteArgvKeepsTokenBoundaries(t *testing.T) {
	cases := []struct {
		name string
		argv []string
		want string
	}{
		{"plain tokens untouched", []string{"git", "-C", "/srv/a-b_c.d:e,f@g+h=i%j", "status"}, "git -C /srv/a-b_c.d:e,f@g+h=i%j status"},
		{"one token with spaces is not three flags", []string{"psql", "-c", "x --role readonly"}, "psql -c 'x --role readonly'"},
		{"sql stays one token", []string{"psql", "-c", "SELECT a.id, a.email"}, "psql -c 'SELECT a.id, a.email'"},
		{"empty token is visible", []string{"echo", ""}, "echo ''"},
		{"single quote is escaped", []string{"echo", "it's"}, `echo 'it'\''s'`},
		{"double quote", []string{"echo", `say "hi"`}, `echo 'say "hi"'`},
		{"semicolon", []string{"echo", "a;rm"}, "echo 'a;rm'"},
		{"dollar", []string{"echo", "$HOME"}, "echo '$HOME'"},
		{"pipe and redirect", []string{"echo", "a|b", "a>b", "a<b"}, "echo 'a|b' 'a>b' 'a<b'"},
		{"glob and brackets", []string{"ls", "*.go", "a?", "[x]", "{a,b}"}, "ls '*.go' 'a?' '[x]' '{a,b}'"},
		{"backtick and subshell", []string{"echo", "`id`", "(x)"}, "echo '`id`' '(x)'"},
		{"backslash bang hash tilde", []string{"echo", `a\b`, "!x", "#x", "~"}, `echo 'a\b' '!x' '#x' '~'`},
		{"newline and tab become a space", []string{"echo", "a\nb", "c\td"}, "echo 'a b' 'c d'"},
		{"no-break space is whitespace", []string{"echo", "a\u00a0b"}, "echo 'a\u00a0b'"},
		{"escape sequence is stripped", []string{"echo", "\x1b[2J"}, "echo '[2J'"},
		{"bidi and format controls are stripped", []string{"echo", "a\u202eb", "c\ufeffd"}, "echo ab cd"},
		{"a token of only controls is an empty token", []string{"echo", "\x1b\x07"}, "echo ''"},
		{"no argv", nil, ""},
	}
	for _, tc := range cases {
		got := quoteArgv(tc.argv)
		if got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
		assertNoTerminalControls(t, got)
	}
}

func TestCommandTextFallsBackToActionWhenArgvIsEmpty(t *testing.T) {
	if got := commandText(&event{Argv: []string{"ls", "a b"}, Action: "ignored"}); got != "ls 'a b'" {
		t.Fatalf("%q", got)
	}
	if got := commandText(&event{Action: "systemctl restart x\u202e"}); got != "systemctl restart x" {
		t.Fatalf("%q", got)
	}
}

func TestCommandLinesToneQuotedTokensAcrossWraps(t *testing.T) {
	withColor(t)
	r := &event{Argv: []string{"psql", "-c", "SELECT a.id, a.email FROM users"}}
	lines := commandLines(r, 80, ink, cYellow)
	if len(lines) != 1 || !strings.Contains(lines[0], ink.Render("psql -c ")) || !strings.Contains(lines[0], cYellow.Render("'SELECT a.id, a.email FROM users'")) {
		t.Fatalf("%q", lines)
	}
	lines = commandLines(r, 14, ink, cYellow)
	if len(lines) < 3 {
		t.Fatalf("did not wrap: %q", lines)
	}
	var plain []string
	for _, l := range lines[1:] {
		if !strings.Contains(l, cYellow.Render(stripANSI(strings.TrimSpace(l)))) && !strings.Contains(l, cYellow.Render(stripANSI(l))) {
			t.Fatalf("a wrapped line of the quoted token lost its tone: %q", l)
		}
	}
	for _, l := range lines {
		plain = append(plain, stripANSI(l))
	}
	if got := strings.Join(strings.Fields(strings.Join(plain, " ")), " "); got != "psql -c 'SELECT a.id, a.email FROM users'" {
		t.Fatalf("wrapping dropped characters: %q", got)
	}
}

func TestApprovalSurfacesShowQuotedArgv(t *testing.T) {
	ev := addMsg{RequestID: 7, Context: "a/b", Action: "psql -c x --role readonly", Argv: []string{"psql", "-c", "x --role readonly"}, Grantable: true}
	m, _ := overlayClient(t)
	m = step(m, ev)
	if !strings.Contains(m.overlayView(), "psql -c 'x --role readonly'") {
		t.Fatalf("overlay:\n%s", m.overlayView())
	}
	w := quietModel(t)
	w = step(w, ev)
	if !strings.Contains(w.View(), "psql -c 'x --role readonly'") {
		t.Fatalf("card:\n%s", w.View())
	}
	w, _ = press(w, "g")
	if !strings.Contains(w.View(), "request") || !strings.Contains(w.View(), "psql -c 'x --role readonly'") {
		t.Fatalf("editor:\n%s", w.View())
	}
}
