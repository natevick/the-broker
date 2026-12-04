package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

func withColor(t *testing.T) {
	t.Helper()
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(prev) })
}

func TestGrantSummaryLiveText(t *testing.T) {
	withColor(t)
	m, _ := windowClient(t)
	m.reqs = []event{{
		RequestID: 41, Grantable: true,
		Argv:        []string{"git", "-C", "/srv/agent/repo", "push", "origin", "agent/feature"},
		Credentials: []string{"GH_TOKEN"},
		Profile:     "personal",
		Session:     &approvalSession{ID: "agent-main", Status: "verified", HerdrPane: "P665"},
	}}
	m.selID = m.reqs[0].RequestID
	m, _ = press(m, "g")
	body, warn := m.editor.summaryText()
	want := "Auto-approve `git -C /srv/agent/repo push origin agent/feature` from this session agent-main with GH_TOKEN, profile personal, no AWS, for 15m. Then approve #41."
	if body != want || warn != "" {
		t.Fatalf("body %q warn %q", body, warn)
	}
	view := flatPane(m)
	summaryAt := strings.Index(view, "Auto-approve `")
	approveAt := strings.Index(view, "Then approve #41.")
	buttonAt := strings.Index(view, "Grant + approve")
	if summaryAt < 0 || approveAt < summaryAt || buttonAt < approveAt {
		t.Fatalf("summary not above the button:\n%s", view)
	}
	if m.editor.duration() != "15m" {
		t.Fatalf("duration %q", m.editor.duration())
	}

	for range 3 {
		m, _ = press(m, "tab")
	}
	m, _ = press(m, "right")
	body, _ = m.editor.summaryText()
	if !strings.Contains(body, "from all sessions ") || strings.Contains(body, "this session") {
		t.Fatalf("scope did not recompute: %q", body)
	}

	m.editor.inputs[fieldDuration].SetValue("indefinite")
	body, _ = m.editor.summaryText()
	if !strings.Contains(body, "until revoked.") || strings.Contains(body, "for 15m") || strings.Contains(body, "for indefinite") {
		t.Fatalf("duration phrase: %q", body)
	}
	if !strings.Contains(flatPane(m), "until revoked.") {
		t.Fatalf("view did not recompute:\n%s", m.View())
	}

	m.editor.inputs[fieldPattern].SetValue("git push *")
	body, warn = m.editor.summaryText()
	if warn != "`*` (token 3) matches any one argument" || !strings.Contains(body, "`git push *`") {
		t.Fatalf("body %q warn %q", body, warn)
	}
	if !strings.Contains(m.View(), cYellow.Render("`*` (token 3) matches any one argument")) {
		t.Fatalf("wildcard callout is not flake:\n%s", m.View())
	}
	m.editor.inputs[fieldPattern].SetValue("git **")
	_, warn = m.editor.summaryText()
	if warn != "`**` matches every remaining argument" {
		t.Fatalf("** warn %q", warn)
	}
}

func TestGrantSummaryUsesPendingContextAndSanitizes(t *testing.T) {
	m := quietModel(t)
	dirty := "\u202e\u001b\u007f"
	m.reqs = []event{{
		RequestID: 9, Grantable: true,
		Argv:        []string{"echo", "hi"},
		Credentials: []string{"GH" + dirty + "_TOKEN"},
		Profile:     "per" + dirty + "sonal",
		AWS:         &awsID{Profile: "ops" + dirty, AccountID: "123", RoleName: "ro"},
		Session:     &approvalSession{ID: "abcd" + dirty + "1234", Status: "mismatch"},
	}}
	m.selID = m.reqs[0].RequestID
	m, _ = press(m, "g")
	body, warn := m.editor.summaryText()
	if warn != "" {
		t.Fatal(warn)
	}
	want := "Auto-approve `echo hi` from this session abcd1234 ID mismatch with GH_TOKEN, profile personal, AWS ops 123 ro, for 15m. Then approve #9."
	if body != want {
		t.Fatalf("%q", body)
	}
	assertNoTerminalControls(t, m.View())

	m.editor = nil
	m.tab = tabGrants
	m, _ = press(m, "c")
	body, warn = m.editor.summaryText()
	if warn != "" || strings.Contains(body, "Then approve") {
		t.Fatal("direct create claimed an approval")
	}
	m.editor.inputs[fieldPattern].SetValue("ls")
	m.editor.inputs[fieldProfile].SetValue(" work ")
	m.editor.inputs[fieldCreds].SetValue("A, B")
	m.editor.inputs[fieldAWS].SetValue(" ops ")
	body, _ = m.editor.summaryText()
	if body != "Auto-approve `ls` from all sessions with A, B, profile work, AWS ops, for 15m." {
		t.Fatalf("%q", body)
	}
}

func TestGrantCreateApprovesOnlyAfterSuccess(t *testing.T) {
	m, sent := windowClient(t)
	m.reqs = []event{{RequestID: 41, Argv: []string{"git", "status"}, Grantable: true, Session: verifiedSession()}}
	m.selID = m.reqs[0].RequestID
	m, _ = press(m, "g")
	before := len(sent())
	m, _ = press(m, "ctrl+s")
	lines := waitLines(t, sent, before+1)
	if len(lines) != before+1 {
		t.Fatalf("wrote %q", lines)
	}
	body := decodeLine(t, lines[len(lines)-1])
	if body["type"] != "grant.create" || body["requestId"] != float64(41) || body["decision"] != nil {
		t.Fatalf("%#v", body)
	}
	if _, ok := body["decision"]; ok {
		t.Fatalf("approve was sent with create: %#v", body)
	}
	if len(m.reqs) != 1 || m.reqs[0].RequestID != 41 {
		t.Fatal("request left the queue before create finished")
	}

	errText := "pattern would allow-list bypass canaries: sudo"
	m = step(m, grantResultMsg{Ref: m.editor.ref, OK: false, Error: errText})
	if m.editor == nil || len(m.reqs) != 1 || m.editor.err != errText || m.flash != "" || !strings.Contains(m.View(), errText) {
		t.Fatalf("err %q flash %q editor %v reqs %d", m.editor.err, m.flash, m.editor != nil, len(m.reqs))
	}
	if got := sent(); len(got) != before+1 {
		t.Fatalf("failure wrote another line: %q", got)
	}

	m = step(m, grantResultMsg{Ref: m.editor.ref, OK: true})
	if m.editor != nil || len(m.reqs) != 1 {
		t.Fatalf("editor %v reqs %d", m.editor != nil, len(m.reqs))
	}
	got := sent()
	if len(got) != before+1 {
		t.Fatalf("success wrote an approve: %q", got)
	}
	for _, line := range got {
		if strings.Contains(line, `"decision"`) {
			t.Fatalf("decision on the socket: %s", line)
		}
	}
}

func TestCountdownMath(t *testing.T) {
	const width = 12
	const window int64 = 180_000
	start := int64(1_000_000)
	if countdownFilled(start, start+window, window, width) != width {
		t.Fatalf("full %d", countdownFilled(start, start+window, window, width))
	}
	if countdownFilled(start+window/2, start+window, window, width) != width/2 {
		t.Fatalf("half %d", countdownFilled(start+window/2, start+window, window, width))
	}
	if countdownFilled(start+window, start+window, window, width) != 0 || countdownFilled(start+window+5, start+window, window, width) != 0 {
		t.Fatal("drained")
	}
	if countdownFilled(start, start+window, 0, width) != 0 || countdownFilled(start, 0, window, width) != 0 {
		t.Fatal("missing window")
	}
	if countdownFilled(start-1000, start+window, window, width) != width {
		t.Fatal("did not clamp to a full bar")
	}
}

func TestApprovalCardRendersSanitizedGrid(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	pinClock(t, now)
	dirty := "\u202e\u001b\u007f"
	exp := now.Add(90 * time.Second).UnixMilli()
	m, _ := windowClient(t)
	m.reqs = []event{{
		RequestID: 41, Grantable: true,
		Action:      "git push " + dirty,
		Profile:     "personal" + dirty,
		Credentials: []string{"GH_TOKEN" + dirty},
		AWS:         &awsID{Profile: "ops" + dirty, AccountID: "123", RoleName: "ro" + dirty},
		Cwd:         "/srv/repo" + dirty,
		Reason:      "ship" + dirty,
		ExpiresAt:   exp,
		TimeoutMs:   180_000,
		Session:     &approvalSession{ID: "abcd1234" + dirty, Status: "verified", HerdrPane: "w1:p1"},
	}}
	m.selID = m.reqs[0].RequestID
	m.resize()
	rows := detailFields(m.reqs[0], "")
	wantLabels := []string{"Session", "Profile", "Creds", "AWS", "Role", "Timeout", "Always", "Reason"}
	if len(rows) != len(wantLabels) {
		t.Fatalf("%d rows", len(rows))
	}
	for i, label := range wantLabels {
		if rows[i].Label != label {
			t.Fatalf("label %d %q", i, rows[i].Label)
		}
	}
	if rows[0].Value != "abcd1234 ✓ verified · pane w1:p1 (claimed)" || rows[0].Tone != "pass" {
		t.Fatalf("session %#v", rows[0])
	}
	if rows[1].Value != "personal" || rows[2].Value != "GH_TOKEN" {
		t.Fatalf("profile %q creds %q", rows[1].Value, rows[2].Value)
	}
	if rows[3].Value != "ops 123 · STS not minted" || rows[4].Value != "ro" {
		t.Fatalf("aws %q role %q", rows[3].Value, rows[4].Value)
	}
	if rows[5].Value != "3m" || rows[7].Value != "ship" {
		t.Fatalf("timeout %q reason %q", rows[5].Value, rows[7].Value)
	}
	plain := m.View()
	assertNoTerminalControls(t, plain)
	for _, label := range wantLabels {
		if !strings.Contains(plain, label) {
			t.Fatalf("view missing %s\n%s", label, plain)
		}
	}
	for _, hint := range []string{"a approve", "d deny", "A always", "g grant"} {
		if !strings.Contains(plain, hint) {
			t.Fatalf("hint %q missing:\n%s", hint, plain)
		}
	}
	withColor(t)
	view := m.View()
	if !strings.Contains(view, cGreen.Render(rows[0].Value)) || !strings.Contains(view, cYellow.Render("1m30s")) {
		t.Fatalf("card colors missing:\n%s", view)
	}

	bad := m.reqs[0]
	bad.Session = &approvalSession{ID: "abcd1234", Status: "mismatch"}
	if row := detailFields(bad, "")[0]; row.Tone != "fail" || row.Value != "abcd1234 ✗ ID mismatch" {
		t.Fatalf("mismatch %#v", row)
	}
	bad.Session = &approvalSession{Status: "unverified", ID: "abcd1234", HerdrPane: "p-9"}
	if row := detailFields(bad, "")[0]; row.Tone != "flake" || row.Value != "unverified · pane p-9 (claimed)" {
		t.Fatalf("unverified %#v", row)
	}
	minted := bad
	minted.AWS = &awsID{Profile: "ops", AccountID: "123", RoleName: "ro", STSMinted: true}
	if got := detailFields(minted, "")[3].Value; got != "ops 123 · STS minted" {
		t.Fatalf("minted %q", got)
	}
	minted.AWS = nil
	for _, row := range detailFields(minted, "") {
		if row.Label == "AWS" || row.Label == "Role" {
			t.Fatalf("a request with no AWS identity still shows %q", row.Label)
		}
	}

	wire := decodeWire(`{"type":"add","requestId":3,"action":"ls","timeoutMs":180000,"expiresAt":1,"aws":{"profile":"ops","accountId":"1","roleName":"ro","stsMinted":false}}`)
	ev, ok := wire.(addMsg)
	if !ok || ev.TimeoutMs != 180000 || ev.AWS == nil || ev.AWS.STSMinted || ev.AWS.RoleName != "ro" {
		t.Fatalf("%#v", wire)
	}
}

func TestApprovalCardKeepsConsentFields(t *testing.T) {
	lipgloss.SetColorProfile(termenv.Ascii)
	t.Cleanup(func() { lipgloss.SetColorProfile(termenv.Ascii) })
	now := time.Unix(1_700_000_000, 0)
	pinClock(t, now)
	role := "AWSReservedSSO_AdministratorAccess_0123456789abcdef"
	reason := "a long reason that explains in detail why the agent wants to run this deployment command right now please"
	creds := []string{"GITHUB_TOKEN_FOR_THE_RELEASE_PIPELINE", "NPM_PUBLISH_TOKEN_ORG_WIDE", "PROD_DATABASE_ADMIN_PASSWORD"}
	ev := event{
		RequestID: 9, Grantable: true, Action: "deploy", Argv: []string{"deploy"}, Profile: "work",
		Credentials: creds,
		AWS:         &awsID{Profile: "ops-prod", AccountID: "123456789012", RoleName: role},
		Reason:      reason,
		ExpiresAt:   now.Add(time.Minute).UnixMilli(), TimeoutMs: 180000,
	}
	for _, width := range []int{100, 60} {
		m := quietModel(t)
		m.w, m.h = width, 40
		m.reqs = []event{ev}
		m.selID = m.reqs[0].RequestID
		m.resize()
		v := m.View()
		// The frame's border sits between wrapped lines, so a sentence is
		// checked after the box drawing is turned into spaces.
		flat := strings.Join(strings.Fields(boxToSpace(v)), " ")
		for _, want := range append(append([]string{}, creds...), role, "STS not minted", "0123456789abcdef") {
			if !strings.Contains(v, want) {
				t.Errorf("width %d missing %q\n%s", width, want, v)
			}
		}
		if !strings.Contains(flat, reason) || !strings.Contains(v, "right now please") {
			t.Errorf("width %d reason is not fully visible\n%s", width, v)
		}
	}

	// A role wider than the row is clipped from the left. The tail stays.
	long := strings.Repeat("P", 40) + "TAIL_ROLE_UNIQUE"
	narrow := renderFieldGrid([]fieldRow{{Label: "Role", Value: long, Tone: "ink", Role: true}}, 30)
	if !strings.Contains(narrow, "TAIL_ROLE_UNIQUE") || strings.Contains(narrow, strings.Repeat("P", 20)) {
		t.Fatalf("role clip %q", narrow)
	}
	if !strings.HasPrefix(strings.TrimSpace(stripANSI(narrow)), "…") && !strings.Contains(narrow, "…") {
		t.Fatalf("role was not left-clipped: %q", narrow)
	}

	tight := quietModel(t)
	tight.w, tight.h = 100, 24
	tight.reqs = []event{ev}
	tight.selID = tight.reqs[0].RequestID
	tight.resize()
	tight.vp.GotoTop()
	if tight.vp.AtBottom() || tight.commandCut() {
		t.Fatalf("a card taller than the window must scroll with the command in view: height %d bottom %v", tight.vp.Height, tight.vp.AtBottom())
	}
}

func boxToSpace(s string) string {
	return strings.NewReplacer("│", " ", "┌", " ", "┐", " ", "└", " ", "┘", " ", "─", " ").Replace(stripANSI(s))
}

func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			i += 2
			for i < len(s) && s[i] != 'm' {
				i++
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func activityLine(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestActivityDecisionLines(t *testing.T) {
	dirty := "\u202e\u001b\u007f"
	cases := []struct {
		name string
		line any
		dec  string
		tone string
		tail string
	}{
		{"policy allow", map[string]any{"action": "ls", "decision": "allow", "decisionReason": "Allowed by policy rule"}, "Allowed by policy rule", "pass", ""},
		{"policy deny", map[string]any{"action": "rm", "decision": "deny", "decisionReason": "Denied by policy rule"}, "Denied by policy rule", "fail", ""},
		{"auto read", map[string]any{"action": "git status", "decision": "allow", "decisionReason": "auto-approved read: git status"}, "auto · read — git status", "pass", ""},
		{"auto read text on a refusal is not the label", map[string]any{"action": "git status", "decision": "deny", "decisionReason": "auto-approved read: git status"}, "Refused: auto-approved read: git status", "fail", ""},
		{"nate", map[string]any{"action": "git push", "decision": "allow", "decisionReason": "Approved by the operator", "profile": "personal", "reason": "ship"}, "Approved by the operator · personal — ship", "pass", ""},
		{"allowlisted", map[string]any{"action": "git push", "decision": "allow", "decisionReason": "Approved by the operator + allowlisted git push", "profile": "personal"}, "Approved by the operator · personal + allowlisted git push", "pass", ""},
		{"allowlisted with reason", map[string]any{"action": "git push", "decision": "allow", "decisionReason": "Approved by the operator + allowlisted git push origin main", "reason": "ship it"}, "Approved by the operator — ship it + allowlisted git push origin main", "pass", ""},
		{"denied", map[string]any{"action": "git push", "decision": "denied", "decisionReason": "Denied by the operator", "profile": "personal", "reason": "no"}, "Denied by the operator · personal — no", "fail", ""},
		{"timeout", map[string]any{"action": "id", "decision": "timeout", "decisionReason": "No response within timeout"}, "Refused: No response within timeout", "fail", ""},
		{"already refused", map[string]any{"action": "id", "decision": "deny", "decisionReason": "Refused: boundary"}, "Refused: boundary", "fail", ""},
		{"cwd", map[string]any{"action": "ls", "decision": "deny", "decisionReason": "caller cwd refused"}, "Refused: caller cwd refused", "fail", ""},
		{"grant", map[string]any{"action": "grant create: git push", "decision": "grant-create", "grantId": "g7", "decisionReason": "g7 expires never uses 0 · session abcd1234 - ship it"}, "Grant #g7 (session abcd1234) — ship it", "phos", ""},
		{"grant all", map[string]any{"action": "grant create: ls", "decision": "grant-create", "grantId": "g1", "decisionReason": "g1 expires never uses 0 · all sessions"}, "Grant #g1 (all sessions)", "phos", ""},
		{"grant note dash", map[string]any{"action": "grant create: ls", "decision": "grant-create", "grantId": "g7", "decisionReason": "g7 expires never uses 0 · session ended - ship - it"}, "Grant #g7 (session ended) — ship - it", "phos", ""},
		{"exit only", map[string]any{"action": "ls", "decision": "allow", "decisionReason": "Allowed by policy rule", "result": map[string]any{"exitCode": 0}}, "Allowed by policy rule", "pass", "exit 0"},
		{"exit duration", map[string]any{"action": "ls", "decision": "allow", "decisionReason": "Allowed by policy rule", "result": map[string]any{"exitCode": 2, "durationMs": 500}}, "Allowed by policy rule", "pass", "exit 2 · 500ms"},
	}
	for _, tc := range cases {
		v := presentActivity(activityLine(t, tc.line), nil)
		if v.Decision != tc.dec || v.Tone != tc.tone || v.Tail != tc.tail || v.Glyph != activityGlyphFromTone(tc.tone) {
			t.Fatalf("%s %#v", tc.name, v)
		}
	}
	if formatDurationMs(500) != "500ms" || formatDurationMs(1000) != "1s" || formatDurationMs(1200) != "1.2s" || formatDurationMs(90_000) != "1m30s" || formatDurationMs(-5) != "0ms" {
		t.Fatalf("%s %s %s %s", formatDurationMs(500), formatDurationMs(1000), formatDurationMs(1200), formatDurationMs(90_000))
	}

	raw := activityLine(t, map[string]any{
		"action": "echo " + dirty, "decision": "allow", "decisionReason": "Approved by the operator",
		"profile": "per" + dirty + "sonal", "reason": "ship" + dirty,
		"session": map[string]any{"id": "abcd" + dirty + "1234", "status": "verified", "pid": 4242},
	})
	v := presentActivity(raw, nil)
	if v.Command != "echo " || v.Decision != "Approved by the operator · personal — ship  session abcd1234 verified" || strings.Contains(formatActivity(raw), "4242") || strings.Contains(v.Decision, "\u202e") {
		t.Fatalf("%#v", v)
	}
	if formatActivity("not json") != "not json" {
		t.Fatal(formatActivity("not json"))
	}

	m := quietModel(t)
	m.tab = tabActivity
	m.activity = []string{
		activityLine(t, map[string]any{"action": "ls", "decision": "allow", "decisionReason": "Allowed by policy rule", "result": map[string]any{"exitCode": 0, "durationMs": 500}}),
		activityLine(t, map[string]any{"action": "rm", "decision": "deny", "decisionReason": "Denied by policy rule"}),
		activityLine(t, map[string]any{"action": "grant create: ls", "decision": "grant-create", "grantId": "g1", "decisionReason": "g1 expires never uses 0 · session abcd1234 - note"}),
	}
	m.acursor = 0
	plain := m.View()
	assertNoTerminalControls(t, plain)
	for _, want := range []string{"ls", "Allowed by policy rule", "exit 0 · 500ms", "read-only"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("missing %q\n%s", want, plain)
		}
	}
	withColor(t)
	view := m.View()
	if !strings.Contains(view, cGreen.Render("✓")) || !strings.Contains(view, cRed.Render("✗")) || !strings.Contains(view, cPhos.Render("◆")) {
		t.Fatalf("glyphs:\n%s", view)
	}

	m = quietModel(t)
	m.tab = tabActivity
	for i := 0; i < 30; i++ {
		m.activity = append(m.activity, activityLine(t, map[string]any{
			"action": fmt.Sprintf("cmd-%02d", i), "decision": "allow", "decisionReason": "Allowed by policy rule",
			"result": map[string]any{"exitCode": 0, "durationMs": 10},
		}))
	}
	m.acursor = len(m.activity) - 1
	tall := m.View()
	if !strings.Contains(tall, "read-only") || !strings.Contains(tall, "cmd-29") || strings.Contains(tall, "cmd-00") {
		t.Fatalf("window clipped the hint or the cursor:\n%s", tall)
	}
}

func TestActivityNonStringReasonHidesOutput(t *testing.T) {
	lipgloss.SetColorProfile(termenv.Ascii)
	line := `{"timestamp":"t","requestId":3,"action":"cat secret","reason":123,"profile":{"name":"x"},"decision":"allow","decisionReason":"Allowed by grant abcd","mode":"normal","grantId":"abcd","result":{"exitCode":0,"stdout":"SECRET_STDOUT","stderr":"SECRET_ERR","durationMs":5}}`
	v := presentActivity(line, nil)
	rendered := formatActivity(line)
	if strings.Contains(rendered, "SECRET") || strings.Contains(v.Raw, "SECRET") || strings.Contains(v.Decision, "{") {
		t.Fatalf("output leaked: %#v %q", v, rendered)
	}
	if v.Decision == "" && !strings.Contains(v.Raw, unreadableAudit) {
		t.Fatalf("decision dropped: %#v", v)
	}
	if v.Raw == "" && v.Decision == "" {
		t.Fatalf("decision %q", v.Decision)
	}
	if v.Tail != "exit 0 · 5ms" {
		t.Fatalf("tail %q", v.Tail)
	}

	broken := `{"timestamp":"12:01","result":{"stdout":"SECRET_STDOUT","stderr":"SECRET_ERR"}}`
	got := formatActivity(broken)
	if strings.Contains(got, "SECRET") || got != "12:01 "+unreadableAudit {
		t.Fatalf("placeholder %q", got)
	}
	if formatActivity("{not json") != unreadableAudit {
		t.Fatal(formatActivity("{not json"))
	}
	if formatActivity("not json") != "not json" {
		t.Fatal("plain text")
	}

	m := quietModel(t)
	m.w, m.h = 80, 20
	m.resize()
	m.tab = tabActivity
	m.activity = []string{line, broken}
	view := m.View()
	if strings.Contains(view, "SECRET") || strings.Contains(view, "stdout") || strings.Contains(view, "stderr") {
		t.Fatalf("activity view leaked output:\n%s", view)
	}
	if !strings.Contains(view, "Grant #abcd") || !strings.Contains(view, unreadableAudit) {
		t.Fatalf("view:\n%s", view)
	}
}

func TestActivityGrantAllowedCommand(t *testing.T) {
	line := `{"timestamp":"t","action":"git push","decision":"allow","decisionReason":"Allowed by grant abcd1234","grantId":"abcd1234","session":{"id":"s1","status":"verified"},"result":{"exitCode":0,"stdout":"SECRET_STDOUT","stderr":"SECRET_ERR","durationMs":12}}`
	v := presentActivity(line, nil)
	if v.Glyph != "◆" || v.Tone != "phos" || v.Decision != "Grant #abcd1234 (session s1)" || v.Tail != "exit 0 · 12ms" {
		t.Fatalf("without note %#v", v)
	}
	if strings.Contains(formatActivity(line), "SECRET") {
		t.Fatal("stdout leaked")
	}
	noted := presentActivity(line, []grant{{ID: "abcd1234", Note: "ship it", Match: "git push"}})
	if noted.Decision != "Grant #abcd1234 (all sessions) — ship it" || noted.Glyph != "◆" {
		t.Fatalf("an all-sessions grant is not labeled with the caller: %#v", noted)
	}
	pinned := presentActivity(line, []grant{{ID: "abcd1234", Note: "ship it", Match: "git push", Session: grantSession{Pinned: true, PID: 40, Starttime: 9, Label: "s1"}}})
	if pinned.Decision != "Grant #abcd1234 (session s1) — ship it" {
		t.Fatalf("a pinned grant shows its own session: %#v", pinned)
	}
	noSession := `{"action":"git push","decision":"allow","decisionReason":"Allowed by grant abcd","grantId":"abcd"}`
	bare := presentActivity(noSession, nil)
	if bare.Decision != "Grant #abcd" || bare.Tone != "phos" {
		t.Fatalf("no session %#v", bare)
	}
	// No grant id: this is not the grant row.
	plain := presentActivity(`{"action":"git push","decision":"allow","decisionReason":"Allowed by grant abcd"}`, []grant{{ID: "abcd", Note: "ship it"}})
	if plain.Decision != "Allowed by grant abcd" || plain.Tone != "pass" || plain.Glyph != "✓" {
		t.Fatalf("missing id %#v", plain)
	}

	m := quietModel(t)
	m.w, m.h = 100, 24
	m.resize()
	m.tab = tabActivity
	m.grants = []grant{{ID: "abcd1234", Note: "ship it", Match: "git push"}}
	m.activity = []string{line}
	view := m.View()
	if !strings.Contains(view, "Grant #abcd1234 (all sessions) — ship it") || !strings.Contains(view, "◆") || strings.Contains(view, "SECRET") {
		t.Fatalf("view:\n%s", view)
	}
}

func activityGlyphFromTone(tone string) string {
	switch tone {
	case "pass":
		return "✓"
	case "fail":
		return "✗"
	case "phos":
		return "◆"
	default:
		return "·"
	}
}

func TestStatusStripAndBadges(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	pinClock(t, now)
	if label, tone := modeStripLabel("normal", nil, now); label != "NORMAL" || tone != "ink" {
		t.Fatalf("normal %q %s", label, tone)
	}
	if label, tone := modeStripLabel("lockdown", nil, now); label != "LOCKDOWN" || tone != "fail" {
		t.Fatalf("lockdown %q %s", label, tone)
	}
	exp := now.Add(90 * time.Second).UnixMilli()
	if label, tone := modeStripLabel("bypass", &exp, now); label != "BYPASS 1m30s" || tone != "flake" {
		t.Fatalf("bypass %q %s", label, tone)
	}
	past := now.Add(-time.Second).UnixMilli()
	if label, tone := modeStripLabel("bypass", &past, now); label != "NORMAL" || tone != "ink" {
		t.Fatalf("expired bypass %q %s", label, tone)
	}
	if label, tone := modeStripLabel("", nil, now); label != "…" || tone != "dim" {
		t.Fatalf("unknown %q %s", label, tone)
	}
	if label, tone := modeStripLabel("bypass", nil, now); label != "BYPASS" || tone != "flake" {
		t.Fatalf("open bypass %q %s", label, tone)
	}

	if n := activeGrants([]grant{{ID: "live"}, {ID: "old", ExpiresAt: &past}, {ID: "soon", ExpiresAt: &exp}}, now); n != 2 {
		t.Fatalf("active %d", n)
	}
	rows := []paneSession{
		{Status: "working"},
		{Status: "blocked"},
		{Status: "waiting"},
		{Status: "needs input"},
		{Status: "done"},
		{Status: "Waiting\u202e"},
	}
	if n := sessionsNeedingInput(rows); n != 4 {
		t.Fatalf("needs input %d", n)
	}

	m := quietModel(t)
	m.modeName = "lockdown"
	plain := m.View()
	assertNoTerminalControls(t, plain)
	if !strings.Contains(plain, "LOCKDOWN") || !strings.Contains(plain, " offline") || !strings.Contains(plain, "1 Approvals") || strings.Contains(plain, " live") {
		t.Fatalf("strip:\n%s", plain)
	}

	m.reqs = []event{{RequestID: 1}, {RequestID: 2}}
	m.selID = m.reqs[0].RequestID
	m.grants = []grant{{ID: "live"}, {ID: "old", ExpiresAt: &past}}
	m.sessions = rows
	plain = m.View()
	for _, want := range []string{"1 Approvals 2", "3 Grants 1", "2 Sessions 4", "4 Activity", "5 Mode"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("missing %s\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "Approvals 0") || strings.Contains(plain, "Grants 0") || strings.Contains(plain, "Sessions 0") {
		t.Fatalf("a counted tab kept the empty badge:\n%s", plain)
	}

	withColor(t)
	view := m.View()
	if !strings.Contains(view, pill("LOCKDOWN", colFail)) || !strings.Contains(view, cRed.Render("●")) || !strings.Contains(view, pill("2", colBadge)) || !strings.Contains(view, tabOn.Underline(true).Render("1 Approvals")) {
		t.Fatalf("colors:\n%s", view)
	}

	live, _ := windowClient(t)
	live.modeName = "bypass"
	live.modeExp = &exp
	liveView := live.View()
	if !strings.Contains(liveView, "BYPASS 1m30s") || !strings.Contains(liveView, " live") || strings.Contains(liveView, " offline") {
		t.Fatalf("connected bypass:\n%s", liveView)
	}
	if !strings.Contains(liveView, pill("BYPASS 1m30s", colPending)) || !strings.Contains(liveView, cGreen.Render("●")) {
		t.Fatalf("bypass color:\n%s", liveView)
	}

	live.tab = tabMode
	live.modeExp = &past
	expired := live.View()
	if !strings.Contains(expired, "NORMAL") || !strings.Contains(expired, "bypass expired") {
		t.Fatalf("expired bypass left the mode tab:\n%s", expired)
	}
}

func TestDurationPhrase(t *testing.T) {
	if durationPhrase("15m") != "for 15m" || durationPhrase(" indefinite ") != "until revoked" {
		t.Fatalf("15m %q indefinite %q", durationPhrase("15m"), durationPhrase(" indefinite "))
	}
	if durationPhrase("until-midnight") != "until midnight" {
		t.Fatal(durationPhrase("until-midnight"))
	}
	if durationPhrase("INDEFINITE") != "for INDEFINITE" || durationPhrase("until revoked") != "for until revoked" || durationPhrase("until-revoked") != "for until-revoked" {
		t.Fatalf("%q %q %q", durationPhrase("INDEFINITE"), durationPhrase("until revoked"), durationPhrase("until-revoked"))
	}
	if durationPhrase("  ") != "for (blank)" || durationPhrase("2h") != "for 2h" || durationPhrase("30m") != "for 30m" || durationPhrase("90m") != "for 90m" || durationPhrase("7d") != "for 7d" {
		t.Fatalf("blank %q 2h %q 30m %q", durationPhrase("  "), durationPhrase("2h"), durationPhrase("30m"))
	}
	if durationPhrase(" 1h ") != "for 1h" {
		t.Fatal(durationPhrase(" 1h "))
	}
}
