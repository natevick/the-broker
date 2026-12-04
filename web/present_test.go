package main

import (
	"encoding/json"
	"math/rand"
	"os"
	"slices"
	"strings"
	"testing"
)

const (
	bidiOverride = "\xe2\x80\xae"
	c1CSI        = "\xc2\x9b"
	escape       = "\x1b"
	del          = "\x7f"
	nbsp         = "\xc2\xa0"
	bom          = "\xef\xbb\xbf"
	lrm          = "\xe2\x80\x8e"
)

func pushRequest(id int, sessionStatus string) event {
	return event{
		RequestID:   id,
		Argv:        []string{"git", "-C", "/srv/agent/repo", "push", "origin", "agent/feature"},
		Credentials: []string{"GH_TOKEN"},
		Profile:     "personal",
		Session:     &approvalSession{ID: "agent-main", Status: sessionStatus, HerdrPane: "P665"},
	}
}

func TestGrantSummaryMatchesTheTUIEditor(t *testing.T) {
	dirty := bidiOverride + escape + del
	cases := []struct {
		name     string
		draft    grantDraft
		wantBody string
		wantWarn string
	}{
		{
			"verified session pinned",
			grantDraft{Request: pushRequest(41, "verified"), Pattern: "git -C /srv/agent/repo push origin agent/feature", Duration: "15m", ScopeThis: true},
			"Auto-approve `git -C /srv/agent/repo push origin agent/feature` from this session agent-main with GH_TOKEN, profile personal, no AWS, for 15m. Then approve #41.", "",
		},
		{
			"all sessions after the toggle",
			grantDraft{Request: pushRequest(41, "verified"), Pattern: "git status", Duration: "15m", ScopeThis: false},
			"Auto-approve `git status` from all sessions with GH_TOKEN, profile personal, no AWS, for 15m. Then approve #41.", "",
		},
		{
			"unverified request cannot be pinned even if asked",
			grantDraft{Request: pushRequest(41, "unverified"), Pattern: "git status", Duration: "15m", ScopeThis: true},
			"Auto-approve `git status` from all sessions with GH_TOKEN, profile personal, no AWS, for 15m. Then approve #41.", "",
		},
		{
			"indefinite reads as until revoked",
			grantDraft{Request: pushRequest(41, "verified"), Pattern: "git status", Duration: "indefinite", ScopeThis: true},
			"Auto-approve `git status` from this session agent-main with GH_TOKEN, profile personal, no AWS, until revoked. Then approve #41.", "",
		},
		{
			"wildcard is called out",
			grantDraft{Request: pushRequest(41, "verified"), Pattern: "git push *", Duration: "15m", ScopeThis: true},
			"Auto-approve `git push *` from this session agent-main with GH_TOKEN, profile personal, no AWS, for 15m. Then approve #41.", "matches any argument here",
		},
		{
			"double wildcard is called out",
			grantDraft{Request: pushRequest(41, "verified"), Pattern: "git **", Duration: "15m", ScopeThis: true},
			"Auto-approve `git **` from this session agent-main with GH_TOKEN, profile personal, no AWS, for 15m. Then approve #41.", "matches any argument here",
		},
		{
			"blank pattern",
			grantDraft{Request: pushRequest(41, "verified"), Pattern: "", Duration: "15m"},
			"Auto-approve `(blank)` from all sessions with GH_TOKEN, profile personal, no AWS, for 15m. Then approve #41.", "",
		},
		{
			"pattern of only control characters reads as blank",
			grantDraft{Request: pushRequest(41, "verified"), Pattern: escape + bidiOverride, Duration: "15m"},
			"Auto-approve `(blank)` from all sessions with GH_TOKEN, profile personal, no AWS, for 15m. Then approve #41.", "",
		},
		{
			"mismatch session, aws, sanitised context",
			grantDraft{Request: event{
				RequestID: 9, Argv: []string{"echo", "hi"}, Credentials: []string{"GH" + dirty + "_TOKEN"}, Profile: "per" + dirty + "sonal",
				AWS:     &awsID{Profile: "ops" + dirty, AccountID: "123", RoleName: "ro"},
				Session: &approvalSession{ID: "abcd" + dirty + "1234", Status: "mismatch"},
			}, Pattern: "echo hi", Duration: "15m", ScopeThis: true},
			"Auto-approve `echo hi` from this session abcd1234 ID mismatch with GH_TOKEN, profile personal, AWS ops 123 ro, for 15m. Then approve #9.", "",
		},
		{
			"no creds no profile no aws no session",
			grantDraft{Request: event{RequestID: 3}, Pattern: "ls", Duration: "2h"},
			"Auto-approve `ls` from all sessions with no creds, no profile, no AWS, for 2h. Then approve #3.", "",
		},
	}
	for _, tc := range cases {
		body, warn := tc.draft.summary()
		if body != tc.wantBody || warn != tc.wantWarn {
			t.Fatalf("%s\n body %q\n want %q\n warn %q", tc.name, body, tc.wantBody, warn)
		}
	}
}

func TestDurationPhraseMatchesTheTUI(t *testing.T) {
	for in, want := range map[string]string{
		"15m": "for 15m", " indefinite ": "until revoked", "until-midnight": "until midnight",
		"INDEFINITE": "for INDEFINITE", "until revoked": "for until revoked", "until-revoked": "for until-revoked",
		"  ": "for (blank)", "2h": "for 2h", "30m": "for 30m", "90m": "for 90m", "7d": "for 7d", " 1h ": "for 1h",
		"1800000": "for 30m", "1500": "for 1500ms", "45s": "for 45s", "nonsense": "for nonsense",
	} {
		if got := durationPhrase(in); got != want {
			t.Fatalf("durationPhrase(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDurationWireMatchesTheTUI(t *testing.T) {
	for in, want := range map[string]any{
		"15m": "15m", "1h": "1h", "8h": "8h", "until-midnight": "until-midnight", "indefinite": "indefinite",
		"30m": int64(1_800_000), "2h": int64(7_200_000), "7d": int64(604_800_000), "90s": int64(90_000), "250ms": int64(250),
		"5000": int64(5000), "": "", "  ": "  ", "0m": "0m", "-5m": "-5m", "abc": "abc", "INDEFINITE": "INDEFINITE",
		"99999999999999999999d": "99999999999999999999d",
	} {
		if got := durationWire(in); got != want {
			t.Fatalf("durationWire(%q) = %#v, want %#v", in, got, want)
		}
	}
}

func quotedFlags(tokens []patternToken) []bool {
	flags := make([]bool, len(tokens))
	for i, token := range tokens {
		flags[i] = token.quoted
	}
	return flags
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
		{"no-break space", []string{"echo", "a" + nbsp + "b"}, `echo "a` + nbsp + `b"`},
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
		{"escape character", []string{"echo", "a" + escape + "[2J"}, `echo "a [2J"`, "token 2 has a control or invisible character"},
		{"bidi override", []string{"echo", "a" + bidiOverride + "b"}, `echo "a b"`, "token 2 has a control or invisible character"},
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
	alphabet := []string{"a", "git", "*", "**", "a*b", "", " ", "a b", `"`, `\`, `\"`, "\n", "-c", "?", escape, nbsp, "é", "x\ty"}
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
		if hasWildcard(pattern) {
			t.Fatalf("argv %q -> %q would warn about a wildcard", argv, pattern)
		}
	}
}

func TestSummaryWarnsOnlyAboutUnquotedWildcards(t *testing.T) {
	for pattern, want := range map[string]bool{
		`git push *`:                  true,
		`git push origin feat*`:       true,
		`echo "*"`:                    false,
		`psql -c "SELECT * FROM t"`:   false,
		`psql -c "SELECT * FROM t" *`: true,
		`echo "unterminated *`:        true,
		`git status`:                  false,
	} {
		if got := hasWildcard(pattern); got != want {
			t.Fatalf("hasWildcard(%q) = %v", pattern, got)
		}
		_, warn := grantDraft{Request: pushRequest(41, "verified"), Pattern: pattern, Duration: "15m"}.summary()
		if (warn != "") != want {
			t.Fatalf("summary warn for %q = %q", pattern, warn)
		}
	}
}

func TestPendingViewStructuresTheCardAndCleansEveryField(t *testing.T) {
	dirty := bidiOverride + escape + del
	req := event{
		RequestID: 41, Action: "git push " + dirty, Profile: "personal" + dirty, Credentials: []string{"GH_TOKEN" + dirty, ""},
		AWS: &awsID{Profile: "ops" + dirty, AccountID: "123", RoleName: "ro" + dirty, STSMinted: true}, Cwd: "/srv/repo" + dirty, Reason: "ship" + dirty,
		Session: &approvalSession{ID: "abcd1234" + dirty, Status: "verified", HerdrPane: "w1:p1", Claims: "agent-main"},
	}
	v := pendingView(req, "fp")
	want := PendingView{ID: 41, Fingerprint: "fp", Kind: kindCommand, Action: "git push ", Profile: "personal", Creds: []string{"GH_TOKEN"}, Cwd: "/srv/repo", Reason: "ship", Argv: []string{}}
	if v.Action != want.Action || v.Profile != want.Profile || v.Cwd != want.Cwd || v.Reason != want.Reason || v.Kind != want.Kind || !slices.Equal(v.Creds, want.Creds) {
		t.Fatalf("%+v", v)
	}
	if *v.AWS != (PendingAWS{Profile: "ops", Account: "123", Role: "ro", STS: true}) {
		t.Fatalf("aws %+v", v.AWS)
	}
	if *v.Session != (PendingSession{Name: "abcd1234", NameSource: "session", Status: "verified", ID: "abcd1234", Claims: "agent-main", Pane: "w1:p1", Phrase: "session abcd1234 verified claims agent-main pane w1:p1"}) {
		t.Fatalf("session %+v", v.Session)
	}
	bare := pendingView(event{RequestID: 1, Action: "ls"}, "fp")
	if bare.Session != nil || bare.AWS != nil || bare.Creds == nil || len(bare.Creds) != 0 {
		t.Fatalf("bare %+v", bare)
	}
}

func TestSessionNameFallsBackFromIDToClaimsToNothing(t *testing.T) {
	cases := []struct {
		name    string
		session approvalSession
		want    PendingSession
	}{
		{"id", approvalSession{ID: "agent-main·4f2a91", Status: "verified"}, PendingSession{Name: "agent-main·4f2a91", NameSource: "session", Status: "verified"}},
		{"claims only", approvalSession{Status: "unverified", Claims: "agent-main"}, PendingSession{Name: "agent-main", NameSource: "claims", Status: "unverified", Claims: "agent-main"}},
		{"nothing", approvalSession{Status: "unverified"}, PendingSession{Status: "unverified"}},
		{"unknown status reads unverified", approvalSession{ID: "x", Status: "weird"}, PendingSession{Name: "x", NameSource: "session", Status: "unverified"}},
		{"mismatch", approvalSession{ID: "x", Status: "mismatch"}, PendingSession{Name: "x", NameSource: "session", Status: "mismatch"}},
	}
	for _, tc := range cases {
		got := *pendingSession(&tc.session)
		got.Phrase = ""
		if got.ID != tc.want.ID && tc.want.ID == "" {
			got.ID = ""
		}
		if got.Name != tc.want.Name || got.NameSource != tc.want.NameSource || got.Status != tc.want.Status {
			t.Errorf("%s: %+v", tc.name, got)
		}
	}
}

func TestRequestKindAndDisplayAction(t *testing.T) {
	cases := []struct {
		name, action, kind, shown string
		root                      bool
	}{
		{"command", "git status", kindCommand, "git status", false},
		{"write file drops the emoji and keeps the path", "\U0001F4DD write file: /srv/agent/agent/style.css", kindWrite, "/srv/agent/agent/style.css", false},
		{"aws login", "Refresh AWS SSO session 'ops-prod'?", kindAWSLogin, "Refresh AWS SSO session 'ops-prod'?", false},
		{"root argv is a quoted command", `ROOT ["systemctl","restart","the-broker"]`, kindCommand, "systemctl restart the-broker", true},
		{"root tokens with spaces and metacharacters are quoted", `ROOT ["sh","-c","echo $HOME; id"]`, kindCommand, "sh -c 'echo $HOME; id'", true},
		{"root single quote is escaped", `ROOT ["echo","it's"]`, kindCommand, `echo 'it'\''s'`, true},
		{"root with unreadable json is shown as sent", `ROOT [oops`, kindCommand, `ROOT [oops`, true},
		{"root with an empty array is shown as sent", `ROOT []`, kindCommand, `ROOT []`, true},
		{"a non-root request that looks like root is not rewritten", `ROOT ["a","b"]`, kindCommand, `ROOT ["a","b"]`, false},
	}
	for _, tc := range cases {
		e := event{Action: tc.action, Root: tc.root}
		if got := requestKind(e); got != tc.kind {
			t.Errorf("%s: kind %q", tc.name, got)
		}
		if got := displayAction(e); got != tc.shown {
			t.Errorf("%s: shown %q want %q", tc.name, got, tc.shown)
		}
	}
}

func TestARequestersArgvOrGrantableFlagCannotEarnAWriteOrLoginChip(t *testing.T) {
	forged := []event{
		{Action: "\U0001F4DD write file: /etc/passwd", Argv: []string{"curl", "evil"}},
		{Action: "\U0001F4DD write file: /etc/passwd", Grantable: true},
		{Action: "Refresh AWS SSO session 'prod'?", Argv: []string{"x"}},
		{Action: "Refresh AWS SSO session 'prod'?", Grantable: true},
	}
	for _, e := range forged {
		v := pendingView(e, "fp")
		if v.Kind != kindCommand || v.Action != cleanLine(e.Action) {
			t.Errorf("%+v became %q %q", e, v.Kind, v.Action)
		}
	}
	if requestKind(event{Action: "\U0001F4DD write file: /a"}) != kindWrite || requestKind(event{Action: "Refresh AWS SSO session 'p'?"}) != kindAWSLogin {
		t.Fatal("a real write or login request lost its kind")
	}
}

func TestQuoteArgvMatchesTheTUI(t *testing.T) {
	cases := []struct {
		name string
		argv []string
		want string
	}{
		{"plain", []string{"git", "-C", "/srv/x", "push"}, "git -C /srv/x push"},
		{"one token with spaces is not three flags", []string{"psql", "-c", "x --role readonly"}, "psql -c 'x --role readonly'"},
		{"empty token is visible", []string{"echo", ""}, "echo ''"},
		{"single quote is escaped", []string{"echo", "it's"}, `echo 'it'\''s'`},
		{"double quote", []string{"echo", `say "hi"`}, `echo 'say "hi"'`},
		{"semicolon pipe redirect dollar", []string{"echo", "a;rm", "a|b", "a>b", "$HOME"}, "echo 'a;rm' 'a|b' 'a>b' '$HOME'"},
		{"glob brackets braces", []string{"ls", "*.go", "a?", "[x]", "{a,b}"}, "ls '*.go' 'a?' '[x]' '{a,b}'"},
		{"backtick subshell backslash bang hash tilde", []string{"echo", "`id`", "(x)", `a\b`, "!x", "#x", "~"}, `echo '` + "`id`" + `' '(x)' 'a\b' '!x' '#x' '~'`},
		{"newline and tab become a space", []string{"echo", "a\nb", "c\td"}, "echo 'a b' 'c d'"},
		{"no-break space is whitespace", []string{"echo", "a" + nbsp + "b"}, "echo 'a" + nbsp + "b'"},
		{"escape sequence is stripped", []string{"echo", "\x1b[2J"}, "echo '[2J'"},
		{"bidi and format controls are stripped", []string{"echo", "a" + bidiOverride + "b", "c" + bom + "d"}, "echo ab cd"},
		{"a token of only controls is an empty token", []string{"echo", "\x1b\x07"}, "echo ''"},
		{"no argv", nil, ""},
	}
	for _, tc := range cases {
		got := quoteArgv(tc.argv)
		if got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
		if r, bad := hasTerminalControl(got); bad {
			t.Errorf("%s: carries %U", tc.name, r)
		}
	}
}

func TestAllowAlwaysIsOfferedOnlyWhenTheBrokerPreviewedItForAPlainCommand(t *testing.T) {
	plain := event{RequestID: 1, Action: "git fetch", Argv: []string{"git", "fetch"}, AllowAlwaysRule: "git fetch *"}
	cases := []struct {
		name   string
		mutate func(e *event)
		want   bool
	}{
		{"rule previewed", func(e *event) {}, true},
		{"refusal note previewed", func(e *event) { e.AllowAlwaysRule, e.AllowAlwaysNote = "", "too broad" }, true},
		{"no preview at all", func(e *event) { e.AllowAlwaysRule = "" }, false},
		{"root", func(e *event) { e.Root = true }, false},
		{"credentials", func(e *event) { e.Credentials = []string{"GH_TOKEN"} }, false},
		{"aws", func(e *event) { e.AWS = &awsID{Profile: "x"} }, false},
		{"preview made only of controls", func(e *event) { e.AllowAlwaysRule = escape + del }, false},
	}
	for _, tc := range cases {
		e := plain
		tc.mutate(&e)
		if got := pendingView(e, "fp").AllowAlways; got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
	v := pendingView(plain, "fp")
	if v.AllowAlwaysRule != "git fetch *" || v.AllowAlwaysNote != "" {
		t.Fatalf("%+v", v)
	}
}

func TestActivityDecisionLinesMatchTheTUI(t *testing.T) {
	cases := []struct {
		name, line, dec, tone, tail string
	}{
		{"policy allow", `{"action":"ls","decision":"allow","decisionReason":"Allowed by policy rule"}`, "Allowed by policy rule", "pass", ""},
		{"policy deny", `{"action":"rm","decision":"deny","decisionReason":"Denied by policy rule"}`, "Denied by policy rule", "fail", ""},
		{"auto read", `{"action":"git status","decision":"allow","decisionReason":"auto-approved read: git status"}`, "auto · read — git status", "pass", ""},
		{"auto read text on a refusal is not the label", `{"action":"git status","decision":"deny","decisionReason":"auto-approved read: git status"}`, "Refused: auto-approved read: git status", "fail", ""},
		{"nate", `{"action":"git push","decision":"allow","decisionReason":"Approved by the operator","profile":"personal","reason":"ship"}`, "Approved by the operator · personal — ship", "pass", ""},
		{"allowlisted", `{"action":"git push","decision":"allow","decisionReason":"Approved by the operator + allowlisted git push","profile":"personal"}`, "Approved by the operator · personal + allowlisted git push", "pass", ""},
		{"allowlisted with reason", `{"action":"git push","decision":"allow","decisionReason":"Approved by the operator + allowlisted git push origin main","reason":"ship it"}`, "Approved by the operator — ship it + allowlisted git push origin main", "pass", ""},
		{"denied", `{"action":"git push","decision":"denied","decisionReason":"Denied by the operator","profile":"personal","reason":"no"}`, "Denied by the operator · personal — no", "fail", ""},
		{"timeout", `{"action":"id","decision":"timeout","decisionReason":"No response within timeout"}`, "Refused: No response within timeout", "fail", ""},
		{"already refused", `{"action":"id","decision":"deny","decisionReason":"Refused: boundary"}`, "Refused: boundary", "fail", ""},
		{"cwd", `{"action":"ls","decision":"deny","decisionReason":"caller cwd refused"}`, "Refused: caller cwd refused", "fail", ""},
		{"grant", `{"action":"grant create: git push","decision":"grant-create","grantId":"g7","decisionReason":"g7 expires never uses 0 · session abcd1234 - ship it"}`, "Grant #g7 (session abcd1234) — ship it", "phos", ""},
		{"grant all", `{"action":"grant create: ls","decision":"grant-create","grantId":"g1","decisionReason":"g1 expires never uses 0 · all sessions"}`, "Grant #g1 (all sessions)", "phos", ""},
		{"grant note dash", `{"action":"grant create: ls","decision":"grant-create","grantId":"g7","decisionReason":"g7 expires never uses 0 · session ended - ship - it"}`, "Grant #g7 (session ended) — ship - it", "phos", ""},
		{"exit only", `{"action":"ls","decision":"allow","decisionReason":"Allowed by policy rule","result":{"exitCode":0}}`, "Allowed by policy rule", "pass", "exit 0"},
		{"exit duration", `{"action":"ls","decision":"allow","decisionReason":"Allowed by policy rule","result":{"exitCode":2,"durationMs":500}}`, "Allowed by policy rule", "pass", "exit 2 · 500ms"},
	}
	glyphs := map[string]string{"pass": "✓", "fail": "✗", "phos": "◆"}
	for _, tc := range cases {
		v := presentActivity(tc.line, nil)
		if v.Decision != tc.dec || v.Tone != tc.tone || v.Tail != tc.tail || v.Glyph != glyphs[tc.tone] {
			t.Fatalf("%s %#v", tc.name, v)
		}
	}
	if formatDurationMs(500) != "500ms" || formatDurationMs(1000) != "1s" || formatDurationMs(1200) != "1.2s" || formatDurationMs(90_000) != "1:30" || formatDurationMs(-5) != "0ms" {
		t.Fatal("duration formatting differs from the TUI")
	}
}

func TestActivityGrantAllowedCommandMatchesTheTUI(t *testing.T) {
	line := `{"timestamp":"t","action":"git push","decision":"allow","decisionReason":"Allowed by grant abcd1234","grantId":"abcd1234","session":{"id":"s1","status":"verified"},"result":{"exitCode":0,"stdout":"SECRET","stderr":"SECRET","durationMs":12}}`
	if v := presentActivity(line, nil); v.Glyph != "◆" || v.Tone != "phos" || v.Decision != "Grant #abcd1234 (session s1)" || v.Tail != "exit 0 · 12ms" {
		t.Fatalf("without note %#v", v)
	}
	if v := presentActivity(line, []grant{{ID: "abcd1234", Note: "ship it"}}); v.Decision != "Grant #abcd1234 (all sessions) — ship it" {
		t.Fatalf("all-sessions grant labelled with the caller: %#v", v)
	}
	pinned := grant{ID: "abcd1234", Note: "ship it", Session: grantSession{Pinned: true, PID: 40, Starttime: 9, Label: "s1"}}
	if v := presentActivity(line, []grant{pinned}); v.Decision != "Grant #abcd1234 (session s1) — ship it" {
		t.Fatalf("pinned grant: %#v", v)
	}
	if v := presentActivity(`{"action":"git push","decision":"allow","decisionReason":"Allowed by grant abcd"}`, []grant{{ID: "abcd", Note: "n"}}); v.Decision != "Allowed by grant abcd" || v.Glyph != "✓" {
		t.Fatalf("missing id %#v", v)
	}
}

func TestActivityViewCarriesFilterKeys(t *testing.T) {
	v := presentActivity(`{"timestamp":"t0","action":"git push","decision":"allow","decisionReason":"Allowed by grant g9","grantId":"g9","session":{"id":"s1","status":"verified"}}`, nil)
	if v.Kind != "allow" || v.GrantID != "g9" || v.SessionID != "s1" || v.Timestamp != "t0" {
		t.Fatalf("%#v", v)
	}
}

func TestSanitizerStripsTerminalControlsAndKeepsLiterals(t *testing.T) {
	in := "+\tok\n" + escape + "[2J" + escape + "]52;c;cm0gLXJmIH4K\x07" + c1CSI + bidiOverride + del
	got := clean(in)
	for _, bad := range []string{escape, c1CSI, bidiOverride, del, "\x07"} {
		if strings.Contains(got, bad) {
			t.Fatalf("clean left %q in %q", bad, got)
		}
	}
	if !strings.Contains(got, "\n") || !strings.Contains(got, "+ ok") {
		t.Fatalf("clean mangled structure: %q", got)
	}
	if strings.Contains(cleanLine("a\nb"+bidiOverride), "\n") || cleanLine("a\nb"+bidiOverride) != "ab" {
		t.Fatalf("cleanLine %q", cleanLine("a\nb"+bidiOverride))
	}
	if clean("café") != "café" || clean("git status") != "git status" {
		t.Fatal("clean changed a literal")
	}
	for _, r := range []string{"\xe2\x80\xa8", "\xe2\x80\xa9", "\xe2\x80\x8f", "\xe2\x81\xa6", "\xe2\x80\x8b", "\xc2\x80", "\xc2\x9f"} {
		if clean("a"+r+"b") != "ab" {
			t.Fatalf("%q survived", r)
		}
	}
	if cleanBlock("a"+escape+"\nb"+bidiOverride) != "a\nb" {
		t.Fatalf("cleanBlock %q", cleanBlock("a"+escape+"\nb"+bidiOverride))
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
