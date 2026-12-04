package main

import (
	"context"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func newSessionBodyFor(overrides map[string]any) map[string]any {
	body := map[string]any{"machine": "local", "label": "Fix login", "cwd": "/srv/app", "kind": "claude", "prompt": "hello\nworld"}
	for k, v := range overrides {
		body[k] = v
	}
	return body
}

func (tf *termFixture) createSession(overrides map[string]any, opts ...reqOpt) (int, map[string]any) {
	tf.t.Helper()
	opts = append([]reqOpt{withCookie(tf.cookie)}, opts...)
	rec := tf.post("/api/sessions/new", newSessionBodyFor(overrides), opts...)
	return rec.Code, decodeBody(tf.t, rec)
}

func (tf *termFixture) argvs() [][]string {
	var out [][]string
	for _, c := range tf.dir.calls() {
		out = append(out, c.Args)
	}
	return out
}

func TestNewSessionRunsTheThreeHerdrStepsWithFixedArgv(t *testing.T) {
	tf := newTermFixture(t)
	tf.grantInput()
	code, body := tf.createSession(nil)
	if code != http.StatusOK || body["ok"] != true || body["machine"] != "" || body["pane"] != "w7:p1" || body["label"] != "Fix login" {
		t.Fatalf("%d %v", code, body)
	}
	want := [][]string{
		{"workspace", "create", "--cwd", "/srv/app", "--label", "Fix login", "--no-focus"},
		{"agent", "start", "fix-login-w7-p1", "--kind", "claude", "--pane", "w7:p1", "--timeout", "60000"},
		{"agent", "prompt", "w7:p1", "hello\nworld"},
	}
	if got := tf.argvs(); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("argv\n got %q\nwant %q", got, want)
	}
}

func TestNewSessionOnAMachineGoesThroughTheHerdrBridgeWithoutAShell(t *testing.T) {
	tf := newTermFixture(t)
	tf.grantInput()
	if code, body := tf.createSession(map[string]any{"machine": "agent", "kind": "codex", "prompt": ""}); code != http.StatusOK || body["machine"] != "agent" {
		t.Fatalf("%d %v", code, body)
	}
	want := [][]string{
		{"--machine", "agent", "workspace", "create", "--cwd", "/srv/app", "--label", "Fix login", "--no-focus"},
		{"--machine", "agent", "agent", "start", "fix-login-w7-p1", "--kind", "codex", "--pane", "w7:p1", "--timeout", "60000"},
	}
	if got := tf.argvs(); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("argv\n got %q\nwant %q", got, want)
	}
}

func TestNewSessionPassesHostileTextAsSingleArguments(t *testing.T) {
	tf := newTermFixture(t)
	tf.grantInput()
	label, cwd, prompt := `$(id); 'x' "y" `+"`z`", "/srv/$(id)/a b/'q'", "--wait\n-x $(touch pwned); rm -rf /"
	if code, body := tf.createSession(map[string]any{"label": label, "cwd": cwd, "prompt": prompt}); code != http.StatusOK {
		t.Fatalf("%d %v", code, body)
	}
	got := tf.argvs()
	if len(got) != 3 || got[0][3] != cwd || got[0][5] != label || got[2][3] != prompt || len(got[2]) != 4 {
		t.Fatalf("argv %q", got)
	}
}

func ptr(s string) *string { return &s }

func TestNewSessionRefusesAnOmittedOrEmptyMachine(t *testing.T) {
	tf := newTermFixture(t)
	tf.grantInput()
	for name, body := range map[string]map[string]any{
		"omitted": {"label": "Fix login", "cwd": "/srv/app", "kind": "claude"},
		"empty":   newSessionBodyFor(map[string]any{"machine": ""}),
		"null":    newSessionBodyFor(map[string]any{"machine": nil}),
	} {
		if rec := tf.post("/api/sessions/new", body, withCookie(tf.cookie)); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if len(tf.argvs()) != 0 {
		t.Fatalf("herdr ran: %q", tf.argvs())
	}
}

func TestNewSessionStopsWhenHerdrOpenedAnotherDirectory(t *testing.T) {
	tf := newTermFixture(t)
	tf.dir.setEnv(tf.herdr, "BW_FAKE_OPENED_CWD=/home/operator")
	tf.grantInput()
	code, body := tf.createSession(nil)
	if code != http.StatusBadGateway || body["step"] != "workspace" || body["pane"] != "w7:p1" {
		t.Fatalf("%d %v", code, body)
	}
	containsAll(t, body["error"].(string), "left open", "herdr opened /home/operator instead", "does the directory exist?")
	got := tf.argvs()
	if len(got) != 1 || got[0][1] != "create" {
		t.Fatalf("herdr ran past workspace create: %q", got)
	}
	last := tf.auditLines()[len(tf.auditLines())-1]
	if last["result"] != "failed:workspace" || last["pane"] != "w7:p1" {
		t.Fatalf("audit %v", last)
	}
}

func TestNewSessionAcceptsAnEquivalentSpellingOfTheDirectory(t *testing.T) {
	tf := newTermFixture(t)
	tf.grantInput()
	if code, body := tf.createSession(map[string]any{"cwd": "/srv//app/./", "prompt": ""}); code != http.StatusOK {
		t.Fatalf("%d %v", code, body)
	}
}

func TestNewSessionNeedsTheInputGrant(t *testing.T) {
	tf := newTermFixture(t)
	code, body := tf.createSession(nil)
	if code != http.StatusConflict || body["inputRequired"] != true {
		t.Fatalf("%d %v", code, body)
	}
	if len(tf.argvs()) != 0 {
		t.Fatalf("herdr ran without the grant: %q", tf.argvs())
	}
	if rec := tf.post("/api/sessions/new", newSessionBodyFor(nil), withCookie("nope")); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: %d", rec.Code)
	}
	tf.grantInput()
	if rec := tf.post("/api/sessions/new", newSessionBodyFor(nil), withCookie(tf.cookie), withoutHeader("X-Broker-Web")); rec.Code != http.StatusForbidden {
		t.Fatalf("forged request: %d", rec.Code)
	}
	if len(tf.argvs()) != 0 {
		t.Fatalf("herdr ran for a refused request: %q", tf.argvs())
	}
}

func TestNewSessionRefusesBadInputBeforeRunningHerdr(t *testing.T) {
	tf := newTermFixture(t)
	tf.grantInput()
	for name, overrides := range map[string]map[string]any{
		"unconfigured machine": {"machine": "evil"},
		"agent off the list":   {"kind": "grok"},
		"relative cwd":         {"cwd": "srv/app"},
		"empty label":          {"label": ""},
		"unknown field":        {"extra": "x"},
	} {
		if code, body := tf.createSession(overrides); code != http.StatusBadRequest || body["ok"] != false {
			t.Errorf("%s: %d %v", name, code, body)
		}
	}
	if len(tf.argvs()) != 0 {
		t.Fatalf("herdr ran: %q", tf.argvs())
	}
}

func TestNewSessionReportsTheStepThatFailed(t *testing.T) {
	cases := []struct {
		name      string
		env       string
		step      string
		pane      string
		calls     int
		errorHas  string
		auditWant string
	}{
		{"workspace", "BW_FAKE_STEP_FAIL=workspace", "workspace", "", 1, "could not create the workspace: agent_not_ready: the agent was blocked", "failed:workspace"},
		{"unreadable reply", "BW_FAKE_CREATE_OUT={}", "workspace", "", 1, "named no pane", "failed:workspace"},
		{"agent", "BW_FAKE_STEP_FAIL=agent", "agent", "w7:p1", 2, "workspace was created and left open", "failed:agent"},
		{"prompt", "BW_FAKE_STEP_FAIL=prompt", "prompt", "w7:p1", 3, "agent is running, but the first message was not sent", "failed:prompt"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tf := newTermFixture(t)
			tf.dir.setEnv(tf.herdr, tc.env)
			tf.grantInput()
			code, body := tf.createSession(nil)
			if code != http.StatusBadGateway || body["ok"] != false || body["step"] != tc.step || body["pane"] != tc.pane || !strings.Contains(body["error"].(string), tc.errorHas) {
				t.Fatalf("%d %v", code, body)
			}
			if wantCode := map[string]string{"agent": "agent_not_ready"}[tc.step]; body["code"] != wantCode {
				t.Fatalf("code %v, want %q", body["code"], wantCode)
			}
			got := tf.argvs()
			if len(got) != tc.calls {
				t.Fatalf("%d herdr calls, want %d: %q", len(got), tc.calls, got)
			}
			for _, argv := range got {
				if slices.Contains(argv, "close") {
					t.Fatalf("a failed step closed work: %q", argv)
				}
			}
			last := tf.auditLines()[len(tf.auditLines())-1]
			if last["event"] != "session.create" || last["result"] != tc.auditWant {
				t.Fatalf("audit %v", last)
			}
		})
	}
}

func TestNewSessionNeverShowsHerdrStderrThatIsNotItsErrorShape(t *testing.T) {
	got := herdrDetail([]byte("boom: secret detail that must not be shown\n"), errExit3)
	if got != errExit3.Error() || strings.Contains(got, "secret") {
		t.Fatalf("%q", got)
	}
	long := `{"error":{"code":"agent_not_ready","message":"` + strings.Repeat("x\u202e", 300) + `"}}`
	if got := herdrDetail([]byte(long), errExit3); len([]rune(got)) > herdrDetailLimit || strings.ContainsRune(got, '\u202e') {
		t.Fatalf("%q", got)
	}
	if got := herdrDetail([]byte(`{"error":{"code":"Bad Code!","message":"m"}}`), errExit3); got != errExit3.Error() {
		t.Fatalf("%q", got)
	}
}

var agentNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

type exitErr string

func (e exitErr) Error() string { return string(e) }

const errExit3 = exitErr("herdr exited with status 3")

func TestHerdrCodeIsOnlyTakenFromHerdrsErrorShape(t *testing.T) {
	for in, want := range map[string]string{
		`{"error":{"code":"agent_blocked","message":"m"}}`: "agent_blocked",
		`{"error":{"code":"Bad Code!","message":"m"}}`:     "",
		"boom: agent_blocked":                              "",
		"":                                                 "",
	} {
		if got := herdrCode([]byte(in)); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestNewSessionIsAuditedWithoutThePromptText(t *testing.T) {
	tf := newTermFixture(t)
	tf.grantInput()
	if code, body := tf.createSession(map[string]any{"machine": "agent", "prompt": "the secret plan"}); code != http.StatusOK {
		t.Fatalf("%d %v", code, body)
	}
	lines := tf.auditLines()
	entry := lines[len(lines)-1]
	want := map[string]any{"event": "session.create", "machine": "agent", "pane": "w7:p1", "label": "Fix login", "cwd": "/srv/app", "kind": "claude", "promptLength": float64(15), "result": "ok", "credential": tf.cred}
	for k, v := range want {
		if entry[k] != v {
			t.Errorf("audit %s = %v, want %v (%v)", k, entry[k], v, entry)
		}
	}
	raw := tf.logs.String()
	containsAll(t, raw, "action=session.create", "machine=agent", "kind=claude", "promptLength=15", "result=ok")
	if strings.Contains(raw, "secret plan") {
		t.Fatal("the prompt text reached the log")
	}
	if file, err := os.ReadFile(tf.auditPath); err != nil || strings.Contains(string(file), "secret plan") {
		t.Fatalf("the prompt text reached the audit file: %v", err)
	}
}

func TestNewSessionAuditRecordsZeroPromptLength(t *testing.T) {
	tf := newTermFixture(t)
	tf.grantInput()
	tf.createSession(map[string]any{"prompt": "  \n "})
	entry := tf.auditLines()[len(tf.auditLines())-1]
	if entry["promptLength"] != float64(0) {
		t.Fatalf("%v", entry)
	}
	if len(tf.argvs()) != 2 {
		t.Fatalf("a blank prompt was sent: %q", tf.argvs())
	}
}

func TestNewSessionIsRateLimitedPerCredential(t *testing.T) {
	tf := newTermFixture(t)
	tf.grantInput()
	for i := 0; i < newSessionLimit; i++ {
		if code, body := tf.createSession(map[string]any{"prompt": ""}); code != http.StatusOK {
			t.Fatalf("request %d: %d %v", i, code, body)
		}
	}
	before := len(tf.argvs())
	if code, _ := tf.createSession(nil); code != http.StatusTooManyRequests {
		t.Fatalf("over the limit: %d", code)
	}
	if code, _ := tf.createSession(map[string]any{"label": ""}); code != http.StatusBadRequest {
		t.Fatalf("invalid requests are refused before counting: %d", code)
	}
	if len(tf.argvs()) != before {
		t.Fatal("herdr ran over the limit")
	}
	tf.clock.Advance(newSessionSpan + time.Minute)
	tf.cookie = tf.reunlock()
	tf.grantInput()
	if code, body := tf.createSession(nil); code != http.StatusOK {
		t.Fatalf("after the window: %d %v", code, body)
	}
}

func TestNewSessionFinishesWhenTheClientDisconnects(t *testing.T) {
	tf := newTermFixture(t)
	tf.grantInput()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	withCtx := func(r *http.Request) { *r = *r.WithContext(ctx) }
	if code, body := tf.createSession(nil, withCtx); code != http.StatusOK {
		t.Fatalf("%d %v", code, body)
	}
	if len(tf.argvs()) != 3 {
		t.Fatalf("a cancelled request left a half-started session: %q", tf.argvs())
	}
}

func TestNewSessionMakesTheNewPaneVisibleAtOnce(t *testing.T) {
	tf := newTermFixture(t)
	tf.grantInput()
	ctx := context.Background()
	tf.app.panes.Get(ctx)
	tf.src.set("", pane("w1:p1", "claude", "working"), pane("w7:p1", "claude", "idle"))
	if tf.app.panes.Has(ctx, "", "w7:p1") {
		t.Fatal("the listing was not cached")
	}
	tf.createSession(nil)
	if !tf.app.panes.Has(ctx, "", "w7:p1") {
		t.Fatal("the new pane is not in the listing right after creating it")
	}
}

func TestNewSessionTablesForTheFieldValidators(t *testing.T) {
	a := &App{herdr: newHerdr("herdr", []string{"agent"}), agents: []string{"claude", "codex"}}
	good := newSessionBody{Machine: ptr("agent"), Label: "Fix login", Cwd: "/srv/app", Kind: "codex", Prompt: "hi"}
	if spec, err := a.validateNewSession(good); err != nil || spec.Machine != "agent" || spec.Kind != "codex" {
		t.Fatalf("%+v %v", spec, err)
	}
	mutate := func(f func(*newSessionBody)) newSessionBody {
		b := good
		f(&b)
		return b
	}
	for name, b := range map[string]newSessionBody{
		"machine omitted":        mutate(func(b *newSessionBody) { b.Machine = nil }),
		"machine empty":          mutate(func(b *newSessionBody) { b.Machine = ptr("") }),
		"machine not configured": mutate(func(b *newSessionBody) { b.Machine = ptr("mac") }),
		"machine shaped as flag": mutate(func(b *newSessionBody) { b.Machine = ptr("--machine") }),
		"kind not allowed":       mutate(func(b *newSessionBody) { b.Kind = "grok" }),
		"kind unknown":           mutate(func(b *newSessionBody) { b.Kind = "rm" }),
		"kind empty":             mutate(func(b *newSessionBody) { b.Kind = "" }),
	} {
		if _, err := a.validateNewSession(b); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if spec, err := a.validateNewSession(mutate(func(b *newSessionBody) { b.Machine = ptr("local") })); err != nil || spec.Machine != "" {
		t.Errorf("local did not map to the local machine: %+v %v", spec, err)
	}
	if spec, err := a.validateNewSession(mutate(func(b *newSessionBody) { b.Prompt = "  \n hi \n " })); err != nil || spec.Prompt != "hi" {
		t.Errorf("prompt not trimmed: %q %v", spec.Prompt, err)
	}
}

func TestLabelValidation(t *testing.T) {
	for _, ok := range []string{"a", "Fix login", "naïve café", "日本語", strings.Repeat("a", 48), "a-b", "x -y"} {
		if err := validLabel(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for name, bad := range map[string]string{
		"empty": "", "too long": strings.Repeat("a", 49), "too long multibyte": strings.Repeat("é", 49),
		"newline": "a\nb", "tab": "a\tb", "nul": "a\x00b", "escape": "a\x1b[31m", "bidi override": "a\u202eb", "zero width": "a\u200bb",
		"line separator": "a\u2028b", "leading space": " a", "trailing space": "a ", "leading hyphen": "-a", "flag": "--label",
		"invalid utf8": "a\xffb",
	} {
		if validLabel(bad) == nil {
			t.Errorf("%s accepted: %q", name, bad)
		}
	}
}

func TestCwdValidation(t *testing.T) {
	for _, ok := range []string{"/", "/srv/app", "/home/operator/the-broker", "/a b/c", "/a..b", "/srv/app/", "/" + strings.Repeat("a", 255), "/日本"} {
		if err := validCwd(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for name, bad := range map[string]string{
		"empty": "", "relative": "srv/app", "dot": ".", "tilde": "~/app", "flag": "--cwd", "dotdot": "/a/../b", "trailing dotdot": "/a/..", "leading dotdot": "/..", "bare dotdot": "..",
		"too long": "/" + strings.Repeat("a", 256), "newline": "/a\nb", "nul": "/a\x00b", "escape": "/a\x1bb", "bidi": "/a\u202eb", "invalid utf8": "/a\xff",
	} {
		if validCwd(bad) == nil {
			t.Errorf("%s accepted: %q", name, bad)
		}
	}
}

func TestPromptValidation(t *testing.T) {
	for _, ok := range []string{"", "fix it", "a\nb\n\nc", "tab\there", "-x --wait", strings.Repeat("a", 4000), strings.Repeat("é", 4000), "`$(id)` 'q' \"r\""} {
		if err := validPrompt(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for name, bad := range map[string]string{
		"too long": strings.Repeat("a", 4001), "nul": "a\x00", "escape": "a\x1b[201~", "carriage return": "a\r\nb", "bidi": "a\u202e", "line separator": "a\u2028", "invalid utf8": "a\xff",
	} {
		if validPrompt(bad) == nil {
			t.Errorf("%s accepted: %q", name, bad)
		}
	}
}

func TestAgentNameFollowsHerdrsRule(t *testing.T) {
	for _, tc := range []struct{ label, pane, want string }{
		{"Fix login", "w7:p1", "fix-login-w7-p1"},
		{"日本語", "w7:p1", "s-w7-p1"},
		{"123 go", "wA:p2", "s-123-go-wa-p2"},
		{"  --weird__Name!! ", "w1:p1", "weird-name-w1-p1"},
		{strings.Repeat("abcdefghij", 5), "w1:p1", "abcdefghijabcdefghijabcdef-w1-p1"},
		{"x", strings.Repeat("p", 64), "x-pppppppppppp"},
		{"", "w1:p1", "s-w1-p1"},
	} {
		got := agentName(tc.label, tc.pane)
		if got != tc.want {
			t.Errorf("agentName(%q, %q) = %q, want %q", tc.label, tc.pane, got, tc.want)
		}
		if !agentNameRE.MatchString(got) {
			t.Errorf("%q is not a name herdr accepts", got)
		}
	}
}

func TestParseCreatedPane(t *testing.T) {
	if pane, cwd, ok := parseCreatedPane([]byte(fakeCreated("/srv/app"))); !ok || pane != "w7:p1" || cwd != "/srv/app" {
		t.Fatalf("%q %q %v", pane, cwd, ok)
	}
	for in, want := range map[string]string{
		`{"result":{"root_pane":{"pane_id":"w2:p9"}}}`: "w2:p9",
		``:         "",
		`{}`:       "",
		`not json`: "",
		`{"result":{"root_pane":{"pane_id":"-x"}}}`:  "",
		`{"result":{"root_pane":{"pane_id":"a b"}}}`: "",
		`{"root_pane":{"pane_id":"w1:p1"}}`:          "",
	} {
		got, _, ok := parseCreatedPane([]byte(in))
		if got != want || ok != (want != "") {
			t.Errorf("%q -> %q %v", in, got, ok)
		}
	}
}

func TestSessionAgentsConfig(t *testing.T) {
	load := func(v string) (Config, error) {
		return loadConfig(func(k string) string {
			if k == "BROKER_WEB_SESSION_AGENTS" {
				return v
			}
			return ""
		}, "/home/x")
	}
	if c, err := load(""); err != nil || len(c.SessionAgents) != 0 {
		t.Fatalf("unset %v %v", c.SessionAgents, err)
	}
	if c, err := load(" grok, claude ,grok,,codex"); err != nil || !slices.Equal(c.SessionAgents, []string{"grok", "claude", "codex"}) {
		t.Fatalf("custom %v %v", c.SessionAgents, err)
	}
	for _, bad := range []string{"claude,rm", "Claude", "claude;ls", "--kind"} {
		if _, err := load(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestSessionsReplyCarriesTheMachinesAndAgentsTheSheetOffers(t *testing.T) {
	tf := newTermFixture(t)
	body := decodeBody(t, tf.get("/api/sessions", withCookie(tf.cookie)))
	if machines, _ := body["machines"].([]any); len(machines) != 2 || machines[0] != "" || machines[1] != "agent" {
		t.Fatalf("machines %v", body["machines"])
	}
	if agents, _ := body["agents"].([]any); len(agents) != 2 || agents[0] != "claude" || agents[1] != "codex" {
		t.Fatalf("agents %v", body["agents"])
	}
}

func TestPaneListingKeepsOnlyUsableCwds(t *testing.T) {
	raw := `{"result":{"agents":[
	 {"agent":"claude","agent_status":"idle","pane_id":"w1:p1","workspace_id":"w1","cwd":"/srv/app"},
	 {"agent":"claude","agent_status":"idle","pane_id":"w1:p2","workspace_id":"w1","cwd":"relative"},
	 {"agent":"claude","agent_status":"idle","pane_id":"w1:p3","workspace_id":"w1","cwd":"/a/../b"},
	 {"agent":"claude","agent_status":"idle","pane_id":"w1:p4","workspace_id":"w1","cwd":"/a\u001b[2Jb"},
	 {"agent":"claude","agent_status":"idle","pane_id":"w1:p5","workspace_id":"w1"}]}}`
	var got []string
	for _, p := range parsePanes([]byte(raw), "", nil) {
		got = append(got, p.Cwd)
	}
	if !slices.Equal(got, []string{"/srv/app", "", "", "", ""}) {
		t.Fatalf("%q", got)
	}
}

func TestLocalCannotBeAConfiguredMachineLabel(t *testing.T) {
	_, err := loadConfig(func(k string) string {
		if k == "BROKER_WEB_HERDR_MACHINES" {
			return "agent,local"
		}
		return ""
	}, "/home/x")
	if err == nil {
		t.Fatal("a machine labelled local would collide with this box")
	}
}
