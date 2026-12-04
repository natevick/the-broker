package main

import (
	"strings"
	"testing"
	"time"
)

func grantIDs(m model) string {
	var ids []string
	for _, g := range m.grants {
		ids = append(ids, g.ID)
	}
	return strings.Join(ids, ",")
}

func TestGrantsSortByExpiryWithIndefiniteLastAndSelectionFollowsTheID(t *testing.T) {
	at := time.Unix(1_700_000_000, 0)
	pinClock(t, at)
	in := func(d time.Duration) *int64 { v := at.Add(d).UnixMilli(); return &v }
	m := quietModel(t)
	m.setGrants([]grant{{ID: "never"}, {ID: "late", ExpiresAt: in(time.Hour)}, {ID: "soon", ExpiresAt: in(time.Minute)}, {ID: "past", ExpiresAt: in(-time.Minute)}})
	if got := grantIDs(m); got != "past,soon,late,never" {
		t.Fatalf("order %s", got)
	}
	m.gcursor = 2
	m.setGrants([]grant{{ID: "never"}, {ID: "new", ExpiresAt: in(time.Second)}, {ID: "late", ExpiresAt: in(time.Hour)}})
	if g := m.selectedGrant(); g == nil || g.ID != "late" || grantIDs(m) != "new,late,never" {
		t.Fatalf("selection did not follow the grant: %s %+v", grantIDs(m), g)
	}
	m.setGrants([]grant{{ID: "only"}})
	if g := m.selectedGrant(); g == nil || g.ID != "only" {
		t.Fatalf("selection after the grant disappeared: %+v", g)
	}
}

func TestGrantRowsAlwaysShowTheTimeLeftColumnAndToneIt(t *testing.T) {
	withColor(t)
	at := time.Unix(1_700_000_000, 0)
	pinClock(t, at)
	in := func(d time.Duration) *int64 { v := at.Add(d).UnixMilli(); return &v }
	long := strings.Repeat("very-long-pattern ", 12)
	m := quietModel(t)
	m.setGrants([]grant{
		{ID: "12345678", Match: long, ExpiresAt: in(7*time.Hour + 50*time.Minute)},
		{ID: "soon0000", Match: "ls", ExpiresAt: in(3 * time.Minute)},
		{ID: "gone0000", Match: "pwd", ExpiresAt: in(-time.Second)},
		{ID: "ended000", Match: "id", Session: grantSession{Pinned: true, PID: 5, Starttime: 1, Ended: true}},
		{ID: "forever0", Match: "date"},
	})
	for _, w := range []int{60, 80, 100, 141} {
		m.w, m.h = w, 40
		rowH := m.grantRowH()
		for i := range m.grants {
			line := stripANSI(m.grantRow(i, m.innerW()-3, rowH)[0])
			if len([]rune(line)) != m.innerW()-3 || !strings.HasPrefix(string([]rune(line)[1:]), m.grants[i].ID[:min(8, len(m.grants[i].ID))]) {
				t.Fatalf("width %d row %d is %d wide: %q", w, i, len([]rune(line)), line)
			}
		}
		want := map[string]string{"12345678": "7h50m left", "soon0000": "3m left", "gone0000": "expired", "ended000": "ended", "forever0": "indefinite"}
		for i, g := range m.grants {
			if line := stripANSI(m.grantRow(i, m.innerW()-3, rowH)[0]); !strings.HasSuffix(line, want[g.ID]) {
				t.Fatalf("width %d: %s does not end with %q: %q", w, g.ID, want[g.ID], line)
			}
		}
	}
	cell := func(id string) string {
		for i, g := range m.grants {
			if g.ID == id {
				_, style := grantLeftCell(m.grants[i])
				return style.Render("x")
			}
		}
		return ""
	}
	if cell("soon0000") != cYellow.Render("x") || cell("gone0000") != cRed.Render("x") || cell("ended000") != cRed.Render("x") || cell("12345678") != cDim.Render("x") {
		t.Fatal("time-left tones are wrong")
	}
}

func TestGrantDetailShowsEveryField(t *testing.T) {
	at := time.Date(2026, 10, 16, 12, 0, 0, 0, time.Local)
	pinClock(t, at)
	exp := at.Add(7*time.Hour + 50*time.Minute).UnixMilli()
	m := quietModel(t)
	m.w, m.h = 141, 40
	m.tab = tabGrants
	m.setGrants([]grant{{
		ID: "70313a79", Match: "git -C /srv/agent/repo push origin agent/fix-retries", ExpiresAt: &exp, Uses: 4, Note: "retry fix",
		Creds: []string{"GH_TOKEN"}, Profile: "demo", AWSProfile: "ops", AWSAccountID: "123", AWSRoleName: "ro",
		CreatedAt: at.Add(-time.Hour).UnixMilli(), Session: grantSession{Pinned: true, PID: 5, Starttime: 1, Label: "7c41e0a2"},
	}})
	flat := flatPane(m)
	for _, want := range []string{
		"Pattern git -C /srv/agent/repo push origin agent/fix-retries", "Scope session 7c41e0a2", "Creds GH_TOKEN", "Profile demo", "AWS ops 123 ro",
		"Expires Fri Oct 16 19:50 · 7h50m left", "Created Fri Oct 16 11:00", "Uses 4", "Note retry fix",
		"Set expiry x", "Edit e", "Revoke r", "New c",
	} {
		if !strings.Contains(flat, want) {
			t.Fatalf("missing %q:\n%s", want, detailPane(m))
		}
	}
}

func TestRevokePromptNamesTheGrantInTheFooterAndEnterConfirms(t *testing.T) {
	m, sent := windowClient(t)
	m.tab = tabGrants
	m.setGrants([]grant{{ID: "70313a79", Match: "git -C /srv/agent/repo push origin agent/fix-retries"}})
	m, _ = press(m, "r")
	lines := strings.Split(stripANSI(m.screen()), "\n")
	footer := lines[len(lines)-2]
	if !strings.Contains(footer, "revoke 70313a79 (git -C /srv/agent/repo push origin agent/fix-retries)?") || !strings.Contains(footer, "Enter confirm · Esc cancel") {
		t.Fatalf("footer %q", footer)
	}
	m, _ = press(m, "enter")
	if got := decodeLine(t, waitLines(t, sent, 1)[0]); got["type"] != "grant.revoke" || got["id"] != "70313a79" {
		t.Fatalf("%#v", got)
	}
}

func TestGrantsListWindowsAndSingleColumnEnterOpensTheDetail(t *testing.T) {
	m, _ := windowClient(t)
	m.w, m.h = 100, 24
	m.tab = tabGrants
	var gs []grant
	for i := range 20 {
		gs = append(gs, grant{ID: string(rune('a'+i)) + "0000000", Match: "cmd " + string(rune('a'+i))})
	}
	m.setGrants(gs)
	for range 12 {
		m, _ = press(m, "j")
	}
	view := stripANSI(m.screen())
	if !strings.Contains(view, "m0000000") || !strings.Contains(view, "▲ ") || !strings.Contains(view, "▼ ") || strings.Contains(view, "Pattern") {
		t.Fatalf("single column list:\n%s", view)
	}
	m, _ = press(m, "enter")
	view = stripANSI(m.screen())
	if !strings.Contains(view, "Pattern cmd m") && !strings.Contains(strings.Join(strings.Fields(view), " "), "Pattern cmd m") {
		t.Fatalf("enter did not open the detail:\n%s", view)
	}
}
