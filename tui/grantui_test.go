package main

import (
	"bufio"
	"encoding/json"
	"math/rand"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func quietModel(t *testing.T) model {
	t.Helper()
	t.Setenv("HERDR_ENV", "")
	t.Setenv("CMUX_FOCUS", "0")
	m := newModel()
	m.w, m.h = 120, 30
	m.resize()
	return m
}

func windowClient(t *testing.T) (model, func() []string) {
	t.Helper()
	srv, cli := net.Pipe()
	var mu sync.Mutex
	var lines []string
	go func() {
		sc := bufio.NewScanner(srv)
		for sc.Scan() {
			mu.Lock()
			lines = append(lines, sc.Text())
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = cli.Close()
		_ = srv.Close()
		reader = nil
	})
	m := quietModel(t)
	m.conn = cli
	return m, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), lines...)
	}
}

func waitLines(t *testing.T, read func() []string, n int) []string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		lines := read()
		if len(lines) >= n || time.Now().After(deadline) {
			if len(lines) < n {
				t.Fatalf("want %d socket lines, got %q", n, lines)
			}
			return lines
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func decodeLine(t *testing.T, line string) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(line), &body); err != nil {
		t.Fatalf("decode %q: %v", line, err)
	}
	return body
}

func typeText(m model, s string) model {
	for _, r := range s {
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = next.(model)
	}
	return m
}

func pinClock(t *testing.T, at time.Time) {
	t.Helper()
	prev := clock
	clock = func() time.Time { return at }
	t.Cleanup(func() { clock = prev })
}

func assertReparses(t *testing.T, argv []string) string {
	t.Helper()
	pattern, note := patternPrefill(argv)
	if note != "" {
		t.Fatalf("argv %q should be representable, note %q", argv, note)
	}
	tokens, ok := patternTokens(pattern)
	if !ok || len(tokens) != len(argv) {
		t.Fatalf("argv %q -> %q does not re-parse: %v %v", argv, pattern, tokens, ok)
	}
	for i, token := range tokens {
		if token.text != argv[i] {
			t.Fatalf("argv %q -> %q token %d is %q", argv, pattern, i, token.text)
		}
	}
	if tokens[0].quoted {
		t.Fatalf("argv0 must stay bare: %q", pattern)
	}
	return pattern
}

func TestPatternPrefillWritesTheExactCommandAsLiteralTokens(t *testing.T) {
	cases := []struct {
		name string
		argv []string
		want string
	}{
		{"plain argv is unchanged", []string{"git", "status", "--short"}, "git status --short"},
		{"question mark is literal", []string{"echo", "?"}, "echo ?"},
		{"sql with spaces and quotes", []string{"psql", "-c", "SELECT a, b FROM t WHERE x = 'y'"}, `psql -c "SELECT a, b FROM t WHERE x = 'y'"`},
		{"quote and backslash are escaped", []string{"echo", `a"b\c`}, `echo "a\"b\\c"`},
		{"empty token", []string{"git", "", "x"}, `git "" x`},
		{"literal star", []string{"echo", "*"}, `echo "*"`},
		{"literal star star and glob", []string{"echo", "**", "a*b"}, `echo "**" "a*b"`},
		{"no-break space", []string{"echo", "a\u00a0b"}, "echo \"a\u00a0b\""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := assertReparses(t, tc.argv); got != tc.want {
				t.Fatalf("got %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestPatternPrefillFlagsWhatNoPatternCanSay(t *testing.T) {
	cases := []struct {
		name     string
		argv     []string
		want     string
		wantNote string
	}{
		{"line break", []string{"psql", "-c", "SELECT 1", "x\ny"}, `psql -c "SELECT 1" "x y"`, "token 4 has a line break, so this exact command can't be a grant pattern. Edit token 4 before creating."},
		{"carriage return", []string{"echo", "a\rb"}, `echo "a b"`, "token 2 has a line break"},
		{"escape character", []string{"echo", "a\x1b[2J"}, `echo "a [2J"`, "token 2 has a control or invisible character"},
		{"bidi override", []string{"echo", "a\u202eb"}, `echo "a b"`, "token 2 has a control or invisible character"},
		{"quoted argv0", []string{"my cmd", "x"}, `"my cmd" x`, "the command name (token 1)"},
		{"wildcard argv0", []string{"ls*"}, `"ls*"`, "the command name (token 1)"},
		{"no argv", nil, "", "no command to copy"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, note := patternPrefill(tc.argv)
			if got != tc.want || !strings.Contains(note, tc.wantNote) {
				t.Fatalf("got %q note %q\nwant %q note containing %q", got, note, tc.want, tc.wantNote)
			}
			if strings.ContainsAny(got, "\r\n") {
				t.Fatalf("prefill spans lines: %q", got)
			}
		})
	}
}

func TestPatternPrefillLengthLimit(t *testing.T) {
	if fit, n := patternPrefill([]string{"echo", strings.Repeat("a", 495)}); n != "" || len([]rune(fit)) != patternLimit {
		t.Fatalf("500-character join was refused: %d %q", len([]rune(fit)), n)
	}
	if fit, n := patternPrefill([]string{strings.Repeat("é", patternLimit)}); n != "" || len([]rune(fit)) != patternLimit {
		t.Fatalf("500-rune prefill %d %q", len([]rune(fit)), n)
	}
	over, n := patternPrefill([]string{"echo", strings.Repeat("a", 496)})
	if over != "echo "+strings.Repeat("a", 496) || n != "this command is 501 characters as a pattern; grant patterns hold at most 500. Shorten it before creating." {
		t.Fatalf("501-character join: %d %q", len(over), n)
	}
	if _, n := patternPrefill([]string{"echo", strings.Repeat("\U0001F600", 250)}); !strings.Contains(n, "this command is 505 characters") {
		t.Fatalf("the broker counts UTF-16 units: %q", n)
	}
	if _, n := patternPrefill([]string{"echo", strings.Repeat("a", 600), "x\ny"}); !strings.Contains(n, "token 3 has a line break") {
		t.Fatalf("a token problem outranks the length: %q", n)
	}
}

func TestPatternPrefillNeverInsertsWildcards(t *testing.T) {
	alphabet := []string{"a", "git", "*", "**", "a*b", "", " ", "a b", `"`, `\`, `\"`, "\n", "-c", "?", "\x1b", "\u00a0", "é", "x\ty"}
	rng := rand.New(rand.NewSource(7))
	for range 5000 {
		argv := []string{alphabet[rng.Intn(3)+1]}
		for range rng.Intn(5) {
			argv = append(argv, alphabet[rng.Intn(len(alphabet))])
		}
		pattern, note := patternPrefill(argv)
		if strings.ContainsAny(pattern, "\r\n") {
			t.Fatalf("argv %q spans lines: %q", argv, pattern)
		}
		tokens, ok := patternTokens(pattern)
		if !ok || len(tokens) != len(argv) {
			t.Fatalf("argv %q -> %q is not %d tokens: %v", argv, pattern, len(argv), ok)
		}
		for i, token := range tokens {
			if !token.quoted && strings.Contains(token.text, "*") {
				t.Fatalf("argv %q -> %q has an unquoted wildcard", argv, pattern)
			}
			if note == "" && token.text != argv[i] {
				t.Fatalf("argv %q -> %q token %d is %q", argv, pattern, i, token.text)
			}
		}
		if wildcardCallout(pattern) != "" {
			t.Fatalf("argv %q -> %q would warn about a wildcard", argv, pattern)
		}
	}
}

func openGrantFor(t *testing.T, argv []string) (model, func() []string) {
	t.Helper()
	m, sent := windowClient(t)
	m = step(m, addMsg{RequestID: 9, Argv: argv, Action: strings.Join(argv, " "), Grantable: true})
	m, _ = press(m, "g")
	if m.editor == nil {
		t.Fatalf("no editor for %q", argv)
	}
	return m, sent
}

func TestGrantFromPendingUsesArgvNotAction(t *testing.T) {
	m, sent := windowClient(t)
	m = step(m, decodeWire(`{"type":"add","requestId":9,"action":"git status *","argv":["git","status","--short"],"context":"repo","grantable":true}`))
	m, _ = press(m, "g")
	if m.editor == nil || m.editor.pattern() != "git status --short" || m.editor.note != "" {
		t.Fatalf("prefill %+v", m.editor)
	}
	if len(sent()) != 0 {
		t.Fatalf("opening the editor wrote %q", sent())
	}

	m = quietModel(t)
	m.reqs = []event{{RequestID: 3, Action: "rm -rf *", Grantable: true}}
	m.selID = m.reqs[0].RequestID
	m, _ = press(m, "g")
	if m.editor.pattern() != "" || m.editor.pattern() == m.reqs[0].Action || !m.editor.prefillBlocked() {
		t.Fatalf("missing argv copied action %q", m.editor.pattern())
	}
}

func TestGrantFromPendingPrefillsTheQuotedCommandAndSubmitsIt(t *testing.T) {
	argv := []string{"psql", "-c", "SELECT * FROM t WHERE x = 'y'"}
	m, sent := openGrantFor(t, argv)
	want := `psql -c "SELECT * FROM t WHERE x = 'y'"`
	if m.editor.pattern() != want || m.editor.note != "" || m.editor.prefillBlocked() {
		t.Fatalf("pattern %q note %q", m.editor.pattern(), m.editor.note)
	}
	if _, warn := m.editor.summaryText(); warn != "" {
		t.Fatalf("a quoted star is a literal, got warning %q", warn)
	}
	m, _ = press(m, "ctrl+s")
	body := decodeLine(t, waitLines(t, sent, 1)[0])
	if body["match"] != want || body["requestId"] != float64(9) {
		t.Fatalf("grant.create %#v", body)
	}
}

func TestGrantFromPendingRefusesAPatternTheBrokerCannotStoreUntilEdited(t *testing.T) {
	cases := []struct {
		name     string
		argv     []string
		wantNote string
	}{
		{"line break", []string{"psql", "-c", "SELECT 1\nFROM t"}, "token 3 has a line break"},
		{"too long", []string{"echo", strings.Repeat("a", 496)}, "this command is 501 characters"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, sent := openGrantFor(t, tc.argv)
			if m.editor.pattern() == "" || !strings.Contains(m.editor.note, tc.wantNote) || !strings.Contains(flatPane(m), tc.wantNote) {
				t.Fatalf("pattern %q note %q\n%s", m.editor.pattern(), m.editor.note, m.View())
			}
			m, _ = press(m, "ctrl+s")
			if len(sent()) != 0 || m.editor.err != m.editor.note {
				t.Fatalf("a blocked prefill was sent: %q err %q", sent(), m.editor.err)
			}
			m, _ = press(m, "backspace")
			if m.editor.prefillBlocked() {
				t.Fatal("an edited pattern is still blocked")
			}
			m, _ = press(m, "ctrl+s")
			if len(waitLines(t, sent, 1)) != 1 {
				t.Fatal("an edited pattern was not sent")
			}
		})
	}
}

func TestEmptyDurationIsSentAsTyped(t *testing.T) {
	m, sent := windowClient(t)
	m.tab = tabMode
	m, _ = press(m, "b")
	m.modeInput.SetValue("")
	m, _ = press(m, "enter")
	body := decodeLine(t, waitLines(t, sent, 1)[0])
	if body["mode"] != "bypass" || body["duration"] != "" {
		t.Fatalf("empty bypass duration was rewritten: %#v", body)
	}
	m, _ = press(m, "b")
	m.modeInput.SetValue("  ")
	m, _ = press(m, "enter")
	body = decodeLine(t, waitLines(t, sent, 2)[1])
	if body["duration"] != "  " {
		t.Fatalf("whitespace duration was rewritten: %#v", body)
	}

	m.tab = tabGrants
	m, _ = press(m, "c")
	m.editor.inputs[fieldPattern].SetValue("ls")
	m.editor.inputs[fieldDuration].SetValue("")
	m, _ = press(m, "ctrl+s")
	body = decodeLine(t, waitLines(t, sent, 3)[2])
	if body["type"] != "grant.create" || body["duration"] != "" {
		t.Fatalf("empty grant duration was rewritten: %#v", body)
	}
}

func TestDurationDefaultsTo15mOnEveryOpen(t *testing.T) {
	for _, kind := range []editorKind{kindCreate, kindFromPending, kindExtend} {
		if got := newEditor(kind).duration(); got != "15m" {
			t.Fatalf("kind %d duration %q", kind, got)
		}
	}
	edit := newEditor(kindEdit)
	if len(edit.fields) != 2 || edit.fields[0] != fieldPattern || edit.fields[1] != fieldNote {
		t.Fatalf("edit fields %v", edit.fields)
	}
	m := quietModel(t)
	m.reqs = []event{{RequestID: 1, Argv: []string{"ls"}, Grantable: true}}
	m.selID = m.reqs[0].RequestID
	m.grants = []grant{{ID: "g1", Match: "ls", Note: "n"}}

	m, _ = press(m, "g")
	if m.editor.duration() != "15m" {
		t.Fatal(m.editor.duration())
	}
	m.editor.inputs[fieldDuration].SetValue("7d")
	m, _ = press(m, "esc")

	m.tab = tabGrants
	m, _ = press(m, "e")
	if strings.Contains(m.View(), "duration") || strings.Contains(m.View(), "edit does not change expiry") {
		t.Fatalf("edit form still shows duration:\n%s", m.View())
	}
	m, _ = press(m, "esc")

	m, _ = press(m, "x")
	if m.editor.duration() != "15m" {
		t.Fatal(m.editor.duration())
	}
	m.editor.inputs[fieldDuration].SetValue("7d")
	m, _ = press(m, "esc")

	m, _ = press(m, "c")
	if m.editor.duration() != "15m" {
		t.Fatal(m.editor.duration())
	}
	m.editor.inputs[fieldDuration].SetValue("9d")
	m, _ = press(m, "esc")

	m.tab = tabApprovals
	m, _ = press(m, "g")
	if m.editor.duration() != "15m" {
		t.Fatalf("reopen kept %q", m.editor.duration())
	}
}

func TestEditorSubmitsTheExactTypedPattern(t *testing.T) {
	m, sent := windowClient(t)
	m.tab = tabGrants
	m, _ = press(m, "c")
	m = typeText(m, "git  status")
	if m.editor.pattern() != "git  status" || strings.Contains(m.editor.pattern(), "*") {
		t.Fatal(m.editor.pattern())
	}
	m, _ = press(m, "ctrl+s")
	body := decodeLine(t, waitLines(t, sent, 1)[0])
	if body["type"] != "grant.create" || body["match"] != "git  status" || body["duration"] != "15m" {
		t.Fatalf("%#v", body)
	}
	if _, ok := body["decision"]; ok {
		t.Fatalf("editor submitted a decision: %#v", body)
	}

	m.editor = nil
	m, _ = press(m, "c")
	m = typeText(m, "git status *")
	m.editor.inputs[fieldDuration].SetValue("30m")
	m, _ = press(m, "ctrl+s")
	body = decodeLine(t, waitLines(t, sent, 2)[1])
	if body["match"] != "git status *" {
		t.Fatalf("typed star was rewritten: %#v", body["match"])
	}
	if body["duration"] != float64(30*60*1000) {
		t.Fatalf("duration %#v", body["duration"])
	}

	m.editor = nil
	m, _ = press(m, "c")
	m.editor.inputs[fieldPattern].SetValue(" git status ")
	m.editor.inputs[fieldProfile].SetValue("  work ")
	m.editor.inputs[fieldCreds].SetValue("GH_TOKEN, OP_TOKEN")
	m.editor.inputs[fieldAWS].SetValue(" ops ")
	m, _ = press(m, "ctrl+s")
	body = decodeLine(t, waitLines(t, sent, 3)[2])
	if body["match"] != " git status " || body["profile"] != "work" || body["awsProfile"] != "ops" {
		t.Fatalf("%#v", body)
	}
	creds, _ := body["creds"].([]any)
	if len(creds) != 2 || creds[0] != "GH_TOKEN" || creds[1] != "OP_TOKEN" {
		t.Fatalf("creds %#v", body["creds"])
	}

	errText := "pattern would allow-list bypass canaries: sudo"
	m = step(m, grantResultMsg{Ref: m.editor.ref, OK: false, Error: errText})
	if m.editor == nil || m.editor.err != errText || m.flash != "" || !strings.Contains(m.View(), errText) {
		t.Fatalf("flash %q editor nil %v", m.flash, m.editor == nil)
	}
}

func TestEditOmitsDurationAndExtendSendsIt(t *testing.T) {
	m, sent := windowClient(t)
	m.tab = tabGrants
	m.grants = []grant{{ID: "g1", Match: "ls", Note: "old"}}
	m, _ = press(m, "e")
	m.editor.inputs[fieldPattern].SetValue("ls -l")
	m.editor.inputs[fieldNote].SetValue("note")
	m, _ = press(m, "ctrl+s")
	body := decodeLine(t, waitLines(t, sent, 1)[0])
	if body["type"] != "grant.edit" || body["id"] != "g1" || body["match"] != "ls -l" || body["note"] != "note" {
		t.Fatalf("%#v", body)
	}
	if _, ok := body["duration"]; ok {
		t.Fatalf("edit changed expiry: %#v", body)
	}

	m = step(m, grantResultMsg{Ref: m.editor.ref, OK: true})
	if m.editor != nil {
		t.Fatal("successful edit left the editor open")
	}
	m, _ = press(m, "x")
	for range 3 {
		m, _ = press(m, "backspace")
	}
	m = typeText(m, "2h")
	if m.editor.duration() != "2h" {
		t.Fatal(m.editor.duration())
	}
	m, _ = press(m, "ctrl+s")
	body = decodeLine(t, waitLines(t, sent, 2)[1])
	if body["type"] != "grant.extend" || body["id"] != "g1" || body["duration"] != float64(2*3_600_000) {
		t.Fatalf("%#v", body)
	}
	if _, ok := body["match"]; ok {
		t.Fatalf("extend sent a pattern: %#v", body)
	}
}

func TestFromPendingSubmitsRequestIDAndNotContext(t *testing.T) {
	m, sent := windowClient(t)
	m.reqs = []event{{
		RequestID: 42, Argv: []string{"git", "status"}, Grantable: true,
		Profile: "work", Credentials: []string{"GH_TOKEN"},
		AWS: &awsID{Profile: "ops", AccountID: "123", RoleName: "ro"},
	}}
	m.selID = m.reqs[0].RequestID
	m, _ = press(m, "g")
	m, _ = press(m, "ctrl+s")
	body := decodeLine(t, waitLines(t, sent, 1)[0])
	if body["type"] != "grant.create" || body["requestId"] != float64(42) || body["match"] != "git status" || body["duration"] != "15m" {
		t.Fatalf("%#v", body)
	}
	for _, k := range []string{"profile", "creds", "awsProfile", "decision"} {
		if _, ok := body[k]; ok {
			t.Fatalf("from-pending sent %s: %#v", k, body)
		}
	}
}

func TestRevokeConfirm(t *testing.T) {
	m, sent := windowClient(t)
	m.tab = tabGrants
	m.grants = []grant{{ID: "ab12", Match: "ls"}}
	m, _ = press(m, "r")
	if m.confirmRevoke != "ab12" || len(sent()) != 0 || !strings.Contains(m.View(), "revoke ab12 (ls)?") {
		t.Fatalf("armed %q lines %q", m.confirmRevoke, sent())
	}
	for _, k := range []string{"n", "y", "q", "x", "tab"} {
		m, _ = press(m, k)
		if m.confirmRevoke != "ab12" || m.quitting || m.tab != tabGrants || len(sent()) != 0 {
			t.Fatalf("%s acted on the revoke prompt: armed %q quitting %v tab %d lines %q", k, m.confirmRevoke, m.quitting, m.tab, sent())
		}
	}
	m, _ = press(m, "esc")
	if m.confirmRevoke != "" || len(sent()) != 0 {
		t.Fatal("esc should cancel")
	}
	m, _ = press(m, "r")
	m, _ = press(m, "enter")
	body := decodeLine(t, waitLines(t, sent, 1)[0])
	if body["type"] != "grant.revoke" || body["id"] != "ab12" {
		t.Fatalf("%#v", body)
	}
	if _, ok := body["decision"]; ok {
		t.Fatalf("revoke sent a decision: %#v", body)
	}
	const warn = "revoked in memory; NOT persisted"
	m = step(m, grantResultMsg{OK: false, Error: warn})
	if m.flash != warn || !strings.Contains(m.View(), warn) {
		t.Fatalf("flash %q", m.flash)
	}
}

func TestGrantsRenderExpiryAndIndefinite(t *testing.T) {
	at := time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)
	pinClock(t, at)
	exp := at.Add(90 * time.Second).UnixMilli()
	line := `{"type":"grants","op":"list","grants":[` +
		`{"id":"a","match":"git status","expiresAt":null,"uses":2,"creds":["gh"],"profile":"work","awsProfile":"ops","awsAccountId":"123","awsRoleName":"ro"},` +
		`{"id":"b","match":"ls","expiresAt":` + jsonNum(exp) + `,"uses":0}]}`
	msg := decodeWire(line)
	if _, ok := msg.(addMsg); ok {
		t.Fatal("grants frame joined the queue")
	}
	broadcast := msg.(grantsBroadcastMsg)
	if broadcast.Grants[0].ExpiresAt != nil || grantExpiry(broadcast.Grants[0].ExpiresAt) != "indefinite" {
		t.Fatal("null expiresAt")
	}
	if grantExpiry(broadcast.Grants[1].ExpiresAt) != "1m30s" {
		t.Fatal(grantExpiry(broadcast.Grants[1].ExpiresAt))
	}
	m := quietModel(t)
	m.tab = tabGrants
	m = step(m, msg)
	if len(m.reqs) != 0 || len(m.grants) != 2 {
		t.Fatalf("reqs %d grants %d", len(m.reqs), len(m.grants))
	}
	m, _ = press(m, "j")
	view := m.View()
	for _, want := range []string{"indefinite", "1m30s", "uses 2", "3 Grants 2"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q in %s", want, view)
		}
	}
	for _, want := range []string{"Creds gh", "Profile work", "AWS ops 123 ro", "Scope all sessions", "Uses 2"} {
		if !strings.Contains(flatPane(m), want) {
			t.Fatalf("detail missing %q in %s", want, detailPane(m))
		}
	}
	m, _ = press(m, "enter")
	if !m.gdetail || !strings.Contains(m.View(), "expiry") || !strings.Contains(m.View(), "indefinite") {
		t.Fatal("details did not show expiry")
	}
}

func jsonNum(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestTabsAreNumberedInOrder(t *testing.T) {
	m := quietModel(t)
	if !strings.Contains(m.View(), "1 Approvals │ 2 Sessions │ 3 Grants │ 4 Activity │ 5 Mode") {
		t.Fatalf("tab bar:\n%s", m.View())
	}
	for i, want := range []int{tabApprovals, tabSessions, tabGrants, tabActivity, tabMode} {
		m, _ = press(m, string(rune('1'+i)))
		if m.tab != want {
			t.Fatalf("key %d -> tab %d, want %d", i+1, m.tab, want)
		}
	}
	m, _ = press(m, "tab")
	if m.tab != tabApprovals {
		t.Fatalf("tab wrapped to %d", m.tab)
	}
	m, _ = press(m, "shift+tab")
	if m.tab != tabMode {
		t.Fatalf("shift+tab wrapped to %d", m.tab)
	}
	m, _ = press(m, "6")
	m, _ = press(m, "0")
	if m.tab != tabMode {
		t.Fatalf("6 or 0 switched to %d", m.tab)
	}
}

func TestTabBarStylesActiveAndInactiveAndCounts(t *testing.T) {
	withColor(t)
	m := quietModel(t)
	m.reqs = []event{{RequestID: 1}, {RequestID: 2}}
	m.tab = tabGrants
	bar := m.tabBar()
	for _, want := range []string{
		tabOn.Underline(true).Render("3 Grants"),
		cDim.Render("1") + base.Render(" ") + ink.Render("Approvals"),
		cBadge.Render("2"),
	} {
		if !strings.Contains(bar, want) {
			t.Fatalf("missing %q in %q", want, bar)
		}
	}
	m.w = 60
	m.resize()
	narrow := stripANSI(m.tabBar())
	if strings.Contains(narrow, "Sessions") || !strings.Contains(narrow, "3 Grants") || !strings.Contains(narrow, "2") || lipgloss.Width(strings.TrimRight(narrow, " ")) > m.innerW() {
		t.Fatalf("compact bar %q", narrow)
	}
}

func TestDigitKeysAcrossEveryState(t *testing.T) {
	type state struct {
		name  string
		setup func(m model) model
		key   string
		check func(t *testing.T, m model)
	}
	revokeArmed := func(m model) model {
		m.tab = tabGrants
		m.grants = []grant{{ID: "g1", Match: "ls"}}
		m, _ = press(m, "r")
		return m
	}
	cases := []state{
		{"approvals, nothing armed", func(m model) model { return m }, "2", func(t *testing.T, m model) {
			if m.tab != tabSessions {
				t.Fatalf("tab %d", m.tab)
			}
		}},
		{"grants, revoke armed", revokeArmed, "1", func(t *testing.T, m model) {
			if m.tab != tabApprovals || m.confirmRevoke != "" {
				t.Fatalf("tab %d revoke %q", m.tab, m.confirmRevoke)
			}
		}},
		{"mode, normal prompt armed", func(m model) model {
			m.tab, m.modeName = tabMode, "lockdown"
			m, _ = press(m, "n")
			return m
		}, "1", func(t *testing.T, m model) {
			if m.tab != tabApprovals || m.modeArm || m.modeWant != "" {
				t.Fatalf("tab %d arm %v", m.tab, m.modeArm)
			}
		}},
		{"mode, bypass duration input", func(m model) model {
			m.tab = tabMode
			m, _ = press(m, "b")
			return m
		}, "2", func(t *testing.T, m model) {
			if m.tab != tabMode || !m.modeArm || m.modeInput.Value() != "15m2" {
				t.Fatalf("tab %d arm %v value %q", m.tab, m.modeArm, m.modeInput.Value())
			}
		}},
		{"grant editor, field focused", func(m model) model {
			m.reqs = []event{{RequestID: 1, Argv: []string{"ls"}, Grantable: true}}
			m.selID = 1
			m, _ = press(m, "g")
			return m
		}, "3", func(t *testing.T, m model) {
			if m.tab != tabApprovals || m.editor == nil || m.editor.pattern() != "ls3" {
				t.Fatalf("tab %d editor %v", m.tab, m.editor != nil)
			}
		}},
		{"approvals, Always armed", func(m model) model {
			m = step(m, addMsg{RequestID: 1, AllowAlwaysRule: "ls **"})
			m, _ = press(m, "A")
			return m
		}, "2", func(t *testing.T, m model) {
			if m.tab != tabSessions || m.armDecision != "" || m.armID != 0 {
				t.Fatalf("tab %d arm %q", m.tab, m.armDecision)
			}
		}},
		{"approvals, quit prompt", func(m model) model {
			m = step(m, addMsg{RequestID: 1})
			m, _ = press(m, "q")
			return m
		}, "5", func(t *testing.T, m model) {
			if m.tab != tabMode || m.confirmQuit {
				t.Fatalf("tab %d quit prompt %v", m.tab, m.confirmQuit)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := tc.setup(quietModel(t))
			m, _ = press(m, tc.key)
			tc.check(t, m)
		})
	}
}

func TestOverlayIgnoresDigits(t *testing.T) {
	m, sent := overlayClient(t)
	m = step(m, addMsg{RequestID: 1, Context: "a/b", AllowAlwaysRule: "x **"})
	m, _ = press(m, "A")
	for _, k := range []string{"1", "2", "3", "4", "5"} {
		m, _ = press(m, k)
	}
	if m.tab != tabApprovals || m.armDecision != "" || len(sent()) != 0 {
		t.Fatalf("a digit reached the overlay: tab %d arm %q lines %q", m.tab, m.armDecision, sent())
	}
}

func TestTabSwitchingLeavesTheEditorOnItsField(t *testing.T) {
	m := quietModel(t)
	m.reqs = []event{{RequestID: 1, Argv: []string{"ls"}, Grantable: true}}
	m.selID = 1
	m, _ = press(m, "g")
	m, _ = press(m, "tab")
	m, _ = press(m, "2")
	if m.tab != tabApprovals || m.editor == nil || m.editor.focus != 1 {
		t.Fatalf("tab %d focus %d editor %v", m.tab, m.editor.focus, m.editor != nil)
	}
}

func TestQueueApproveIsOneKeyAndEditorSwallowsIt(t *testing.T) {
	m, sent := windowClient(t)
	m.reqs = []event{{RequestID: 7, Action: "ls", Context: "repo", Argv: []string{"ls"}, Grantable: true}}
	m.selID = 7
	m, _ = press(m, "g")
	m, _ = press(m, "a")
	if len(m.reqs) != 1 || len(sent()) != 0 || m.editor.pattern() != "lsa" {
		t.Fatalf("a approved while editing: reqs %d lines %q pattern %q", len(m.reqs), sent(), m.editor.pattern())
	}
	m, _ = press(m, "esc")
	m, _ = press(m, "a")
	body := decodeLine(t, waitLines(t, sent, 1)[0])
	if body["decision"] != "approve" || body["id"] != float64(7) || len(m.reqs) != 0 {
		t.Fatalf("%#v reqs %d", body, len(m.reqs))
	}
}

func TestRetiredApproveDenyKeysOnlyFlash(t *testing.T) {
	for _, key := range []string{"y", "n"} {
		m, sent := windowClient(t)
		m = step(m, addMsg{RequestID: 7, Action: "ls"})
		m, _ = press(m, key)
		if len(sent()) != 0 || len(m.reqs) != 1 || m.flash != "approve is now a, deny is d" {
			t.Fatalf("%s: lines %q reqs %d flash %q", key, sent(), len(m.reqs), m.flash)
		}
	}
}

func TestDenyKeyDeniesAndAlwaysNeedsArmThenEnter(t *testing.T) {
	m, sent := windowClient(t)
	m = step(m, addMsg{RequestID: 7, Action: "ls", AllowAlwaysRule: "ls **"})
	m = step(m, addMsg{RequestID: 8, Action: "pwd", AllowAlwaysRule: "pwd **"})
	m, _ = press(m, "A")
	if len(sent()) != 0 || m.armDecision != "always" || m.armID != 7 {
		t.Fatalf("A did not just arm: lines %q arm %q/%d", sent(), m.armDecision, m.armID)
	}
	if !strings.Contains(m.View(), "Allow Always installs: ls **") || !strings.Contains(m.View(), "Enter confirm") {
		t.Fatalf("armed prompt missing:\n%s", m.View())
	}
	m, _ = press(m, "enter")
	if len(sent()) != 0 {
		t.Fatalf("enter inside the confirm gap decided: %q", sent())
	}
	m.armedAt = time.Now().Add(-time.Second)
	m, _ = press(m, "a")
	m, _ = press(m, "d")
	m, _ = press(m, "x")
	if len(sent()) != 0 || m.armDecision != "always" {
		t.Fatalf("a key other than Enter or Esc acted on the prompt: %q arm %q", sent(), m.armDecision)
	}
	m, _ = press(m, "enter")
	body := decodeLine(t, waitLines(t, sent, 1)[0])
	if body["decision"] != "always" || body["id"] != float64(7) || m.armDecision != "" {
		t.Fatalf("%#v", body)
	}
	m, _ = press(m, "d")
	body = decodeLine(t, waitLines(t, sent, 2)[1])
	if body["decision"] != "deny" || body["id"] != float64(8) {
		t.Fatalf("%#v", body)
	}
}

func TestEscCancelsArmedAlwaysAndRemovalOfItsRequestDisarms(t *testing.T) {
	m, sent := windowClient(t)
	m = step(m, addMsg{RequestID: 7, Action: "ls", AllowAlwaysRule: "ls **"})
	m = step(m, addMsg{RequestID: 8, Action: "pwd", AllowAlwaysRule: "pwd **"})
	m, _ = press(m, "A")
	m, _ = press(m, "esc")
	if m.armDecision != "" || len(sent()) != 0 {
		t.Fatalf("esc left the prompt armed")
	}
	m, _ = press(m, "A")
	m = step(m, removeMsg{id: 7, by: "web"})
	m.armedAt = time.Now().Add(-time.Second)
	m, _ = press(m, "enter")
	if m.armDecision != "" || len(sent()) != 0 || len(m.reqs) != 1 {
		t.Fatalf("always transferred to #8: %q", sent())
	}
}

func TestAlwaysNeverFallsThroughToApproveOrDeny(t *testing.T) {
	cases := map[string]event{
		"root":  {RequestID: 7, Action: "systemctl", Root: true, AllowAlwaysNote: "a root command is not allowlisted"},
		"creds": {RequestID: 7, Action: "npm publish", Credentials: []string{"NPM_TOKEN"}, AllowAlwaysNote: "Allow Always isn't available for a credentialed command; approve once or create a grant"},
		"aws":   {RequestID: 7, Action: "aws s3 ls", AWS: &awsID{Profile: "p"}, AllowAlwaysNote: "Allow Always isn't available for this command; approve once or create a grant"},
	}
	for name, ev := range cases {
		m, sent := windowClient(t)
		m = step(m, addMsg(ev))
		m, _ = press(m, "A")
		if m.armDecision != "" || len(sent()) != 0 || len(m.reqs) != 1 || !strings.Contains(m.flash, "refused") && !strings.Contains(m.flash, "root") {
			t.Fatalf("%s: A armed or decided: lines %q arm %q flash %q", name, sent(), m.armDecision, m.flash)
		}
		m.armID, m.armDecision, m.armedAt = 7, "always", time.Now().Add(-time.Second)
		m, _ = press(m, "enter")
		if len(sent()) != 0 || len(m.reqs) != 1 {
			t.Fatalf("%s: a forced armed state still decided: %q", name, sent())
		}
	}
}

func TestModeBypassConfirmsAndLockdownDoesNot(t *testing.T) {
	m, sent := windowClient(t)
	m.tab = tabMode
	m, _ = press(m, "l")
	body := decodeLine(t, waitLines(t, sent, 1)[0])
	if body["type"] != "mode.set" || body["mode"] != "lockdown" {
		t.Fatalf("%#v", body)
	}
	if _, ok := body["duration"]; ok {
		t.Fatalf("lockdown carried a duration: %#v", body)
	}

	m, _ = press(m, "b")
	if len(sent()) != 1 || !m.modeArm || !strings.Contains(m.View(), "15m") {
		t.Fatalf("bypass armed early lines %d arm %v", len(sent()), m.modeArm)
	}
	m.modeInput.SetValue("7d")
	m, _ = press(m, "esc")
	m, _ = press(m, "b")
	if m.modeInput.Value() != "15m" || len(sent()) != 1 {
		t.Fatalf("bypass remembered %q", m.modeInput.Value())
	}
	m, _ = press(m, "y")
	if len(sent()) != 1 || !m.modeArm || m.modeInput.Value() != "15my" {
		t.Fatalf("y confirmed bypass or was swallowed: lines %d arm %v value %q", len(sent()), m.modeArm, m.modeInput.Value())
	}
	m, _ = press(m, "backspace")
	m, _ = press(m, "enter")
	body = decodeLine(t, waitLines(t, sent, 2)[1])
	if body["mode"] != "bypass" || body["duration"] != "15m" {
		t.Fatalf("%#v", body)
	}

	m, _ = press(m, "b")
	m.modeInput.SetValue("indefinite")
	m, _ = press(m, "enter")
	body = decodeLine(t, waitLines(t, sent, 3)[2])
	if body["mode"] != "bypass" || body["duration"] != "indefinite" {
		t.Fatalf("indefinite was rewritten: %#v", body)
	}
	const refused = "bypass needs a finite duration: 15m, 1h, 8h, until-midnight, or a positive integer of milliseconds"
	ok := false
	m.modeName = "normal"
	m = step(m, modeStatusMsg{OK: &ok, Error: refused})
	if m.flash != refused || m.modeName != "normal" || !strings.Contains(m.View(), refused) {
		t.Fatalf("flash %q mode %q", m.flash, m.modeName)
	}

	m, _ = press(m, "n")
	body = decodeLine(t, waitLines(t, sent, 4)[3])
	if body["mode"] != "normal" {
		t.Fatalf("%#v", body)
	}
	if _, ok := body["duration"]; ok {
		t.Fatalf("normal carried a duration: %#v", body)
	}

	m.modeName = "lockdown"
	if !strings.Contains(m.View(), "back to policy (Enter to confirm)") {
		t.Fatalf("lockdown hint: %s", m.View())
	}
	m, _ = press(m, "n")
	if len(sent()) != 4 || !m.modeArm || m.modeWant != "normal" || !strings.Contains(m.View(), "set normal?") {
		t.Fatalf("lockdown n sent or did not arm: lines %d arm %v want %q", len(sent()), m.modeArm, m.modeWant)
	}
	if strings.Contains(m.View(), "bypass for") {
		t.Fatal("normal confirm showed a duration")
	}
	for _, k := range []string{"x", "y", "n"} {
		m, _ = press(m, k)
		if len(sent()) != 4 || !m.modeArm || m.modeWant != "normal" {
			t.Fatalf("%s sent normal or dropped the prompt", k)
		}
	}
	m, _ = press(m, "enter")
	body = decodeLine(t, waitLines(t, sent, 5)[4])
	if body["type"] != "mode.set" || body["mode"] != "normal" {
		t.Fatalf("%#v", body)
	}
	if _, ok := body["duration"]; ok {
		t.Fatalf("normal confirm carried a duration: %#v", body)
	}

	m.modeName = "bypass"
	m, _ = press(m, "n")
	if len(sent()) != 5 || !m.modeArm || !strings.Contains(m.View(), "set normal?") {
		t.Fatal("leaving bypass did not confirm")
	}
	m, _ = press(m, "enter")
	body = decodeLine(t, waitLines(t, sent, 6)[5])
	if body["mode"] != "normal" {
		t.Fatalf("%#v", body)
	}

	m.modeName = ""
	m, _ = press(m, "n")
	if len(sent()) != 6 || !m.modeArm || m.modeWant != "normal" {
		t.Fatal("unknown mode went to normal without confirm")
	}
	m, _ = press(m, "esc")
	if len(sent()) != 6 || m.modeArm {
		t.Fatal("esc confirmed normal")
	}
	m, _ = press(m, "n")
	m, _ = press(m, "1")
	if m.modeArm || m.modeWant != "" || len(sent()) != 6 || m.tab != tabApprovals {
		t.Fatal("a digit confirmed normal, or did not cancel it and switch tab")
	}
}

func TestFullWindowSubscribesAndOverlayDoesNot(t *testing.T) {
	m, sent := windowClient(t)
	m = step(m, connMsg{conn: m.conn})
	lines := waitLines(t, sent, 3)
	for i, want := range []string{"grant.subscribe", "activity.subscribe", "mode.subscribe"} {
		body := decodeLine(t, lines[i])
		if body["type"] != want {
			t.Fatalf("line %d: %#v", i, body)
		}
	}

	m, sent = windowClient(t)
	m.overlay = true
	m = step(m, connMsg{conn: m.conn})
	time.Sleep(40 * time.Millisecond)
	if got := sent(); len(got) != 0 {
		t.Fatalf("overlay subscribed: %q", got)
	}
}

func TestOneDarkPalette(t *testing.T) {
	want := map[lipgloss.Color]string{
		colBg:      "#282c34",
		colSurface: "#21252b",
		colInk:     "#abb2bf",
		colInk3:    "#5c6370",
		colAccent:  "#61afef",
		colPass:    "#98c379",
		colFail:    "#e06c75",
		colPending: "#e5c07b",
		colRunning: "#56b6c2",
		colLine:    "#3e4451",
	}
	for got, hex := range want {
		if got != lipgloss.Color(hex) {
			t.Fatalf("%s != %s", got, hex)
		}
	}
	if ctxPalette[2] != "#c678dd" || colBadge != "#d19a66" {
		t.Fatal(ctxPalette)
	}
}

func TestFieldEchoesTypedStars(t *testing.T) {
	f := newField(32)
	f.Focus()
	f.SetValue("")
	next, _ := f.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a*b")})
	if next.Value() != "a*b" || !strings.Contains(next.View(), "a*b") {
		t.Fatalf("value %q view %q", next.Value(), next.View())
	}
}

func TestSetExpiryShowsBeforeAndAfter(t *testing.T) {
	at := time.Date(2026, 10, 16, 22, 0, 0, 0, time.Local)
	pinClock(t, at)
	left := at.Add(7*time.Hour + 50*time.Minute).UnixMilli()
	past := at.Add(-time.Minute).UnixMilli()
	m, sent := windowClient(t)
	m.tab = tabGrants
	m.grants = []grant{{ID: "g1", Match: "ls", ExpiresAt: &left}, {ID: "g2", Match: "pwd"}, {ID: "g3", Match: "id", ExpiresAt: &past}}
	if !strings.Contains(m.View(), "x set expiry") || strings.Contains(m.View(), "extend") {
		t.Fatalf("hint:\n%s", m.View())
	}
	m, _ = press(m, "x")
	if !strings.Contains(m.View(), "set expiry g1") || strings.Contains(m.View(), "extend") {
		t.Fatalf("title:\n%s", m.View())
	}
	cases := []struct{ duration, want string }{
		{"15m", "now 7h50m left → 15m from now (shorter)"},
		{"8h", "now 7h50m left → 8h from now"},
		{"indefinite", "now 7h50m left → indefinite"},
		{"until-midnight", "now 7h50m left → until midnight (shorter)"},
		{"2d", "now 7h50m left → 2d from now"},
		{"soon", "now 7h50m left → not a valid duration"},
	}
	for _, tc := range cases {
		m.editor.inputs[fieldDuration].SetValue(tc.duration)
		view := m.View()
		if !strings.Contains(view, tc.want) {
			t.Fatalf("%s: want %q in\n%s", tc.duration, tc.want, view)
		}
		if shorter := strings.Contains(view, "(shorter)"); shorter != strings.Contains(tc.want, "(shorter)") {
			t.Fatalf("%s: (shorter) shown=%v, want %q in\n%s", tc.duration, shorter, tc.want, view)
		}
	}
	withColor(t)
	m.editor.inputs[fieldDuration].SetValue("15m")
	if !strings.Contains(m.View(), cYellow.Render("(shorter)")) {
		t.Fatalf("(shorter) is not pending yellow:\n%s", m.View())
	}
	m, _ = press(m, "ctrl+s")
	body := decodeLine(t, waitLines(t, sent, 1)[0])
	if body["type"] != "grant.extend" || body["id"] != "g1" || body["duration"] != "15m" {
		t.Fatalf("wire changed: %#v", body)
	}

	m = step(m, grantResultMsg{Ref: m.editor.ref, OK: true})
	m, _ = press(m, "j")
	m, _ = press(m, "x")
	if !strings.Contains(stripANSI(m.View()), "now indefinite → 15m from now (shorter)") {
		t.Fatalf("indefinite grant:\n%s", m.View())
	}
	m, _ = press(m, "esc")
	m, _ = press(m, "j")
	m, _ = press(m, "x")
	if !strings.Contains(stripANSI(m.View()), "now expired → 15m from now") || strings.Contains(m.View(), "(shorter)") {
		t.Fatalf("expired grant:\n%s", m.View())
	}
}

func TestEditSummaryAndWildcardCallout(t *testing.T) {
	m := quietModel(t)
	m.tab = tabGrants
	m.grants = []grant{{
		ID: "g1", Match: "git status", Creds: []string{"GH_TOKEN"}, Profile: "work", Note: "n",
		Session: grantSession{Pinned: true, PID: 40, Starttime: 9, Label: "abcd1234"},
	}}
	m, _ = press(m, "e")
	body, warn := m.editor.summaryText()
	want := "Auto-approve `git status` from session abcd1234 with GH_TOKEN, profile work, no AWS, expiry unchanged."
	if body != want || warn != "" {
		t.Fatalf("body %q warn %q", body, warn)
	}
	if !strings.Contains(flatPane(m), want) {
		t.Fatalf("summary not rendered:\n%s", m.View())
	}
	m.editor.inputs[fieldPattern].SetValue("git **")
	body, warn = m.editor.summaryText()
	if warn != "`**` matches every remaining argument" || !strings.Contains(body, "`git **`") || strings.Contains(body, "for 15m") {
		t.Fatalf("body %q warn %q", body, warn)
	}
	withColor(t)
	if !strings.Contains(m.View(), cYellow.Render("`**` matches every remaining argument")) {
		t.Fatalf("callout missing:\n%s", m.View())
	}
	if b, w := (&editor{kind: kindExtend}).summaryText(); b != "" || w != "" {
		t.Fatalf("set expiry has no grant summary: %q %q", b, w)
	}
}

func TestContextPaletteNeverUsesStatusColors(t *testing.T) {
	status := map[string]string{string(colFail): "fail", string(colPending): "pending", string(colPass): "pass"}
	for _, c := range ctxPalette {
		if name, bad := status[c]; bad {
			t.Fatalf("ctxPalette contains the %s color %s", name, c)
		}
	}
	for _, repo := range []string{"globex/admin", "natevick/the-broker", "a/b", "x/y", "initech/z", "mismatch/repo"} {
		fg := ctxStyle(repo).GetForeground()
		for hex, name := range status {
			if fg == lipgloss.Color(hex) {
				t.Fatalf("%s renders in the %s color", repo, name)
			}
		}
	}
}

func TestSetExpiryRejectsInvalidDurationsLocally(t *testing.T) {
	left := time.Now().Add(time.Hour).UnixMilli()
	for _, bad := range []string{"0m", "0", "0s", "99999999999999d", "9999999999999999", "-5m", "soon", "", "  "} {
		m, sent := windowClient(t)
		m.tab = tabGrants
		m.grants = []grant{{ID: "g1", Match: "ls", ExpiresAt: &left}}
		m, _ = press(m, "x")
		m.editor.inputs[fieldDuration].SetValue(bad)
		if !strings.Contains(m.View(), "not a valid duration") {
			t.Fatalf("%q: no warning:\n%s", bad, m.View())
		}
		m, _ = press(m, "ctrl+s")
		time.Sleep(20 * time.Millisecond)
		if len(sent()) != 0 || m.editor == nil || m.editor.err != "not a valid duration" {
			t.Fatalf("%q: submitted or lost the error: %q err %q", bad, sent(), m.editor.err)
		}
	}
	for _, good := range []string{"15m", "1h", "8h", "2d", "45", "indefinite", "until-midnight"} {
		m, _ := windowClient(t)
		m.tab = tabGrants
		m.grants = []grant{{ID: "g1", Match: "ls", ExpiresAt: &left}}
		m, _ = press(m, "x")
		m.editor.inputs[fieldDuration].SetValue(good)
		if strings.Contains(m.View(), "not a valid duration") {
			t.Fatalf("%q was rejected", good)
		}
	}
}

func TestEnterInTheGrantEditorNeverSubmitsFromAField(t *testing.T) {
	c := newClockAt(t)
	m, sent := windowClient(t)
	m = step(m, addMsg{RequestID: 41, Argv: []string{"git", "status"}, Grantable: true})
	c.advance(t, guardFor+time.Millisecond)
	m, _ = pressNow(m, "g")
	if m.editor == nil {
		t.Fatal("editor did not open")
	}
	if !strings.Contains(m.View(), "enter next field") || !strings.Contains(m.View(), "ctrl+s submit") {
		t.Fatalf("hints:\n%s", m.View())
	}
	m, _ = pressNow(m, "enter")
	time.Sleep(30 * time.Millisecond)
	if len(sent()) != 0 || len(m.reqs) != 1 || m.editor == nil || m.editor.focus != 1 {
		t.Fatalf("g then Enter submitted a grant+approve or did not advance: lines %q focus %d", sent(), m.editor.focus)
	}
	for range 2 {
		m, _ = pressNow(m, "enter")
	}
	if !m.editor.onSubmit() || len(sent()) != 0 {
		t.Fatalf("Enter did not walk to the submit button: focus %d lines %q", m.editor.focus, sent())
	}
	if !strings.Contains(m.View(), "enter submit") {
		t.Fatalf("hint on the button:\n%s", m.View())
	}
	m, _ = pressNow(m, "x")
	if m.editor.pattern() != "git status" || len(sent()) != 0 {
		t.Fatalf("typing on the button changed a field: %q", m.editor.pattern())
	}
	m, _ = pressNow(m, "enter")
	body := decodeLine(t, waitLines(t, sent, 1)[0])
	if body["type"] != "grant.create" || body["requestId"] != float64(41) {
		t.Fatalf("%#v", body)
	}
}

func TestCtrlSSubmitsFromAnyFieldAndTabReachesTheButton(t *testing.T) {
	m, sent := windowClient(t)
	m.tab = tabGrants
	m, _ = press(m, "c")
	m = typeText(m, "ls")
	m, _ = press(m, "tab")
	for range len(m.editor.fields) - 1 {
		m, _ = press(m, "tab")
	}
	if !m.editor.onSubmit() {
		t.Fatalf("tab never reached the button: focus %d", m.editor.focus)
	}
	m, _ = press(m, "tab")
	if m.editor.focus != 0 {
		t.Fatalf("tab did not wrap to the first field: %d", m.editor.focus)
	}
	m, _ = press(m, "shift+tab")
	if !m.editor.onSubmit() {
		t.Fatal("shift+tab did not go back to the button")
	}
	m, _ = press(m, "tab")
	m, _ = press(m, "ctrl+s")
	body := decodeLine(t, waitLines(t, sent, 1)[0])
	if body["type"] != "grant.create" || body["match"] != "ls" {
		t.Fatalf("%#v", body)
	}
}

func TestPatternPrefillMatchesTheBrokerFixture(t *testing.T) {
	raw, err := os.ReadFile("../test/fixtures/grant-prefill.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name    string   `json:"name"`
		Argv    []string `json:"argv"`
		Pattern string   `json:"pattern"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("fixture: %v", err)
	}
	for _, tc := range cases {
		if got, note := patternPrefill(tc.Argv); got != tc.Pattern || note != "" {
			t.Errorf("%s: %q note %q, want %q", tc.Name, got, note, tc.Pattern)
		}
	}
}
