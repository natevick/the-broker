package main

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func TestDurationChipsMoveWithinPresetsAndEnterCustom(t *testing.T) {
	for _, tc := range []struct {
		set       chipSet
		from      string
		delta     int
		want      string
		wantIndex int
	}{
		{grantDurations, "15m", 1, "1h", 1},
		{grantDurations, "1h", -1, "15m", 0},
		{grantDurations, "15m", -1, "15m", 0},
		{grantDurations, "until-midnight", 1, "indefinite", 4},
		{grantDurations, "indefinite", 1, "", 5},
		{grantDurations, "", 1, "", 5},
		{grantDurations, "30m", 1, "30m", 5},
		{grantDurations, "30m", -1, "indefinite", 4},
		{bypassDurations, "until-midnight", 1, "", 4},
	} {
		got := tc.set.step(tc.from, tc.delta)
		if got != tc.want || tc.set.index(got) != tc.wantIndex {
			t.Errorf("%q %+d: %q (chip %d), want %q (chip %d)", tc.from, tc.delta, got, tc.set.index(got), tc.want, tc.wantIndex)
		}
	}
	for _, set := range []chipSet{grantDurations, bypassDurations} {
		for _, v := range set.values[:set.custom()] {
			if _, _, ok := expiryOf(v, time.Now()); !ok {
				t.Errorf("preset %q is not a valid duration", v)
			}
		}
		if len(set.labels) != len(set.values) {
			t.Fatal("labels and values drifted")
		}
	}
}

func focusField(m model, id int) model {
	for m.editor.fields[m.editor.focus] != id {
		m, _ = press(m, "tab")
	}
	return m
}

func TestEditorDurationChipsDriveTheWireAndACustomFieldTypes(t *testing.T) {
	m, sent := windowClient(t)
	m.tab = tabGrants
	m, _ = press(m, "c")
	m = typeText(m, "ls")
	m = focusField(m, fieldDuration)
	m, _ = press(m, "right")
	m, _ = press(m, "right")
	if m.editor.duration() != "8h" || !strings.Contains(flatPane(m), "for 8h") {
		t.Fatalf("chips did not set 8h: %q\n%s", m.editor.duration(), m.View())
	}
	for range 3 {
		m, _ = press(m, "right")
	}
	if m.editor.duration() != "" || !strings.Contains(m.View(), "custom") {
		t.Fatalf("custom chip: %q\n%s", m.editor.duration(), m.View())
	}
	m = typeText(m, "45")
	if m.editor.duration() != "45" || !strings.Contains(flatPane(m), "for 45m") {
		t.Fatalf("a bare number is minutes: %q\n%s", m.editor.duration(), flatPane(m))
	}
	m, _ = press(m, "ctrl+s")
	if got := decodeLine(t, waitLines(t, sent, 1)[0]); got["duration"] != float64(45*60*1000) {
		t.Fatalf("wire %#v", got)
	}
}

func TestBareNumbersAreMinutesInEveryDurationEntry(t *testing.T) {
	for in, want := range map[string]int64{"1": 60_000, "45": 2_700_000, "1500": 90_000_000} {
		if got := durationWire(in); got != want {
			t.Errorf("durationWire(%q) = %v, want %d", in, got, want)
		}
	}
	if got := durationWire("0"); got != "0" {
		t.Errorf("zero minutes was accepted: %v", got)
	}
	if got := durationWire("500ms"); got != int64(500) {
		t.Errorf("an explicit unit changed: %v", got)
	}
	if got := durationPhrase("90"); got != "for 1h" && got != "for 90m" {
		t.Errorf("phrase %q", got)
	}
}

func TestWildcardCalloutNamesTheToken(t *testing.T) {
	for in, want := range map[string]string{
		"git status":             "",
		"git push *":             "`*` (token 3) matches any one argument",
		"git status **":          "`**` matches every remaining argument",
		"gh pr view * --json *":  "`*` (token 4) matches any one argument · `*` (token 6) matches any one argument",
		"git push origin feat/*": "`feat/*` (token 4) matches any text inside that one argument",
		"a * b * c * d * e *":    "`*` (token 2) matches any one argument · `*` (token 4) matches any one argument · `*` (token 6) matches any one argument · …",
		"echo '*'":               "`'*'` (token 2) matches any text inside that one argument",
	} {
		if got := wildcardCallout(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestQuotedPrefillDoesNotWarnAboutAWildcard(t *testing.T) {
	for in, want := range map[string]string{
		`echo "*"`:                  "",
		`psql -c "SELECT * FROM t"`: "",
		`psql -c "a" *`:             "`*` (token 4) matches any one argument",
	} {
		if got := wildcardCallout(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestEditorShowsTheWholeRequestAndNeverTheOldPreview(t *testing.T) {
	m, _ := windowClient(t)
	m.w, m.h = 100, 40
	sql := "SELECT a.id, a.email, a.created_at FROM accounts a WHERE a.created_at > now() - interval 'x' ORDER BY a.id DESC LIMIT 50 -- TAILWORD"
	m = step(m, addMsg{RequestID: 3, Grantable: true, Argv: []string{"psql", "-c", sql}})
	m, _ = press(m, "g")
	view := strings.Join(strings.Fields(boxToSpace(m.View())), " ")
	if !strings.Contains(view, "Request psql -c 'SELECT a.id") || !strings.Contains(view, "TAILWORD'") {
		t.Fatalf("the request is not shown in full:\n%s", m.View())
	}
	if strings.Contains(m.View(), "preview") {
		t.Fatalf("the old preview row is back:\n%s", m.View())
	}
}

func TestEditorFieldWidthsFollowTheWindowAndTheLeftEdgeShowsAnEllipsis(t *testing.T) {
	m, _ := windowClient(t)
	m.tab = tabGrants
	for _, sz := range layoutSizes {
		m.w, m.h = sz[0], sz[1]
		m.editor = nil
		m, _ = press(m, "c")
		w, _ := m.editorArea()
		if got := m.editor.inputs[fieldPattern].Width; got != max(8, w-fieldLabelCols-2) {
			t.Fatalf("%dx%d: pattern width %d for an editor area of %d", sz[0], sz[1], got, w)
		}
	}
	next, _ := m.Update(tea.WindowSizeMsg{Width: 201, Height: 50})
	m = next.(model)
	w, _ := m.editorArea()
	if got := m.editor.inputs[fieldPattern].Width; got != max(8, w-fieldLabelCols-2) {
		t.Fatalf("a resize left the editor at width %d", got)
	}

	f := newField(500)
	f.Width = 20
	f.Focus()
	f.SetValue("aws ec2 describe-instances --region us-east-1 --output json")
	view := stripANSI(f.View())
	if !strings.HasPrefix(view, "…") || strings.HasSuffix(view, "…") || len([]rune(view)) != 20 {
		t.Fatalf("scrolled field %q", view)
	}
	f.cursor = 0
	if view = stripANSI(f.View()); strings.HasPrefix(view, "…") || !strings.HasSuffix(view, "…") {
		t.Fatalf("field at the start %q", view)
	}
	f.Blur()
	if view = f.View(); !strings.HasSuffix(view, "…") || len([]rune(view)) != 20 {
		t.Fatalf("unfocused long field %q", view)
	}
}

func TestSubmitIsRefusedWhenTheRequestIsCutOffInTheEditor(t *testing.T) {
	c := newClockAt(t)
	m, sent := windowClient(t)
	m.w, m.h = 80, 14
	huge := strings.Repeat("word ", 200)
	m = step(m, addMsg{RequestID: 3, Grantable: true, Argv: []string{"run", huge}})
	c.advance(t, guardFor+time.Millisecond)
	m, _ = pressNow(m, "g")
	if !m.editorCut() || !strings.Contains(stripANSI(m.screen()), "the request is cut off here") {
		t.Fatalf("cut not flagged:\n%s", stripANSI(m.screen()))
	}
	m, _ = pressNow(m, "ctrl+s")
	if len(sent()) != 0 || m.editor == nil || m.editor.err != editorCutRefusal {
		t.Fatalf("submitted a grant+approve for a cut-off request: %q err %q", sent(), m.editor.err)
	}
}

func TestEditorKeepsTheFocusedFieldOnScreenWhenTheWindowIsShort(t *testing.T) {
	m, _ := windowClient(t)
	m.w, m.h = 80, 20
	m.tab = tabGrants
	m, _ = press(m, "c")
	for _, id := range m.editor.fields {
		m = focusField(m, id)
		view := stripANSI(m.screen())
		if !strings.Contains(view, fieldTitles[id]) && id != fieldDuration {
			t.Fatalf("focused %s is off screen:\n%s", fieldTitles[id], view)
		}
		if id == fieldDuration && !strings.Contains(view, "Duration") {
			t.Fatalf("focused duration is off screen:\n%s", view)
		}
	}
}

func TestALongPrefillIsKeptWholeInThePatternField(t *testing.T) {
	m, _ := windowClient(t)
	m.w, m.h = 100, 40
	argv := []string{"terraform", "apply", "-var=" + strings.Repeat("a", 480), "-target=module.x", "-refresh-only"}
	m = step(m, addMsg{RequestID: 4, Grantable: true, Argv: argv})
	m, _ = press(m, "g")
	if m.editor == nil {
		t.Fatal("the editor did not open")
	}
	want, _ := patternPrefill(argv)
	if got := m.editor.pattern(); got != want || !strings.HasSuffix(got, "-refresh-only") {
		t.Fatalf("the prefill was cut: %d of %d runes", len([]rune(got)), len([]rune(want)))
	}
}
