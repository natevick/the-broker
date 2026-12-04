package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
)

func repeatWire(t *testing.T, v map[string]any) map[string]any {
	t.Helper()
	g := map[string]any{
		"shape": "git push", "tool": "git", "count": 3, "approved": 3, "denied": 0, "timedOut": 0,
		"firstAt": "2023-11-14T21:00:00.000Z", "lastAt": clock().Add(-25 * time.Minute).UTC().Format(time.RFC3339Nano),
		"distinctCommands": 1, "examples": []any{map[string]any{"command": "git push origin main", "count": 3}},
		"argv": []string{"git", "push", "origin", "main"}, "argvCount": 3, "truncated": false,
		"latestCommand": "git push origin main", "creds": []string{}, "autoNow": false,
		"autoRefusal": "Allow Always would refuse this command", "grantable": true,
	}
	for k, x := range v {
		g[k] = x
	}
	return g
}

func repeatFrame(t *testing.T, ref int, groups ...map[string]any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"type": "repeat-asks.result", "ref": ref, "ok": true, "days": 7, "total": 90, "groups": groups})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func repeatFixture(t *testing.T) []map[string]any {
	t.Helper()
	return []map[string]any{
		repeatWire(t, map[string]any{
			"shape": "psql -c", "tool": "psql", "count": 70, "approved": 62, "denied": 5, "timedOut": 3, "distinctCommands": 3,
			"argv":      []string{"psql", "-h", "db.internal", "-U", "readonly", "-c", "SELECT 1"},
			"argvCount": 41, "latestCommand": "psql -h db.internal -U readonly -c SELECT 2",
			"examples": []any{
				map[string]any{"command": "psql -h db.internal -U readonly -c SELECT 1", "count": 41},
				map[string]any{"command": "psql -h db.internal -U readonly -c SELECT 2", "count": 29},
			},
			"creds": []string{"PG_READONLY_URL"}, "profile": "demo",
			"session": map[string]any{"id": "7c41e0a2", "status": "verified", "herdrPane": "p-3"},
		}),
		repeatWire(t, map[string]any{
			"shape": "git status", "tool": "git", "count": 12, "approved": 12, "autoNow": true, "autoRefusal": "",
			"argv": []string{"git", "status"}, "latestCommand": "git status", "argvCount": 12,
			"examples": []any{map[string]any{"command": "git status", "count": 12}},
		}),
		repeatWire(t, map[string]any{
			"shape": "aws s3", "tool": "aws", "count": 5, "approved": 1, "denied": 4, "awsProfile": "demo-admin",
			"argv": []string{"aws", "s3", "ls"}, "latestCommand": "aws s3 ls", "creds": []string{"AWS_ACCESS_KEY_ID"},
			"autoRefusal": "uses an AWS profile", "grantable": false, "grantRefusal": "AWS profile 'demo-admin' is not permitted by policy",
		}),
		repeatWire(t, map[string]any{
			"shape": "bash -c", "tool": "bash", "count": 2, "approved": 2, "truncated": true,
			"argv": []string{"bash", "-c", "xxxxxxxx"}, "latestCommand": "bash -c xxxxxxxx …",
			"grantable": false, "grantRefusal": "command too long to grant exactly",
		}),
	}
}

func repeatsModel(t *testing.T, w, h int) (model, func() []string) {
	t.Helper()
	pinClock(t, time.Unix(1_700_000_000, 0))
	m, sent := windowClient(t)
	m.w, m.h = w, h
	m.tab = tabActivity
	m.afilter = len(activityFilters) - 1
	m.repeats.busy, m.repeats.ref = true, 7
	m = step(m, decodeWire(repeatFrame(t, 7, repeatFixture(t)...)))
	m.guardUntil = time.Time{}
	return m, sent
}

func TestDecodeRepeatsResultReadsTheBrokerReply(t *testing.T) {
	pinClock(t, time.Unix(1_700_000_000, 0))
	msg, ok := decodeWire(repeatFrame(t, 9, repeatFixture(t)...)).(repeatsResultMsg)
	if !ok || !msg.OK || msg.Ref != 9 || msg.Days != 7 || msg.Total != 90 || len(msg.Groups) != 4 {
		t.Fatalf("%#v", msg)
	}
	g := msg.Groups[0]
	if g.Shape != "psql -c" || g.Count != 70 || g.Approved != 62 || g.Denied != 5 || g.TimedOut != 3 || g.ArgvCount != 41 ||
		len(g.Examples) != 2 || g.Examples[0].Count != 41 || g.Creds[0] != "PG_READONLY_URL" || g.Profile != "demo" ||
		g.Session == nil || g.Session.ID != "7c41e0a2" || !g.Grantable || g.grantRefusal() != "" {
		t.Fatalf("%#v", g)
	}
	if g.Prefill != "psql -h db.internal -U readonly -c "+`"SELECT 1"` {
		t.Fatalf("prefill %q", g.Prefill)
	}
	if !msg.Groups[1].AutoNow || msg.Groups[2].grantRefusal() != "AWS profile 'demo-admin' is not permitted by policy" {
		t.Fatalf("%#v %#v", msg.Groups[1], msg.Groups[2])
	}
}

func TestDecodeRepeatsResultErrorsAndMalformedFrames(t *testing.T) {
	refused, ok := decodeWire(`{"type":"repeat-asks.result","ref":4,"ok":false,"error":"repeat asks are not enabled"}`).(repeatsResultMsg)
	if !ok || refused.OK || refused.Ref != 4 || refused.Error != "repeat asks are not enabled" {
		t.Fatalf("%#v", refused)
	}
	bare, ok := decodeWire(`{"type":"repeat-asks.result","ref":4,"ok":false}`).(repeatsResultMsg)
	if !ok || bare.OK || bare.Error != repeatsFailed {
		t.Fatalf("%#v", bare)
	}
	for _, line := range []string{
		`{"type":"repeat-asks.result","ref":5,"ok":true,"groups":{"shape":"x"}}`,
		`{"type":"repeat-asks.result","ref":5,"ok":true,"groups":[{"shape":"x","count":"many"}]}`,
	} {
		msg, ok := decodeWire(line).(repeatsResultMsg)
		if !ok || msg.OK || msg.Ref != 5 || msg.Error != repeatsUnreadable {
			t.Fatalf("%s: %#v", line, msg)
		}
	}
	if decodeWire(`{"type":"repeat-asks.result","ref":`) != nil {
		t.Fatal("a torn frame decoded")
	}
	empty, ok := decodeWire(`{"type":"repeat-asks.result","ref":6,"ok":true,"days":7,"total":0,"groups":null}`).(repeatsResultMsg)
	if !ok || !empty.OK || len(empty.Groups) != 0 {
		t.Fatalf("%#v", empty)
	}
	if _, queued := decodeWire(repeatFrame(t, 1)).(addMsg); queued {
		t.Fatal("a repeat-asks reply joined the approval queue")
	}
}

func TestDecodeRepeatsResultCapsGroupsAndTruncatesLongCommands(t *testing.T) {
	var many []map[string]any
	for i := range repeatsMaxGroups + 10 {
		many = append(many, repeatWire(t, map[string]any{"shape": fmt.Sprintf("tool-%d", i)}))
	}
	msg := decodeWire(repeatFrame(t, 1, many...)).(repeatsResultMsg)
	if len(msg.Groups) != repeatsMaxGroups {
		t.Fatalf("%d groups", len(msg.Groups))
	}
	long := make([]string, repeatsMaxArgv+1)
	for i := range long {
		long[i] = "a"
	}
	g := decodeWire(repeatFrame(t, 1, repeatWire(t, map[string]any{"argv": long}))).(repeatsResultMsg).Groups[0]
	if !g.Truncated || len(g.Argv) != 0 || g.grantRefusal() != repeatsTruncatedWhy || g.Prefill != "" {
		t.Fatalf("%#v", g)
	}
}

func TestDecodeRepeatsResultSanitizesEveryAgentControlledField(t *testing.T) {
	evil := "x\x1b]0;pwned\x07y\u202ez\nw"
	msg := decodeWire(repeatFrame(t, 1, repeatWire(t, map[string]any{
		"shape": evil, "tool": evil, "latestCommand": evil, "profile": evil, "awsProfile": evil,
		"autoRefusal": evil, "grantRefusal": evil, "grantable": false, "creds": []string{evil},
		"lastAt":   evil,
		"examples": []any{map[string]any{"command": evil, "count": 1}},
		"session":  map[string]any{"id": evil, "status": evil, "herdrPane": evil, "claims": evil},
	}))).(repeatsResultMsg)
	g := msg.Groups[0]
	fields := []string{g.Shape, g.Tool, g.Latest, g.Profile, g.AWSProfile, g.AutoRefusal, g.GrantRefusal, g.LastAt, g.Creds[0], g.Examples[0].Command, g.Session.ID, g.Session.Status, g.Session.HerdrPane, g.Session.Claims}
	for i, f := range fields {
		if f != cleanLine(f) || strings.ContainsAny(f, "\x1b\x07\u202e\n") {
			t.Fatalf("field %d kept control text: %q", i, f)
		}
	}
	m, _ := repeatsModel(t, 141, 40)
	m = step(m, msg)
	for _, detail := range []bool{false, true} {
		m.repeats.detail = detail
		view := m.View()
		if strings.Contains(view, "pwned\x07") || strings.Contains(view, "\x1b]") || strings.Contains(view, "\x07") || strings.Contains(view, "\u202e") {
			t.Fatalf("control text reached the screen:\n%q", view)
		}
	}
}

func TestRepeatRowsAreTwoLinesWithCountsAndChip(t *testing.T) {
	for _, sz := range [][2]int{{100, 30}, {141, 40}, {201, 50}} {
		m, _ := repeatsModel(t, sz[0], sz[1])
		view := stripANSI(m.screen())
		for _, want := range []string{"psql -c", "70× 62✓ 5✗ 3 t/o", "auto now", "asks: no safe prefix", "asks: uses an AWS profile", "last 25m", "git status", "12× 12✓"} {
			if !strings.Contains(view, want) {
				t.Errorf("%dx%d missing %q:\n%s", sz[0], sz[1], want, view)
			}
		}
		if !strings.Contains(view, "90 decided asks in 7 days · 4 shapes") {
			t.Errorf("%dx%d summary:\n%s", sz[0], sz[1], view)
		}
		w := m.innerW()
		if m.layout() == layoutTwoPane {
			w = listWidth(w)
		}
		rows := repeatRow(m.repeats.groups[0], true, w, 2)
		if len(rows) != 2 || lipgloss.Width(rows[0]) != w {
			t.Errorf("%dx%d row: %d lines, %d cols want %d", sz[0], sz[1], len(rows), lipgloss.Width(rows[0]), w)
		}
	}
	m, _ := repeatsModel(t, 80, 24)
	view := stripANSI(m.screen())
	if !strings.Contains(view, "psql -c") || !strings.Contains(view, "70× 62✓ 5✗ 3 t/o") || strings.Contains(view, "auto now") {
		t.Fatalf("80x24 rows are one line:\n%s", view)
	}
}

func TestRepeatsFrameKeepsTheWindowSizeInEveryState(t *testing.T) {
	states := map[string]func(model) model{
		"list":   func(m model) model { return m },
		"detail": func(m model) model { m.repeats.detail = true; return m },
		"cursor": func(m model) model { m.repeats.cursor = 3; m.repeats.detail = true; return m },
		"aws":    func(m model) model { m.repeats.cursor = 2; return m },
		"empty":  func(m model) model { m.repeats.groups = nil; return m },
		"loading": func(m model) model {
			m.repeats = repeatsState{busy: true}
			return m
		},
		"failed":  func(m model) model { m.repeats = repeatsState{err: "repeat asks are not enabled"}; return m },
		"flash":   func(m model) model { m.setFlash(flashErr, strings.Repeat("long flash ", 30)); return m },
		"help":    func(m model) model { m.helpOn = true; return m },
		"offline": func(m model) model { m.conn = nil; return m },
		"editor":  func(m model) model { m, _ = pressNow(m, "g"); return m },
		"refused": func(m model) model { m.repeats.cursor = 3; m, _ = pressNow(m, "g"); return m },
	}
	for _, sz := range layoutSizes {
		for name, setup := range states {
			withColor(t)
			m, _ := repeatsModel(t, sz[0], sz[1])
			m = setup(m)
			out := m.View()
			if got := lipgloss.Height(out); got != sz[1] {
				t.Errorf("%dx%d %s: %d rows, want %d", sz[0], sz[1], name, got, sz[1])
			}
			for i, line := range strings.Split(out, "\n") {
				if got := lipgloss.Width(line); got != sz[0] {
					t.Errorf("%dx%d %s: line %d is %d cols", sz[0], sz[1], name, i, got)
					break
				}
				if col, bad := unpaintedCell(line); bad {
					t.Errorf("%dx%d %s: row %d col %d has no background", sz[0], sz[1], name, i, col)
					break
				}
			}
		}
	}
}

func TestRepeatDetailShowsTheGrantCommandLatestAndContext(t *testing.T) {
	m, _ := repeatsModel(t, 141, 40)
	flat := flatPane(m)
	for _, want := range []string{
		"Grant uses · most asked 41×", `psql -h db.internal -U readonly -c 'SELECT 1'`,
		"Latest ─", "-U readonly -c SELECT 2 Asked",
		"Creds PG_READONLY_URL", "Profile demo", "Session 7c41e0a2 ✓ verified",
		"Examples", "41× psql -h db.internal -U readonly -c SELECT 1", "29× psql",
		"⚡ Grant… g", "70× · 62 approved · 5 denied · 3 timed out",
	} {
		if !strings.Contains(flat, want) {
			t.Errorf("detail missing %q:\n%s", want, detailPane(m))
		}
	}
	if strings.Contains(flat, "can't grant") {
		t.Fatalf("a grantable group shows a refusal:\n%s", detailPane(m))
	}
	m, _ = pressNow(m, "j")
	flat = flatPane(m)
	if strings.Contains(flat, "Latest") || !strings.Contains(flat, "auto now") {
		t.Fatalf("a group whose latest is its command repeats it:\n%s", detailPane(m))
	}
	m, _ = pressNow(m, "j")
	if flat = flatPane(m); !strings.Contains(flat, "can't grant: AWS profile 'demo-admin' is not permitted by policy") || !strings.Contains(flat, "AWS demo-admin") {
		t.Fatalf("refusal not shown:\n%s", detailPane(m))
	}
	m, _ = pressNow(m, "j")
	if flat = flatPane(m); !strings.Contains(flat, "can't grant: command too long to grant exactly") || !strings.Contains(flat, "bash -c xxxxxxxx …") || strings.Contains(flat, "Grant uses") {
		t.Fatalf("truncated group:\n%s", detailPane(m))
	}
}

func TestSingleColumnRepeatsOpenTheDetailWithEnter(t *testing.T) {
	m, _ := repeatsModel(t, 100, 30)
	if view := stripANSI(m.screen()); strings.Contains(view, "Grant uses") {
		t.Fatalf("detail shown before Enter:\n%s", view)
	}
	m, _ = pressNow(m, "enter")
	if view := stripANSI(m.screen()); !strings.Contains(view, "Grant uses") || !strings.Contains(view, "Grant…") {
		t.Fatalf("no detail after Enter:\n%s", view)
	}
	m, _ = pressNow(m, "enter")
	if view := stripANSI(m.screen()); strings.Contains(view, "Grant uses") {
		t.Fatalf("Enter did not toggle back:\n%s", view)
	}
}

func TestGrantKeyOpensTheNewGrantEditorWithTheExactCommand(t *testing.T) {
	for _, sz := range [][2]int{{80, 24}, {141, 40}} {
		m, sent := repeatsModel(t, sz[0], sz[1])
		m, _ = pressNow(m, "g")
		e := m.editor
		if e == nil || e.kind != kindCreate || e.contextFrom != nil {
			t.Fatalf("%dx%d editor %#v", sz[0], sz[1], e)
		}
		want := `psql -h db.internal -U readonly -c "SELECT 1"`
		if e.pattern() != want || strings.Contains(e.pattern(), "*") {
			t.Fatalf("pattern %q", e.pattern())
		}
		if e.duration() != "8h" || e.inputs[fieldProfile].Value() != "demo" || e.inputs[fieldCreds].Value() != "PG_READONLY_URL" {
			t.Fatalf("fields %q %q %q", e.duration(), e.inputs[fieldProfile].Value(), e.inputs[fieldCreds].Value())
		}
		view := strings.Join(strings.Fields(stripANSI(m.screen())), " ")
		view = strings.ReplaceAll(view, "│ ", "")
		if !strings.Contains(view, "new grant") || !strings.Contains(view, "Scope: all sessions") || !strings.Contains(view, "Auto-approve `"+want+"` from all sessions with PG_READONLY_URL, profile demo, no AWS, for 8h.") {
			t.Fatalf("%dx%d editor view:\n%s", sz[0], sz[1], view)
		}
		if body, warn := e.summaryText(); strings.Contains(body, "*") || warn != "" {
			t.Fatalf("summary %q warn %q", body, warn)
		}
		m, _ = pressNow(m, "ctrl+s")
		body := decodeLine(t, waitLines(t, sent, 1)[0])
		if body["type"] != "grant.create" || body["match"] != want || body["duration"] != "8h" || body["scope"] != "all" || body["profile"] != "demo" {
			t.Fatalf("sent %v", body)
		}
		if _, pinned := body["requestId"]; pinned {
			t.Fatalf("a direct grant carried a request id: %v", body)
		}
		if creds, _ := body["creds"].([]any); len(creds) != 1 || creds[0] != "PG_READONLY_URL" {
			t.Fatalf("creds %v", body["creds"])
		}
	}
}

func TestGrantKeyWithAWSProfileAndLiteralStarStaysExact(t *testing.T) {
	m, sent := repeatsModel(t, 141, 40)
	m.repeats.busy = true
	m = step(m, decodeWire(repeatFrame(t, m.repeats.ref, repeatWire(t, map[string]any{
		"shape": "find", "argv": []string{"ls", "*.log", "a b"}, "awsProfile": "demo-ro",
	}))))
	m, _ = pressNow(m, "g")
	e := m.editor
	if e == nil || e.pattern() != `ls "*.log" "a b"` || e.inputs[fieldAWS].Value() != "demo-ro" {
		t.Fatalf("editor %#v", e)
	}
	if _, warn := e.summaryText(); warn != "" {
		t.Fatalf("a quoted literal star is a wildcard callout: %q", warn)
	}
	m, _ = pressNow(m, "ctrl+s")
	body := decodeLine(t, waitLines(t, sent, 1)[0])
	if body["match"] != `ls "*.log" "a b"` || body["awsProfile"] != "demo-ro" {
		t.Fatalf("sent %v", body)
	}
}

func TestEditorOverRepeatsClosesOnTheMatchingResult(t *testing.T) {
	m, sent := repeatsModel(t, 141, 40)
	m, _ = pressNow(m, "g")
	m, _ = pressNow(m, "ctrl+s")
	ref := int(decodeLine(t, waitLines(t, sent, 1)[0])["ref"].(float64))
	m = step(m, grantResultMsg{Op: "create", Ref: ref + 1, OK: true})
	if m.editor == nil {
		t.Fatal("another request's result closed the editor")
	}
	m = step(m, grantResultMsg{Op: "create", Ref: ref, OK: true})
	if m.editor != nil || !strings.Contains(stripANSI(m.screen()), "psql -c") {
		t.Fatalf("editor still open or list gone:\n%s", stripANSI(m.screen()))
	}
}

func TestTruncatedOrUngrantableCommandsAreRefused(t *testing.T) {
	m, sent := repeatsModel(t, 141, 40)
	m.repeats.cursor = 3
	m, cmd := pressNow(m, "g")
	if m.editor != nil || cmd != nil || m.flash != repeatsTruncatedWhy {
		t.Fatalf("truncated: editor %v flash %q", m.editor, m.flash)
	}
	if got := footerOf(m); !strings.Contains(got, repeatsTruncatedWhy) {
		t.Fatalf("footer %q", got)
	}
	m.clearFlash()
	if got := footerOf(m); !strings.Contains(got, "g grant") {
		t.Fatalf("footer %q", got)
	}
	m.repeats.cursor = 2
	m, _ = pressNow(m, "g")
	if m.editor != nil || m.flash != "AWS profile 'demo-admin' is not permitted by policy" {
		t.Fatalf("policy refusal: editor %v flash %q", m.editor, m.flash)
	}
	m.repeats.groups[0].Argv = []string{"ls", "a\x00b"}
	m.repeats.groups[0].Prefill, m.repeats.groups[0].PrefillNote = patternPrefill(m.repeats.groups[0].Argv)
	m.repeats.cursor = 0
	m, _ = pressNow(m, "g")
	if m.editor != nil || !strings.Contains(m.flash, "control or invisible character") {
		t.Fatalf("unwritable command: editor %v flash %q", m.editor, m.flash)
	}
	time.Sleep(30 * time.Millisecond)
	if got := sent(); len(got) != 0 {
		t.Fatalf("a refused grant reached the socket: %q", got)
	}
	m.repeats.groups = nil
	if m, _ = pressNow(m, "g"); m.editor != nil {
		t.Fatal("g opened an editor with nothing selected")
	}
}

func TestRepeatsViewKeysNeverDecideAnything(t *testing.T) {
	m, sent := repeatsModel(t, 141, 40)
	m = step(m, addMsg{RequestID: 1, Action: "ls", Argv: []string{"ls"}, Grantable: true, AllowAlwaysRule: "ls **"})
	m = step(m, addMsg{RequestID: 2, Action: "pwd", Argv: []string{"pwd"}, Grantable: true})
	for _, k := range []string{"a", "d", "A", "enter", "y", "n", " ", "*", "esc", "x", "c", "e"} {
		m, _ = press(m, k)
		if m.editor != nil {
			t.Fatalf("%q opened an editor", k)
		}
	}
	m, _ = press(m, "A")
	m, _ = press(m, "enter")
	m, _ = press(m, "g")
	if m.editor == nil || m.editor.kind != kindCreate || m.editor.requestID != 0 {
		t.Fatalf("g from Repeats must be a direct create: %#v", m.editor)
	}
	if len(m.reqs) != 2 || len(m.marks) != 0 || m.armDecision != "" || m.confirmDenyMarked {
		t.Fatalf("reqs %d marks %d arm %q", len(m.reqs), len(m.marks), m.armDecision)
	}
	time.Sleep(30 * time.Millisecond)
	if got := sent(); len(got) != 0 {
		t.Fatalf("keys sent frames: %q", got)
	}
}

func TestRepeatsRequestsGoOutOnOpenFilterTabAndRefresh(t *testing.T) {
	m, sent := windowClient(t)
	m.tab = tabActivity
	m, _ = pressNow(m, "R")
	if !m.repeatsOn() || !m.repeats.busy {
		t.Fatalf("R: filter %q busy %v", m.activityFilter(), m.repeats.busy)
	}
	first := decodeLine(t, waitLines(t, sent, 1)[0])
	if first["type"] != "repeat-asks" || first["days"] != float64(7) || first["ref"] != float64(m.repeats.ref) {
		t.Fatalf("R sent %v", first)
	}
	m, _ = pressNow(m, "r")
	second := decodeLine(t, waitLines(t, sent, 2)[1])
	if second["type"] != "repeat-asks" || second["ref"] == first["ref"] {
		t.Fatalf("r sent %v", second)
	}
	m, _ = pressNow(m, "f")
	if m.repeatsOn() || len(sent()) != 2 {
		t.Fatalf("f off repeats: filter %q, %d frames", m.activityFilter(), len(sent()))
	}
	for m.activityFilter() != repeatsFilter {
		m, _ = pressNow(m, "f")
	}
	if got := decodeLine(t, waitLines(t, sent, 3)[2]); got["type"] != "repeat-asks" {
		t.Fatalf("f into repeats sent %v", got)
	}
	m, _ = pressNow(m, "1")
	m, _ = pressNow(m, "4")
	if got := decodeLine(t, waitLines(t, sent, 4)[3]); got["type"] != "repeat-asks" {
		t.Fatalf("opening the tab sent %v", got)
	}
	m, _ = pressNow(m, "3")
	m, _ = pressNow(m, "r")
	time.Sleep(30 * time.Millisecond)
	if got := sent(); len(got) != 4 {
		t.Fatalf("r on Grants asked the broker: %q", got)
	}
}

func TestRepeatsRoundTripThroughAFakeBroker(t *testing.T) {
	srv, cli := net.Pipe()
	t.Cleanup(func() { cli.Close(); srv.Close(); reader = nil })
	go func() {
		sc := bufio.NewScanner(srv)
		for sc.Scan() {
			var req struct {
				Type string `json:"type"`
				Ref  int    `json:"ref"`
				Days int    `json:"days"`
			}
			if json.Unmarshal([]byte(sc.Text()), &req) != nil || req.Type != "repeat-asks" || req.Days != 7 {
				continue
			}
			fmt.Fprintln(srv, `{"type":"repeat-asks.result","ref":`+fmt.Sprint(req.Ref)+`,"ok":true,"days":7,"total":2,"groups":[{"shape":"git status","tool":"git","count":2,"approved":2,"argv":["git","status"],"autoNow":true,"grantable":true}]}`)
		}
	}()
	pinClock(t, time.Unix(1_700_000_000, 0))
	m := quietModel(t)
	m.conn = cli
	m.tab = tabActivity
	m, _ = pressNow(m, "R")
	br := bufio.NewReader(cli)
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	m = step(m, decodeWire(strings.TrimSpace(line)))
	if m.repeats.busy || !m.repeats.loaded || len(m.repeats.groups) != 1 || m.repeats.groups[0].Shape != "git status" {
		t.Fatalf("%#v", m.repeats)
	}
	if view := stripANSI(m.screen()); !strings.Contains(view, "git status") || !strings.Contains(view, "auto now") || !strings.Contains(view, "2 decided asks in 7 days · 1 shape") {
		t.Fatalf("view:\n%s", view)
	}
}

func TestRepeatsReplyHandling(t *testing.T) {
	m, _ := repeatsModel(t, 141, 40)
	m.repeats.cursor = 2
	m.repeats.busy, m.repeats.ref = true, 20

	stale := step(m, decodeWire(repeatFrame(t, 19, repeatWire(t, map[string]any{"shape": "stale"}))))
	if len(stale.repeats.groups) != 4 || !stale.repeats.busy {
		t.Fatalf("a reply for an older request replaced the list: %d groups busy %v", len(stale.repeats.groups), stale.repeats.busy)
	}

	fixture := repeatFixture(t)
	reordered := append([]map[string]any{repeatWire(t, map[string]any{"shape": "new first"})}, fixture...)
	kept := step(m, decodeWire(repeatFrame(t, 20, reordered...)))
	if kept.repeats.busy || kept.repeats.cursor != 3 || kept.selectedRepeat().Shape != "aws s3" {
		t.Fatalf("selection did not follow its shape: cursor %d busy %v", kept.repeats.cursor, kept.repeats.busy)
	}
	dup := step(kept, decodeWire(repeatFrame(t, 20, repeatWire(t, map[string]any{"shape": "dup"}))))
	if len(dup.repeats.groups) != 5 {
		t.Fatalf("a second reply to one request applied: %d groups", len(dup.repeats.groups))
	}
	gone := step(m, decodeWire(repeatFrame(t, 20, repeatWire(t, map[string]any{"shape": "only"}))))
	if gone.repeats.cursor != 0 || gone.selectedRepeat().Shape != "only" {
		t.Fatalf("cursor %d", gone.repeats.cursor)
	}

	failed := step(m, decodeWire(`{"type":"repeat-asks.result","ref":20,"ok":false,"error":"audit unreadable"}`))
	if len(failed.repeats.groups) != 4 || failed.repeats.err != "audit unreadable" || failed.flash != "audit unreadable" || failed.repeats.busy {
		t.Fatalf("failed reply: groups %d err %q flash %q", len(failed.repeats.groups), failed.repeats.err, failed.flash)
	}
	fresh := newModelForRepeats(t)
	fresh = step(fresh, decodeWire(`{"type":"repeat-asks.result","ref":1,"ok":false,"error":"audit unreadable"}`))
	if view := stripANSI(fresh.screen()); !strings.Contains(view, "audit unreadable") || !strings.Contains(view, "r tries again") {
		t.Fatalf("no first-load error shown:\n%s", view)
	}
}

func newModelForRepeats(t *testing.T) model {
	t.Helper()
	m, _ := windowClient(t)
	m.tab = tabActivity
	m.afilter = len(activityFilters) - 1
	m.repeats.busy, m.repeats.ref = true, 1
	return m
}

func TestRepeatsWhileOfflineSendsNothingAndSaysSo(t *testing.T) {
	m := newModelForRepeats(t)
	m.conn = nil
	m, _ = pressNow(m, "r")
	if m.repeats.busy || m.repeats.err != repeatsOfflineNote {
		t.Fatalf("busy %v err %q", m.repeats.busy, m.repeats.err)
	}
	if view := stripANSI(m.screen()); !strings.Contains(view, repeatsOfflineNote) {
		t.Fatalf("view:\n%s", view)
	}
}

func TestRepeatsFooterAndHelpNameTheirKeys(t *testing.T) {
	m, _ := repeatsModel(t, 141, 40)
	if got := footerOf(m); !strings.Contains(got, "↑↓ move · g grant · r refresh · f filter: repeats") || strings.Contains(got, "read-only") {
		t.Fatalf("repeats footer %q", got)
	}
	m.afilter = 0
	if got := footerOf(m); !strings.Contains(got, "f filter: all · R repeats") {
		t.Fatalf("activity footer %q", got)
	}
	m.helpOn = true
	help := stripANSI(m.screen())
	if !strings.Contains(help, "R repeats") || !strings.Contains(help, "g grant…") {
		t.Fatalf("help:\n%s", help)
	}
}
