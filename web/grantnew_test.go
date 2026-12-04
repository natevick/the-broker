package main

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func newGrantBody(fx *fixture, extra map[string]any) map[string]any {
	body := map[string]any{"pattern": "git fetch --all", "duration": "1h", "note": "fetch", "creds": []string{"GH_TOKEN"}, "profile": "personal"}
	for k, v := range extra {
		body[k] = v
	}
	return body
}

func previewSummary(t *testing.T, fx *fixture, body map[string]any) (string, string) {
	t.Helper()
	rec := fx.post("/api/grant/new/preview", body, fx.phoneCookie())
	if rec.Code != http.StatusOK {
		t.Fatalf("preview %d %s", rec.Code, rec.Body)
	}
	got := decodeBody(t, rec)
	return got["summary"].(string), got["warn"].(string)
}

func TestDirectGrantCreateSendsAnAllSessionsGrantFrameWithTheShownSummary(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerGrants(true, "", false))
	body := newGrantBody(fx, map[string]any{"awsProfile": "ops-ro"})
	summary, warn := previewSummary(t, fx, body)
	if summary != "Auto-approve `git fetch --all` from all sessions with GH_TOKEN, profile personal, AWS ops-ro, for 1h." || warn != "" {
		t.Fatalf("%q %q", summary, warn)
	}
	body["summary"] = summary
	if rec := fx.post("/api/grant/new", body, fx.phoneCookie()); rec.Code != http.StatusOK {
		t.Fatalf("create %d %s", rec.Code, rec.Body)
	}
	frames := fx.fb.framesOfType("grant.create")
	if len(frames) != 1 {
		t.Fatalf("%d grant.create frames", len(frames))
	}
	frame := stripRef(t, frames[0])
	want := map[string]any{"type": "grant.create", "match": "git fetch --all", "duration": "1h", "note": "fetch", "scope": "all", "profile": "personal", "awsProfile": "ops-ro", "creds": []any{"GH_TOKEN"}}
	if !reflect.DeepEqual(frame, want) {
		t.Fatalf("frame\n got %v\nwant %v", frame, want)
	}
	if _, has := frame["requestId"]; has {
		t.Fatal("a direct create must not name a request")
	}
	fx.barrier()
	if len(fx.fb.decisions()) != 0 {
		t.Fatal("a direct create approved something")
	}
}

func TestDirectGrantDurationChipsMapToWhatTheBrokerAccepts(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerGrants(true, "", false))
	chips := map[string]any{"15m": "15m", "1h": "1h", "8h": "8h", "until-midnight": "until-midnight", "indefinite": "indefinite", "90m": float64(5_400_000), "2d": float64(172_800_000)}
	for chip, wire := range chips {
		body := newGrantBody(fx, map[string]any{"duration": chip})
		body["summary"], _ = previewSummary(t, fx, body)
		if rec := fx.post("/api/grant/new", body, fx.phoneCookie()); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", chip, rec.Code, rec.Body)
		}
		frames := fx.fb.framesOfType("grant.create")
		if got := frames[len(frames)-1]["duration"]; got != wire {
			t.Errorf("chip %s reached the broker as %v, want %v", chip, got, wire)
		}
	}
}

func TestDirectGrantWarnsOnWildcardsAndRefusesBadInputBeforeTheBroker(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerGrants(true, "", false))
	if _, warn := previewSummary(t, fx, newGrantBody(fx, map[string]any{"pattern": "git push *"})); warn != "matches any argument here" {
		t.Fatalf("warn %q", warn)
	}
	cases := map[string]map[string]any{
		"blank":            {"pattern": "   "},
		"too long":         {"pattern": strings.Repeat("a", 501)},
		"note too long":    {"note": strings.Repeat("a", 201)},
		"duration":         {"duration": strings.Repeat("1", 33)},
		"too many creds":   {"creds": make([]string, 17)},
		"cred with space":  {"creds": []string{"A B"}},
		"cred with comma":  {"creds": []string{"A,B"}},
		"profile controls": {"profile": "x\x1b[2J"},
		"pattern controls": {"pattern": "git fetch" + escape + "[2J"},
		"pattern newline":  {"pattern": "git fetch\n--all"},
		"pattern bidi":     {"pattern": "git fetch " + bidiOverride + "--all"},
	}
	for name, extra := range cases {
		body := newGrantBody(fx, extra)
		body["summary"] = "x"
		if rec := fx.post("/api/grant/new", body, fx.phoneCookie()); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: create %d", name, rec.Code)
		}
		if rec := fx.post("/api/grant/new/preview", body, fx.phoneCookie()); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: preview %d", name, rec.Code)
		}
	}
	fx.barrier()
	if n := len(fx.fb.framesOfType("grant.create")); n != 0 {
		t.Fatalf("%d grants reached the broker", n)
	}
}

func TestDirectGrantRefusesAStaleSummaryAndRelaysABrokerRefusal(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerGrants(false, "pattern opens canary: cat ~/.ssh/id_ed25519", false))
	body := newGrantBody(fx, map[string]any{"summary": "Auto-approve `ls` from all sessions with no creds, no profile, no AWS, for 15m."})
	if rec := fx.post("/api/grant/new", body, fx.phoneCookie()); rec.Code != http.StatusConflict {
		t.Fatalf("stale summary: %d", rec.Code)
	}
	fx.barrier()
	if len(fx.fb.framesOfType("grant.create")) != 0 {
		t.Fatal("a grant was sent whose summary the human did not see")
	}
	body["summary"], _ = previewSummary(t, fx, body)
	rec := fx.post("/api/grant/new", body, fx.phoneCookie())
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "canary") {
		t.Fatalf("broker refusal: %d %s", rec.Code, rec.Body)
	}
}

func TestGrantViewCarriesEndedAndPinnedAndTheSessionLabel(t *testing.T) {
	pinned := grantView(grant{ID: "a", Session: grantSession{Pinned: true, PID: 5, Starttime: 1, Label: "agent-main·4f2a91"}})
	ended := grantView(grant{ID: "b", Session: grantSession{Pinned: true, Ended: true}})
	all := grantView(grant{ID: "c"})
	if !pinned.Pinned || pinned.Ended || pinned.Label != "agent-main·4f2a91" || pinned.Scope != "session agent-main·4f2a91" {
		t.Fatalf("pinned %+v", pinned)
	}
	if !ended.Ended || ended.Scope != "session ended" {
		t.Fatalf("ended %+v", ended)
	}
	if all.Pinned || all.Ended || all.Scope != "all sessions" {
		t.Fatalf("all %+v", all)
	}
}

func TestGrantViewCarriesCredsAndProfileForChips(t *testing.T) {
	v := grantView(grant{ID: "a", Creds: []string{"GH_TOKEN", "", "PGPASSWORD"}, Profile: "personal"})
	if !reflect.DeepEqual(v.Creds, []string{"GH_TOKEN", "PGPASSWORD"}) || v.Profile != "personal" {
		t.Fatalf("%+v", v)
	}
	if bare := grantView(grant{ID: "b"}); bare.Creds == nil || len(bare.Creds) != 0 {
		t.Fatalf("creds must be an empty list, not null: %+v", bare)
	}
}

func TestActivityKeepsTheSessionOutOfTheDecisionLineAndFlagsAFailedExit(t *testing.T) {
	v := presentActivity(`{"action":"npm test","decision":"allow","decisionReason":"Approved by the operator","session":{"id":"agent-main·4f2a91","status":"verified"},"result":{"exitCode":1,"durationMs":48211}}`, nil)
	if v.Decision != "Approved by the operator" || v.Session != "agent-main·4f2a91" || v.Status != "verified" || !v.Failed || v.Tail != "exit 1 · 48.2s" {
		t.Fatalf("%+v", v)
	}
	ok := presentActivity(`{"action":"ls","decision":"allow","decisionReason":"Allowed by policy rule","session":{"status":"unverified","claims":"agent-main"},"result":{"exitCode":0}}`, nil)
	if ok.Failed || ok.Session != "agent-main" || ok.Status != "unverified" {
		t.Fatalf("%+v", ok)
	}
	grantLine := presentActivity(`{"action":"grant create: ls","decision":"grant-create","grantId":"g1","decisionReason":"g1 expires never uses 0 · all sessions","session":{"id":"s1","status":"verified"}}`, nil)
	if grantLine.Session != "" {
		t.Fatalf("a grant line names no session chip: %+v", grantLine)
	}
}

func TestPaneTitleDropsOnlyALeadingSpinnerGlyph(t *testing.T) {
	cases := map[string]string{
		"✳ Widget project documentation review": "Widget project documentation review",
		"◐ PCI SAQ-D evidence sweep":            "PCI SAQ-D evidence sweep",
		"⠋ thinking":                            "thinking",
		"● done":                                "done",
		"~ home":                                "~ home",
		"[x] todo":                              "[x] todo",
		"✳":                                     "✳",
		"plain title":                           "plain title",
		"✳ " + escape + "[2J" + "hi":            "[2Jhi",
		"":                                      "",
	}
	for in, want := range cases {
		if got := paneTitle(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestAboutNamesTheVersionBrokerAndMachinesBehindTheUnlock(t *testing.T) {
	fx := newFixture(t)
	fx.app.approvalSrc = []string{"agent"}
	if rec := fx.get("/api/about"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("locked: %d", rec.Code)
	}
	got := decodeBody(t, fx.get("/api/about", fx.phoneCookie()))
	if got["version"] == "" || got["brokerConnected"] != true || len(got["machines"].([]any)) != 0 || got["approvalMachines"].([]any)[0] != "agent" {
		t.Fatalf("%v", got)
	}
}
