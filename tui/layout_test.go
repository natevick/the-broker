package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
)

var layoutSizes = [][2]int{{80, 24}, {100, 30}, {141, 40}, {201, 50}}

func busyModel(t *testing.T, w, h int) model {
	at := time.Unix(1_700_000_000, 0)
	pinClock(t, at)
	m, _ := windowClient(t)
	m.w, m.h = w, h
	m.sessions = []paneSession{
		{Workspace: "Widget", WorkspaceID: "w1", PaneID: "p-3", Agent: "claude", Status: "working", Title: "✳ fixing the report builder"},
		{Workspace: "Payment PCI", WorkspaceID: "w2", PaneID: "p-9", Agent: "claude", Status: "blocked", Title: "◐ waiting for approval"},
		{Machine: "mac", Workspace: "the-broker", WorkspaceID: "w3", PaneID: "p-1", Agent: "claude", Status: "idle", Title: "TUI polish"},
	}
	ev := func(id int, e event) {
		e.RequestID = 1792373177000 + id
		e.ExpiresAt = at.Add(time.Duration(170-(id-431)*20) * time.Second).UnixMilli()
		e.TimeoutMs = 180000
		m = step(m, addMsg(e))
	}
	ev(432, event{Context: "globex/admin", Profile: "demo", Reason: "check the readonly role can see accounts after the migration that landed this morning",
		Argv:        []string{"psql", "-h", "db.internal", "-U", "readonly", "-c", "SELECT a.id, a.email, a.created_at, count(o.id) AS orders FROM accounts a LEFT JOIN orders o ON o.account_id = a.id WHERE a.created_at > now() - interval '7 days' GROUP BY a.id ORDER BY orders DESC LIMIT 50"},
		Credentials: []string{"PG_READONLY_URL"}, Grantable: true,
		Session: &approvalSession{ID: "7c41e0a2", Status: "verified", HerdrPane: "p-3"}})
	ev(433, event{Context: "globex/admin", Profile: "demo", Argv: []string{"aws", "s3", "ls", "s3://corp-prod-assets"}, Reason: "list buckets",
		AWS:         &awsID{Profile: "demo-admin", AccountID: "210987654321", RoleName: "AWSReservedSSO_AdministratorAccess_0123456789abcdef"},
		Credentials: []string{"AWS_ACCESS_KEY_ID"}, Session: &approvalSession{ID: "3b9f6d18", Status: "mismatch", Claims: "e91c55aa", HerdrPane: "p-9"}})
	ev(434, event{Context: "agent/broker", Action: `ROOT ["/usr/bin/systemctl","restart","the-broker"]`, Root: true, Reason: "deploy",
		Session: &approvalSession{ID: "aa", Status: "unverified", HerdrPane: "p-9"}})
	ev(435, event{Context: "natevick/dotfiles", Argv: []string{"make", "lint"}, Grantable: true, AllowAlwaysRule: "make lint", Session: &approvalSession{ID: "7c41e0a2", Status: "verified", HerdrPane: "p-3"}})
	ev(436, event{Context: "natevick/dotfiles", Argv: []string{"git", "push", "origin", "feat/x"}, Grantable: true, Credentials: []string{"GH_TOKEN", "OTHER"}})
	ev(437, event{Context: "natevick/dotfiles", Argv: []string{"npm", "publish"}, Credentials: []string{"NPM_TOKEN"}})
	in := func(d time.Duration) *int64 { v := at.Add(d).UnixMilli(); return &v }
	m.setGrants([]grant{
		{ID: "70313a79d2", Match: "git -C /srv/agent/repo push origin agent/fix-retries", ExpiresAt: in(7*time.Hour + 50*time.Minute), Uses: 4, Note: "retry fix", CreatedAt: at.Add(-time.Hour).UnixMilli(), Session: grantSession{Pinned: true, PID: 5, Starttime: 1, Label: "7c41e0a2"}},
		{ID: "a1b2c3d4e5", Match: "make lint", Uses: 31, Creds: []string{"GH_TOKEN"}, Profile: "demo"},
		{ID: "ffee0011", Match: "gh pr view * --json *", ExpiresAt: in(3 * time.Minute), Uses: 2, AWSProfile: "ops", AWSAccountID: "123", AWSRoleName: "ro"},
		{ID: "dead0000", Match: "ls **", ExpiresAt: in(-time.Minute), Session: grantSession{Pinned: true, PID: 6, Starttime: 1, Ended: true}},
	})
	m.activity = busyActivity(at)
	m.guardUntil = time.Time{}
	return m
}

func TestLayoutBreakpoints(t *testing.T) {
	for innerW, want := range map[int]layoutKind{79: layoutNarrow, 80: layoutSingle, 109: layoutSingle, 110: layoutTwoPane, 197: layoutTwoPane} {
		if got := layoutFor(innerW); got != want {
			t.Errorf("innerW %d: layout %d, want %d", innerW, got, want)
		}
	}
}

func TestFitLinesPadsAndClipsToExactlyWidthByHeight(t *testing.T) {
	long := cYellow.Render(strings.Repeat("x", 50))
	for _, tc := range []struct{ in string }{{""}, {"a"}, {"a\nb\nc\nd\ne\nf"}, {long + "\n" + long}} {
		out := fitLines(tc.in, 20, 4)
		if got := lipgloss.Height(out); got != 4 {
			t.Fatalf("height %d for %q", got, tc.in)
		}
		for i, line := range strings.Split(out, "\n") {
			if got := lipgloss.Width(line); got != 20 {
				t.Fatalf("line %d is %d wide for %q", i, got, tc.in)
			}
		}
	}
}

func TestWindowRowsKeepsTheSelectionVisibleAndWithinBudget(t *testing.T) {
	for n := 0; n <= 30; n++ {
		for lines := 1; lines <= 14; lines++ {
			for rowH := 1; rowH <= 3; rowH++ {
				for sel := 0; sel < max(n, 1); sel++ {
					start, end, above, below := windowRows(n, sel, lines, rowH)
					if n == 0 {
						if start != 0 || end != 0 {
							t.Fatalf("empty list windowed %d..%d", start, end)
						}
						continue
					}
					if sel < start || sel >= end {
						t.Fatalf("n=%d sel=%d lines=%d rowH=%d: window %d..%d hides the selection", n, sel, lines, rowH, start, end)
					}
					used := (end-start)*rowH + btoi(above > 0) + btoi(below > 0)
					if used > lines && end-start > 1 {
						t.Fatalf("n=%d sel=%d lines=%d rowH=%d: %d lines used", n, sel, lines, rowH, used)
					}
					if above != start || below != n-end {
						t.Fatalf("n=%d: hidden counts %d/%d for window %d..%d", n, above, below, start, end)
					}
				}
			}
		}
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestEveryTabFillsTheWindowExactlyAtEverySize(t *testing.T) {
	for _, sz := range layoutSizes {
		w, h := sz[0], sz[1]
		for tab := 0; tab < tabCount; tab++ {
			for name, setup := range map[string]func(model) model{
				"empty":   func(m model) model { m.reqs, m.selID = nil, 0; m.grants, m.sessions = nil, nil; return m },
				"busy":    func(m model) model { return m },
				"flash":   func(m model) model { m.setFlash(flashErr, strings.Repeat("long flash ", 30)); return m },
				"marked":  func(m model) model { m, _ = pressNow(m, "*"); return m },
				"armed":   func(m model) model { m.armID, m.armDecision = m.selID, "always"; return m },
				"help":    func(m model) model { m.helpOn = true; return m },
				"offline": func(m model) model { m.conn = nil; return m },
				"bypassed": func(m model) model {
					exp := clock().Add(time.Hour).UnixMilli()
					m.modeName, m.modeExp = "bypass", &exp
					return m
				},
			} {
				m := busyModel(t, w, h)
				m.tab = tab
				m = setup(m)
				out := m.screen()
				if got := lipgloss.Height(out); got != h {
					t.Errorf("%dx%d tab %d %s: frame is %d rows, want %d", w, h, tab, name, got, h)
				}
				for i, line := range strings.Split(out, "\n") {
					if got := lipgloss.Width(line); got != w {
						t.Errorf("%dx%d tab %d %s: line %d is %d cols, want %d", w, h, tab, name, i, got, w)
						break
					}
				}
			}
		}
	}
}

type sgr struct{ bg bool }

func (s *sgr) apply(params string) {
	toks := strings.Split(params, ";")
	for i := 0; i < len(toks); i++ {
		switch toks[i] {
		case "", "0", "49":
			s.bg = false
		case "48":
			s.bg = true
			if i+1 < len(toks) && toks[i+1] == "2" {
				i += 4
			} else {
				i += 2
			}
		case "38":
			if i+1 < len(toks) && toks[i+1] == "2" {
				i += 4
			} else {
				i += 2
			}
		}
	}
}

func unpaintedCell(line string) (col int, ok bool) {
	var st sgr
	col = 0
	for i := 0; i < len(line); {
		if line[i] == 0x1b && i+1 < len(line) && line[i+1] == '[' {
			j := i + 2
			for j < len(line) && line[j] != 'm' {
				j++
			}
			st.apply(line[i+2 : j])
			i = j + 1
			continue
		}
		r := []rune(line[i:])[0]
		if !st.bg {
			return col, true
		}
		col += lipgloss.Width(string(r))
		i += len(string(r))
	}
	return 0, false
}

func TestEveryCellOfEveryTabKeepsTheBackgroundPainted(t *testing.T) {
	for _, sz := range layoutSizes {
		w, h := sz[0], sz[1]
		for tab := 0; tab < tabCount; tab++ {
			for _, keys := range [][]string{nil, {"j", " "}, {"g"}, {"c"}, {"x"}, {"b"}, {"d"}} {
				withColor(t)
				m := busyModel(t, w, h)
				m.tab = tab
				for _, k := range keys {
					m, _ = pressNow(m, k)
				}
				for i, line := range strings.Split(m.View(), "\n") {
					if col, bad := unpaintedCell(line); bad {
						t.Fatalf("%dx%d tab %d keys %v: row %d col %d has no background:\n%s", w, h, tab, keys, i, col, stripANSI(line))
					}
				}
			}
		}
	}
}

func TestBackgroundDetectorSeesAnUnpaintedCell(t *testing.T) {
	if col, bad := unpaintedCell("\x1b[48;2;1;2;3mab\x1b[0mc"); !bad || col != 2 {
		t.Fatalf("a cell after a reset slipped through: col %d bad %v", col, bad)
	}
	if _, bad := unpaintedCell("\x1b[38;2;0;0;0;48;2;1;2;3mab\x1b[0m\x1b[48;2;1;2;3mc\x1b[0m"); bad {
		t.Fatal("a repainted cell was reported")
	}
}

func detailPane(m model) string {
	cut := 0
	if m.layout() == layoutTwoPane {
		cut = 2 + listWidth(m.innerW()) + 3
	}
	var out []string
	for _, line := range strings.Split(stripANSI(m.screen()), "\n") {
		runes := []rune(line)
		if len(runes) > cut {
			out = append(out, strings.TrimRight(string(runes[cut:]), " │"))
		}
	}
	return strings.Join(out, "\n")
}

func flatPane(m model) string {
	return strings.Join(strings.Fields(detailPane(m)), " ")
}

func busyActivity(at time.Time) []string {
	line := func(ago time.Duration, v map[string]any) string {
		v["timestamp"] = at.Add(-ago).UTC().Format(time.RFC3339Nano)
		b, _ := json.Marshal(v)
		return string(b)
	}
	return []string{
		line(40*time.Minute, map[string]any{"action": "git status", "decision": "allow", "decisionReason": "Allowed by policy rule", "result": map[string]any{"exitCode": 0, "durationMs": 120}}),
		line(30*time.Minute, map[string]any{"action": "psql -c 'select 1'", "decision": "approved", "decisionReason": "Approved by the operator", "profile": "demo", "requestId": 11, "session": map[string]any{"id": "7c41e0a2", "status": "verified"}, "result": map[string]any{"exitCode": 0, "durationMs": 61000}}),
		line(20*time.Minute, map[string]any{"action": "grant use: make lint", "decision": "grant-use", "grantId": "a1b2c3d4e5", "decisionReason": "a1b2c3d4e5 expires never uses 31 · all sessions", "requestId": 12}),
		line(20*time.Minute, map[string]any{"action": "make lint", "decision": "allow", "decisionReason": "Allowed by grant a1b2c3d4e5", "grantId": "a1b2c3d4e5", "requestId": 12, "result": map[string]any{"exitCode": 2, "durationMs": 4500}}),
		line(10*time.Minute, map[string]any{"action": "rm -rf /tmp/x", "decision": "denied", "decisionReason": "Denied by the operator", "requestId": 13}),
		line(5*time.Minute, map[string]any{"action": "mode", "decision": "mode", "decisionReason": "bypass for 900000", "mode": "bypass"}),
	}
}
