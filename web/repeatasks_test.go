package main

import (
	"net/http"
	"strings"
	"testing"
)

func repeatGroup(shape string, over map[string]any) map[string]any {
	g := map[string]any{
		"shape": shape, "tool": strings.Fields(shape)[0], "count": 12, "approved": 9, "denied": 2, "timedOut": 1,
		"firstAt": "2026-10-13T08:00:00.000Z", "lastAt": "2026-10-18T10:00:00.000Z", "distinctCommands": 3,
		"examples": []map[string]any{{"command": shape + " a", "count": 7}, {"command": shape + " b", "count": 5}},
		"argv":     strings.Fields(shape), "creds": []string{}, "autoNow": false,
		"autoRefusal": "kubectl get is not an allowlisted read prefix", "grantable": true,
	}
	for k, v := range over {
		g[k] = v
	}
	return g
}

func answerRepeat(groups ...map[string]any) func(f *fakeBroker, frame map[string]any) {
	return func(f *fakeBroker, frame map[string]any) {
		if frame["type"] != "repeat-asks" {
			return
		}
		f.send(map[string]any{"type": "repeat-asks.result", "ref": frame["ref"], "ok": true, "days": frame["days"], "total": 40, "groups": groups})
	}
}

func repeatFrames(fx *fixture) []map[string]any {
	fx.barrier()
	return fx.fb.framesOfType("repeat-asks")
}

func listRepeats(t *testing.T, fx *fixture, query string) map[string]any {
	t.Helper()
	rec := fx.get("/api/repeat-asks"+query, fx.phoneCookie())
	if rec.Code != http.StatusOK {
		t.Fatalf("repeat-asks %d %s", rec.Code, rec.Body)
	}
	return decodeBody(t, rec)
}

func TestRepeatAsksProxiesTheBrokerOpAndPresentsEachGroup(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerRepeat(
		repeatGroup("kubectl get pods", map[string]any{"creds": []string{"KUBE_TOKEN"}, "profile": "globex", "session": map[string]any{"id": "s-1", "status": "verified"}}),
		repeatGroup("aws ssm describe-parameters", map[string]any{"autoNow": true, "autoRefusal": ""}),
	))
	got := listRepeats(t, fx, "")
	if got["days"] != float64(7) || got["total"] != float64(40) || got["advisor"] != false {
		t.Fatalf("envelope %v", got)
	}
	if frames := repeatFrames(fx); len(frames) != 1 || frames[0]["days"] != float64(7) {
		t.Fatalf("broker frames %v", frames)
	}
	groups := got["groups"].([]any)
	if len(groups) != 2 {
		t.Fatalf("%d groups", len(groups))
	}
	first := groups[0].(map[string]any)
	if first["shape"] != "kubectl get pods" || first["count"] != float64(12) || first["approved"] != float64(9) || first["denied"] != float64(2) || first["timedOut"] != float64(1) {
		t.Fatalf("counts %v", first)
	}
	if first["autoNow"] != false || first["refusal"] != "not a known read" || first["command"] != "kubectl get pods" || first["prefill"] != "kubectl get pods" {
		t.Fatalf("row %v", first)
	}
	if first["profile"] != "globex" || first["creds"].([]any)[0] != "KUBE_TOKEN" || first["session"].(map[string]any)["name"] != "s-1" {
		t.Fatalf("context %v", first)
	}
	if second := groups[1].(map[string]any); second["autoNow"] != true || second["refusal"] != "" {
		t.Fatalf("auto row %v", second)
	}
}

func TestRepeatAsksTakesDaysFromOneToThirtyAndRefusesAnythingElseBeforeTheBroker(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerRepeat())
	for _, q := range []string{"?days=0", "?days=31", "?days=-1", "?days=abc", "?days=7.5", "?days=" + strings.Repeat("9", 30)} {
		if rec := fx.get("/api/repeat-asks"+q, fx.phoneCookie()); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", q, rec.Code)
		}
	}
	if n := len(repeatFrames(fx)); n != 0 {
		t.Fatalf("%d bad requests reached the broker", n)
	}
	listRepeats(t, fx, "?days=30")
	frames := repeatFrames(fx)
	if len(frames) != 1 || frames[0]["days"] != float64(30) {
		t.Fatalf("frames %v", frames)
	}
}

func TestRepeatAsksIsLockedWithoutASession(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerRepeat())
	if rec := fx.get("/api/repeat-asks"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthed read: %d", rec.Code)
	}
	if rec := fx.get("/api/repeat-asks", withCookie("nope")); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad cookie: %d", rec.Code)
	}
	if rec := fx.get("/api/repeat-asks", fx.phoneCookie(), withHeader("Sec-Fetch-Site", "cross-site")); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site read: %d", rec.Code)
	}
	if n := len(repeatFrames(fx)); n != 0 {
		t.Fatalf("%d locked requests reached the broker", n)
	}
}

func TestRepeatAsksCleansEverythingTheAgentControls(t *testing.T) {
	fx := newFixture(t)
	dirty := escape + "[2J" + bidiOverride + "x\nrm"
	fx.fb.setHook(answerRepeat(repeatGroup("kubectl get pods", map[string]any{
		"shape": "kubectl " + dirty, "tool": "ku" + dirty, "argv": []string{"kubectl", "get", dirty}, "profile": dirty, "awsProfile": dirty,
		"creds": []string{dirty, "OK_NAME"}, "autoRefusal": dirty, "grantRefusal": dirty,
		"session":  map[string]any{"id": dirty, "status": "verified", "herdrPane": dirty, "claims": dirty},
		"examples": []map[string]any{{"command": dirty, "count": 2}},
	})))
	rec := fx.get("/api/repeat-asks", fx.phoneCookie())
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	for _, bad := range []string{"\x1b", bidiOverride, "\\u001b", "\\u202e", "\\n"} {
		if strings.Contains(body, bad) {
			t.Errorf("response still holds %q: %s", bad, body)
		}
	}
	if !strings.Contains(body, "OK_NAME") {
		t.Fatal("a clean credential name was dropped")
	}
}

func TestRepeatAsksBuildsTheExactCommandPatternFromTheLatestArgv(t *testing.T) {
	fx := newFixture(t)
	sql := "select * from users where id = 1"
	fx.fb.setHook(answerRepeat(
		repeatGroup("crunchy psql prod", map[string]any{"argv": []string{"crunchy", "psql", "prod", "-c", sql}}),
		repeatGroup("many args", map[string]any{"argv": make([]string, repeatMaxArgv+1), "grantable": true}),
		repeatGroup("ls", map[string]any{"argv": []string{"ls", "a\x01b"}, "grantable": true}),
	))
	groups := listRepeats(t, fx, "")["groups"].([]any)
	sqlRow := groups[0].(map[string]any)
	if sqlRow["prefill"] != `crunchy psql prod -c "select * from users where id = 1"` || sqlRow["prefillNote"] != "" || sqlRow["grantable"] != true {
		t.Fatalf("sql row %v", sqlRow)
	}
	if !strings.Contains(sqlRow["command"].(string), "'select * from users where id = 1'") {
		t.Fatalf("display %v", sqlRow["command"])
	}
	long := groups[1].(map[string]any)
	if long["grantable"] != false || long["prefill"] != "" || long["prefillNote"] == "" {
		t.Fatalf("a command with too many arguments must not be grantable: %v", long)
	}
	hidden := groups[2].(map[string]any)
	if hidden["grantable"] != false || hidden["prefillNote"] == "" {
		t.Fatalf("a hidden character cannot be written into a pattern: %v", hidden)
	}
}

func TestRepeatAsksRelaysABrokerRefusalAndAnOfflineBroker(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(func(f *fakeBroker, frame map[string]any) {
		if frame["type"] == "repeat-asks" {
			f.send(map[string]any{"type": "repeat-asks.result", "ref": frame["ref"], "ok": false, "error": "disk" + escape + " gone"})
		}
	})
	rec := fx.get("/api/repeat-asks", fx.phoneCookie())
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "disk gone") || strings.Contains(rec.Body.String(), "\x1b") {
		t.Fatalf("refusal: %d %s", rec.Code, rec.Body)
	}
	fx.fb.dropConn()
	waitFor(t, "broker offline", func() bool { return !fx.broker.Snapshot().Connected })
	if rec := fx.get("/api/repeat-asks", fx.phoneCookie()); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("offline: %d", rec.Code)
	}
}

func TestShortRefusalNamesTheReasonInFewWords(t *testing.T) {
	cases := map[string]string{
		"autoApproveReads is off":                                     "auto-read is off",
		"an explicit policy rule decided this, not default: ask":      "a policy rule decides",
		"kubectl get is not an allowlisted read prefix":               "not a known read",
		"rwx is never auto-approved: owned by agent":                   "never auto-read",
		"an AWS profile is never auto-approved for a non-aws read":    "uses an AWS profile",
		"gh may only carry GH_TOKEN, not X":                           "has credentials",
		"aws ssm get-parameter returns a secret or mints credentials": "may print a secret",
		"option --out writes, executes or redirects":                  "has options",
		"an argument reads a local file":                              "reads a local file",
		"a root request is never auto-approved":                       "root",
		"something nobody wrote a short form for yet":                 "something nobody wrote a sh…",
	}
	for full, want := range cases {
		if got := shortRefusal(full); got != want {
			t.Errorf("%q -> %q, want %q", full, got, want)
		}
	}
}

func TestATruncatedCommandIsNeverPrefilledOrGrantable(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerRepeat(repeatGroup("tool sub", map[string]any{
		"argv": []string{"tool", "sub", strings.Repeat("x", 2000)}, "truncated": true, "grantable": false, "grantRefusal": "command too long to grant exactly",
	})))
	row := listRepeats(t, fx, "")["groups"].([]any)[0].(map[string]any)
	if row["grantable"] != false || row["prefill"] != "" || !strings.Contains(row["prefillNote"].(string), "too long to grant exactly") || len(row["argv"].([]any)) != 0 {
		t.Fatalf("truncated row %v", row)
	}
	fx.fb.setHook(answerRepeat(repeatGroup("tool sub", map[string]any{"argv": []string{"tool", "sub"}, "truncated": true, "grantable": true})))
	row = listRepeats(t, fx, "")["groups"].([]any)[0].(map[string]any)
	if row["grantable"] != false || row["prefill"] != "" {
		t.Fatalf("a broker that forgot to refuse must not make it grantable here: %v", row)
	}
}

func TestTheRowActsOnTheMostAskedCommandAndStillShowsTheLatest(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerRepeat(repeatGroup("kubectl get pods", map[string]any{
		"argv": []string{"kubectl", "get", "pods", "-n", "a"}, "argvCount": 9, "latestCommand": "kubectl get pods -n z" + escape,
	})))
	row := listRepeats(t, fx, "")["groups"].([]any)[0].(map[string]any)
	if row["command"] != "kubectl get pods -n a" || row["prefill"] != "kubectl get pods -n a" || row["argvCount"] != float64(9) {
		t.Fatalf("grant target %v", row)
	}
	if row["latest"] != "kubectl get pods -n z" {
		t.Fatalf("latest %q", row["latest"])
	}
}
