package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode"
)

func fullAdd(fx *fixture, id int) map[string]any {
	return map[string]any{
		"type": "add", "requestId": id,
		"action":      "git -C /srv/agent/repo push origin agent/feature",
		"reason":      "ship it",
		"details":     "--- a\n+++ b\n+new\n-old",
		"credentials": []string{"GH_TOKEN"},
		"context":     "globex/admin",
		"profile":     "personal",
		"cwd":         "/srv/agent/repo",
		"aws":         map[string]any{"profile": "ops-ro", "accountId": "123456789012", "roleName": "CorpReadOnly", "stsMinted": false},
		"expiresAt":   fx.clock.Now().Add(3 * time.Minute).UnixMilli(),
		"timeoutMs":   180000,
		"argv":        []string{"git", "-C", "/srv/agent/repo", "push", "origin", "agent/feature"},
		"grantable":   true,
		"session":     map[string]any{"id": "agent-main", "status": "verified", "herdrPane": "P665"},
	}
}

func plainAdd(fx *fixture, id int, extra map[string]any) map[string]any {
	add := map[string]any{
		"type": "add", "requestId": id, "action": "git fetch --all", "argv": []string{"git", "fetch", "--all"},
		"reason": "refresh refs", "expiresAt": fx.clock.Now().Add(3 * time.Minute).UnixMilli(), "timeoutMs": 180000,
		"allowAlwaysRule": "git fetch *",
	}
	for k, v := range extra {
		add[k] = v
	}
	return add
}

func TestSnapshotShowsTheRuleOrTheRefusalNote(t *testing.T) {
	fx := newFixture(t)
	fx.addPending(plainAdd(fx, 41, nil))
	fx.addPending(plainAdd(fx, 42, map[string]any{"allowAlwaysRule": "", "allowAlwaysNote": "pattern is too broad"}))
	cards := snapshotOf(t, fx)["pending"].([]any)
	first, second := cards[0].(map[string]any), cards[1].(map[string]any)
	if first["allowAlwaysRule"] != "git fetch *" || first["allowAlwaysNote"] != "" || first["allowAlways"] != true {
		t.Fatalf("rule card %v", first)
	}
	if second["allowAlwaysNote"] != "pattern is too broad" || second["allowAlwaysRule"] != "" || second["allowAlways"] != true {
		t.Fatalf("note card %v", second)
	}
}

func stripRef(t *testing.T, frame map[string]any) map[string]any {
	t.Helper()
	ref, ok := frame["ref"].(float64)
	if !ok || ref <= 0 {
		t.Fatalf("frame has no ref: %v", frame)
	}
	out := map[string]any{}
	for k, v := range frame {
		if k != "ref" {
			out[k] = v
		}
	}
	return out
}

func answerGrants(ok bool, errText string, alsoRemove bool) func(f *fakeBroker, frame map[string]any) {
	return func(f *fakeBroker, frame map[string]any) {
		typ, _ := frame["type"].(string)
		if !strings.HasPrefix(typ, "grant.") || typ == "grant.subscribe" {
			return
		}
		res := map[string]any{"type": "grant.result", "op": strings.TrimPrefix(typ, "grant."), "ref": frame["ref"], "ok": ok}
		if errText != "" {
			res["error"] = errText
		}
		f.send(res)
	}
}

func snapshotOf(t *testing.T, fx *fixture) map[string]any {
	t.Helper()
	rec := fx.get("/api/state", fx.phoneCookie())
	if rec.Code != http.StatusOK {
		t.Fatalf("state %d", rec.Code)
	}
	return decodeBody(t, rec)
}

func TestBrokerSubscribesToGrantsActivityAndModeLikeTheTUI(t *testing.T) {
	fx := newFixture(t)
	var types []string
	for _, f := range fx.fb.frames() {
		types = append(types, f["type"].(string))
		if _, ok := f["ref"].(float64); !ok {
			t.Fatalf("subscribe frame without ref: %v", f)
		}
	}
	if !reflect.DeepEqual(types, []string{"grant.subscribe", "activity.subscribe", "mode.subscribe", "queue.subscribe", "alerts.subscribe", "asks.subscribe"}) {
		t.Fatalf("subscribe frames %v", types)
	}
}

func TestQueueAddAndRemoveFrames(t *testing.T) {
	fx := newFixture(t)
	fx.addPending(fullAdd(fx, 41))
	fx.addPending(fullAdd(fx, 42))
	snap := snapshotOf(t, fx)
	pending := snap["pending"].([]any)
	if len(pending) != 2 {
		t.Fatalf("pending %v", pending)
	}
	card := pending[0].(map[string]any)
	if card["id"] != float64(41) || card["action"] != "git -C /srv/agent/repo push origin agent/feature" || card["grantable"] != true {
		t.Fatalf("card %v", card)
	}
	fx.fb.send(map[string]any{"type": "remove", "id": 41, "by": "web"})
	waitFor(t, "removal", func() bool { _, ok := fx.broker.Pending(41); return !ok })
	if _, ok := fx.broker.Pending(42); !ok {
		t.Fatal("unrelated request removed")
	}
}

func TestPendingFrameIsReplacedWhenTheBrokerReplays(t *testing.T) {
	fx := newFixture(t)
	fx.addPending(fullAdd(fx, 41))
	again := fullAdd(fx, 41)
	again["reason"] = "second"
	fx.fb.send(again)
	waitFor(t, "replay", func() bool { e, _ := fx.broker.Pending(41); return e.Reason == "second" })
	if n := len(snapshotOf(t, fx)["pending"].([]any)); n != 1 {
		t.Fatalf("duplicate pending entries: %d", n)
	}
}

func TestCardCarriesEveryConsentFieldUntruncated(t *testing.T) {
	fx := newFixture(t)
	add := fullAdd(fx, 7)
	add["reason"] = strings.Repeat("because ", 80)
	add["cwd"] = "/srv/agent/" + strings.Repeat("very-long-directory/", 20)
	add["aws"] = map[string]any{"profile": "ops-ro", "accountId": "123456789012", "roleName": "CorpEngineeringAccessProductionWriteRole", "stsMinted": false}
	fx.addPending(add)
	card := snapshotOf(t, fx)["pending"].([]any)[0].(map[string]any)
	session := card["session"].(map[string]any)
	aws := card["aws"].(map[string]any)
	got := map[string]any{
		"session": session["phrase"], "profile": card["profile"], "creds": card["creds"], "aws": aws["profile"].(string) + " " + aws["account"].(string) + " " + aws["role"].(string),
		"cwd": card["cwd"], "reason": card["reason"], "sts": aws["sts"],
	}
	want := map[string]any{
		"session": "session agent-main verified pane P665",
		"profile": "personal",
		"creds":   []any{"GH_TOKEN"},
		"aws":     "ops-ro 123456789012 CorpEngineeringAccessProductionWriteRole",
		"cwd":     add["cwd"].(string),
		"reason":  add["reason"].(string),
		"sts":     false,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fields\n got %v\nwant %v", got, want)
	}
	if card["expiresAt"] == nil || card["timeoutMs"] != float64(180000) {
		t.Fatalf("countdown fields missing: %v", card)
	}
}

func TestBrokerDisconnectClearsQueueAndReconnectResubscribes(t *testing.T) {
	fx := newFixture(t)
	fx.addPending(fullAdd(fx, 41))
	shown := fx.fp(41)
	fx.fb.dropConn()
	waitFor(t, "disconnect", func() bool { return !fx.broker.Snapshot().Connected })
	if len(fx.broker.Snapshot().Pending) != 0 {
		t.Fatal("pending requests survived a broker disconnect")
	}
	rec := fx.post("/api/approve", map[string]any{"id": 41, "fingerprint": shown}, fx.phoneCookie())
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("approve while offline: %d", rec.Code)
	}
	waitFor(t, "reconnect", func() bool { return fx.broker.Snapshot().Connected })
	waitFor(t, "resubscribe", func() bool { return len(fx.fb.framesOfType("grant.subscribe")) == 2 })
	fx.fb.send(fullAdd(fx, 43))
	waitFor(t, "replayed request", func() bool { _, ok := fx.broker.Pending(43); return ok })
}

func TestApproveSendsExactlyTheTUIFrame(t *testing.T) {
	fx := newFixture(t)
	fx.addPending(fullAdd(fx, 41))
	cookie := fx.phoneCookie()
	shown := fx.fp(41)
	if rec := fx.post("/api/approve", map[string]any{"id": 41, "fingerprint": shown}, cookie); rec.Code != http.StatusOK {
		t.Fatalf("approve %d %s", rec.Code, rec.Body)
	}
	waitFor(t, "approve frame", func() bool { return len(fx.fb.decisions()) == 1 })
	if got := fx.fb.decisions()[0]; !reflect.DeepEqual(got, map[string]any{"id": float64(41), "decision": "approve"}) {
		t.Fatalf("frame %v", got)
	}
	if _, ok := fx.broker.Pending(41); ok {
		t.Fatal("request not dropped locally after decision")
	}
	if rec := fx.post("/api/approve", map[string]any{"id": 41, "fingerprint": shown}, cookie); rec.Code != http.StatusConflict {
		t.Fatalf("second approve of the same request: %d", rec.Code)
	}
	fx.barrier()
	if len(fx.fb.decisions()) != 1 {
		t.Fatal("a second approve frame was sent")
	}
}

func TestDenySendsExactlyTheTUIFrameAndUnknownRequestsSendNothing(t *testing.T) {
	fx := newFixture(t)
	fx.addPending(fullAdd(fx, 41))
	cookie := fx.phoneCookie()
	if rec := fx.post("/api/deny", map[string]any{"id": 99, "fingerprint": "x"}, cookie); rec.Code != http.StatusConflict {
		t.Fatalf("deny unknown: %d", rec.Code)
	}
	fx.barrier()
	if len(fx.fb.decisions()) != 0 {
		t.Fatal("a decision for an unknown request was sent")
	}
	if rec := fx.post("/api/deny", map[string]any{"id": 41, "fingerprint": fx.fp(41)}, cookie); rec.Code != http.StatusOK {
		t.Fatalf("deny %d", rec.Code)
	}
	waitFor(t, "deny frame", func() bool { return len(fx.fb.decisions()) == 1 })
	if got := fx.fb.decisions()[0]; !reflect.DeepEqual(got, map[string]any{"id": float64(41), "decision": "deny"}) {
		t.Fatalf("frame %v", got)
	}
}

func TestExpiredRequestCannotBeApproved(t *testing.T) {
	fx := newFixture(t)
	fx.addPending(fullAdd(fx, 41))
	shown := fx.fp(41)
	fx.clock.Advance(4 * time.Minute)
	if rec := fx.post("/api/approve", map[string]any{"id": 41, "fingerprint": shown}, fx.phoneCookie()); rec.Code != http.StatusConflict {
		t.Fatalf("approve after expiry: %d", rec.Code)
	}
	fx.barrier()
	if len(fx.fb.decisions()) != 0 || len(snapshotOf(t, fx)["pending"].([]any)) != 0 {
		t.Fatal("an expired request is still actionable")
	}
}

func TestGrantCreateSendsTheTUIFrameAndNeverSendsAnApprove(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerGrants(true, "", false))
	fx.addPending(fullAdd(fx, 41))
	cookie := fx.phoneCookie()
	body := map[string]any{"requestId": 41, "fingerprint": fx.fp(41), "pattern": "git -C /srv/agent/repo push origin agent/feature", "duration": "30m", "note": "ship", "scopeThis": true}
	preview := fx.post("/api/grant/preview", body, cookie)
	if preview.Code != http.StatusOK {
		t.Fatalf("preview %d %s", preview.Code, preview.Body)
	}
	body["summary"] = decodeBody(t, preview)["summary"]
	rec := fx.post("/api/grant/create", body, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("create %d %s", rec.Code, rec.Body)
	}
	creates := fx.fb.framesOfType("grant.create")
	if len(creates) != 1 {
		t.Fatalf("create frames %v", creates)
	}
	want := map[string]any{
		"type": "grant.create", "match": "git -C /srv/agent/repo push origin agent/feature",
		"duration": float64(1_800_000), "note": "ship", "requestId": float64(41), "scope": "request",
	}
	if got := stripRef(t, creates[0]); !reflect.DeepEqual(got, want) {
		t.Fatalf("frame\n got %v\nwant %v", got, want)
	}
	if _, still := fx.broker.Pending(41); !still {
		t.Fatal("request left the queue before the broker confirmed the removal")
	}
	fx.barrier()
	if len(fx.fb.decisions()) != 0 {
		t.Fatalf("an approve frame was sent alongside the grant: %v", fx.fb.decisions())
	}
	fx.fb.send(map[string]any{"type": "remove", "id": 41, "by": "pane"})
	waitFor(t, "broker removal", func() bool { _, ok := fx.broker.Pending(41); return !ok })
	fx.barrier()
	if len(fx.fb.decisions()) != 0 {
		t.Fatal("an approve frame followed the removal")
	}
}

func TestGrantDefaultsToAllSessionsWhenNotPinned(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerGrants(true, "", false))
	fx.addPending(fullAdd(fx, 41))
	cookie := fx.phoneCookie()
	body := map[string]any{"requestId": 41, "fingerprint": fx.fp(41), "pattern": "git status", "duration": "15m", "note": ""}
	body["summary"] = decodeBody(t, fx.post("/api/grant/preview", body, cookie))["summary"]
	if rec := fx.post("/api/grant/create", body, cookie); rec.Code != http.StatusOK {
		t.Fatalf("create %d %s", rec.Code, rec.Body)
	}
	got := stripRef(t, fx.fb.framesOfType("grant.create")[0])
	if got["scope"] != "all" || got["duration"] != "15m" {
		t.Fatalf("frame %v", got)
	}
}

func TestRefusedGrantNeverApprovesAndLeavesTheRequestPending(t *testing.T) {
	fx := newFixture(t)
	const refusal = "pattern would allow-list bypass canaries: sudo"
	fx.fb.setHook(answerGrants(false, refusal, false))
	fx.addPending(fullAdd(fx, 41))
	cookie := fx.phoneCookie()
	body := map[string]any{"requestId": 41, "fingerprint": fx.fp(41), "pattern": "sudo *", "duration": "15m", "note": ""}
	body["summary"] = decodeBody(t, fx.post("/api/grant/preview", body, cookie))["summary"]
	rec := fx.post("/api/grant/create", body, cookie)
	if rec.Code != http.StatusUnprocessableEntity || decodeBody(t, rec)["error"] != refusal {
		t.Fatalf("refusal not relayed: %d %s", rec.Code, rec.Body)
	}
	time.Sleep(50 * time.Millisecond)
	fx.barrier()
	if len(fx.fb.decisions()) != 0 {
		t.Fatalf("approve sent after a refused grant: %v", fx.fb.decisions())
	}
	if _, ok := fx.broker.Pending(41); !ok {
		t.Fatal("request left the queue after a refused grant")
	}
	if n := len(fx.fb.framesOfType("grant.create")); n != 1 {
		t.Fatalf("create frames: %d", n)
	}
}

func TestGrantCreateRefusesAStaleSummaryAndSendsNothing(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerGrants(true, "", false))
	fx.addPending(fullAdd(fx, 41))
	cookie := fx.phoneCookie()
	body := map[string]any{"requestId": 41, "fingerprint": fx.fp(41), "pattern": "git status", "duration": "15m", "note": "", "summary": "Auto-approve `ls` from all sessions with no creds, no profile, no AWS, for 15m. Then approve #41."}
	if rec := fx.post("/api/grant/create", body, cookie); rec.Code != http.StatusConflict {
		t.Fatalf("stale summary accepted: %d", rec.Code)
	}
	fx.barrier()
	if len(fx.fb.framesOfType("grant.create")) != 0 {
		t.Fatal("a grant was sent whose summary the human did not see")
	}
}

func TestGrantCreateGuards(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerGrants(true, "", false))
	unverified := fullAdd(fx, 50)
	unverified["session"] = map[string]any{"id": "x", "status": "unverified"}
	fx.addPending(unverified)
	notGrantable := fullAdd(fx, 51)
	notGrantable["grantable"] = false
	fx.addPending(notGrantable)
	cookie := fx.phoneCookie()
	cases := []struct {
		name string
		body map[string]any
		code int
	}{
		{"scope pin on an unverified session", map[string]any{"requestId": 50, "pattern": "ls", "duration": "15m", "scopeThis": true}, http.StatusBadRequest},
		{"request not grantable", map[string]any{"requestId": 51, "pattern": "ls", "duration": "15m"}, http.StatusConflict},
		{"request not pending", map[string]any{"requestId": 52, "pattern": "ls", "duration": "15m"}, http.StatusConflict},
		{"pattern too long", map[string]any{"requestId": 50, "pattern": strings.Repeat("a", 501), "duration": "15m"}, http.StatusBadRequest},
		{"note too long", map[string]any{"requestId": 50, "pattern": "ls", "duration": "15m", "note": strings.Repeat("a", 201)}, http.StatusBadRequest},
	}
	for _, tc := range cases {
		tc.body["fingerprint"] = fx.fp(tc.body["requestId"].(int))
		if rec := fx.post("/api/grant/preview", tc.body, cookie); rec.Code != tc.code {
			t.Fatalf("%s: preview %d", tc.name, rec.Code)
		}
		tc.body["summary"] = "x"
		if rec := fx.post("/api/grant/create", tc.body, cookie); rec.Code != tc.code {
			t.Fatalf("%s: create %d", tc.name, rec.Code)
		}
	}
	fx.barrier()
	if len(fx.fb.framesOfType("grant.create")) != 0 {
		t.Fatal("a guarded grant reached the broker")
	}
}

func TestGrantEditExtendAndRevokeFrames(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerGrants(true, "", false))
	cookie := fx.phoneCookie()
	for _, tc := range []struct {
		path string
		body map[string]any
		want map[string]any
	}{
		{"/api/grant/edit", map[string]any{"id": "g1", "match": "git status", "note": "n"}, map[string]any{"type": "grant.edit", "id": "g1", "match": "git status", "note": "n"}},
		{"/api/grant/extend", map[string]any{"id": "g1", "duration": "2h"}, map[string]any{"type": "grant.extend", "id": "g1", "duration": float64(7_200_000)}},
		{"/api/grant/extend", map[string]any{"id": "g1", "duration": "15m"}, map[string]any{"type": "grant.extend", "id": "g1", "duration": "15m"}},
		{"/api/grant/revoke", map[string]any{"id": "g1"}, map[string]any{"type": "grant.revoke", "id": "g1"}},
	} {
		if rec := fx.post(tc.path, tc.body, cookie); rec.Code != http.StatusOK {
			t.Fatalf("%s %d %s", tc.path, rec.Code, rec.Body)
		}
		frames := fx.fb.framesOfType(tc.want["type"].(string))
		if got := stripRef(t, frames[len(frames)-1]); !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%s\n got %v\nwant %v", tc.path, got, tc.want)
		}
	}
	fx.fb.setHook(answerGrants(false, "revoked in memory; NOT persisted", false))
	rec := fx.post("/api/grant/revoke", map[string]any{"id": "g1"}, cookie)
	if rec.Code != http.StatusUnprocessableEntity || decodeBody(t, rec)["error"] != "revoked in memory; NOT persisted" {
		t.Fatalf("broker error not relayed whole: %d %s", rec.Code, rec.Body)
	}
}

func TestGrantsBroadcastReplacesTheList(t *testing.T) {
	fx := newFixture(t)
	exp := fx.clock.Now().Add(time.Hour).UnixMilli()
	fx.fb.send(map[string]any{"type": "grants", "op": "create", "id": "g1", "grants": []map[string]any{
		{"id": "g1", "match": "git status", "creds": []string{"GH_TOKEN"}, "expiresAt": exp, "note": "n", "uses": 2, "session": "*"},
		{"id": "g2", "match": "ls", "creds": []string{}, "expiresAt": nil, "note": "", "uses": 0, "session": map[string]any{"pid": 4242, "starttime": 9, "label": "abcd1234"}},
	}})
	waitFor(t, "grants", func() bool { return len(fx.broker.Snapshot().Grants) == 2 })
	grants := snapshotOf(t, fx)["grants"].([]any)
	g1, g2 := grants[0].(map[string]any), grants[1].(map[string]any)
	if g1["scope"] != "all sessions" || g1["context"] != "creds GH_TOKEN" || g2["scope"] != "session abcd1234" || g2["expiresAt"] != nil {
		t.Fatalf("grants %v", grants)
	}
	if _, leaked := g2["session"]; leaked {
		t.Fatal("session pid/starttime identity forwarded to the browser")
	}
	if strings.Contains(string(mustJSON(t, grants)), "4242") {
		t.Fatal("pid forwarded to the browser")
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestModeRulesAndFrames(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(func(f *fakeBroker, frame map[string]any) {
		if frame["type"] != "mode.set" {
			return
		}
		if frame["mode"] == "bypass" && frame["duration"] == "indefinite" {
			f.send(map[string]any{"type": "mode.result", "op": "set", "ref": frame["ref"], "ok": false, "error": "bypass needs a finite duration: 15m, 1h, 8h, until-midnight, or a positive integer of milliseconds"})
			return
		}
		f.send(map[string]any{"type": "mode.result", "op": "set", "ref": frame["ref"], "ok": true, "mode": frame["mode"], "expiresAt": nil})
	})
	fx.fb.send(map[string]any{"type": "mode", "mode": "normal", "expiresAt": nil})
	waitFor(t, "mode", func() bool { return fx.broker.Mode() == "normal" })
	cookie := fx.phoneCookie()
	modeFrames := func() []map[string]any { return fx.fb.framesOfType("mode.set") }

	if rec := fx.post("/api/mode", map[string]any{"mode": "lockdown"}, cookie); rec.Code != http.StatusOK {
		t.Fatalf("lockdown %d %s", rec.Code, rec.Body)
	}
	if got := stripRef(t, modeFrames()[0]); !reflect.DeepEqual(got, map[string]any{"type": "mode.set", "mode": "lockdown"}) {
		t.Fatalf("lockdown frame %v", got)
	}
	waitFor(t, "lockdown", func() bool { return fx.broker.Mode() == "lockdown" })

	if rec := fx.post("/api/mode", map[string]any{"mode": "normal"}, cookie); rec.Code != http.StatusBadRequest {
		t.Fatalf("leaving lockdown without confirm: %d", rec.Code)
	}
	if len(modeFrames()) != 1 {
		t.Fatal("unconfirmed normal reached the broker")
	}
	if rec := fx.post("/api/mode", map[string]any{"mode": "normal", "confirm": true}, cookie); rec.Code != http.StatusOK {
		t.Fatalf("confirmed normal %d %s", rec.Code, rec.Body)
	}
	waitFor(t, "normal", func() bool { return fx.broker.Mode() == "normal" })
	if rec := fx.post("/api/mode", map[string]any{"mode": "normal"}, cookie); rec.Code != http.StatusOK {
		t.Fatalf("normal while already normal needs no confirm: %d", rec.Code)
	}
	before := len(modeFrames())
	for name, body := range map[string]map[string]any{
		"bypass without confirm":  {"mode": "bypass", "duration": "15m"},
		"bypass without duration": {"mode": "bypass", "confirm": true},
		"bypass blank duration":   {"mode": "bypass", "duration": "   ", "confirm": true},
		"unknown mode":            {"mode": "yolo", "confirm": true},
	} {
		if rec := fx.post("/api/mode", body, cookie); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", name, rec.Code)
		}
	}
	if len(modeFrames()) != before {
		t.Fatal("an invalid mode change reached the broker")
	}
	if rec := fx.post("/api/mode", map[string]any{"mode": "bypass", "duration": "30m", "confirm": true}, cookie); rec.Code != http.StatusOK {
		t.Fatalf("bypass %d %s", rec.Code, rec.Body)
	}
	frames := modeFrames()
	if got := stripRef(t, frames[len(frames)-1]); !reflect.DeepEqual(got, map[string]any{"type": "mode.set", "mode": "bypass", "duration": float64(1_800_000)}) {
		t.Fatalf("bypass frame %v", got)
	}
	rec := fx.post("/api/mode", map[string]any{"mode": "bypass", "duration": "indefinite", "confirm": true}, cookie)
	if rec.Code != http.StatusUnprocessableEntity || !strings.HasPrefix(decodeBody(t, rec)["error"].(string), "bypass needs a finite duration") {
		t.Fatalf("broker refusal not relayed: %d %s", rec.Code, rec.Body)
	}
}

func TestModeStatusKeepsAnIndefiniteExpiryNull(t *testing.T) {
	fx := newFixture(t)
	fx.fb.send(map[string]any{"type": "mode", "mode": "bypass", "expiresAt": nil})
	waitFor(t, "bypass", func() bool { return fx.broker.Mode() == "bypass" })
	if mode := snapshotOf(t, fx)["mode"].(map[string]any); mode["mode"] != "bypass" || mode["expiresAt"] != nil {
		t.Fatalf("null expiry became %v", mode)
	}
	exp := fx.clock.Now().Add(time.Hour).UnixMilli()
	fx.fb.send(map[string]any{"type": "mode", "mode": "bypass", "expiresAt": exp})
	waitFor(t, "expiry", func() bool { m := fx.broker.Snapshot().Mode; return m.ExpiresAt != nil && *m.ExpiresAt == exp })
	fx.fb.send(map[string]any{"type": "mode", "mode": "normal", "expiresAt": nil})
	waitFor(t, "normal", func() bool { m := fx.broker.Snapshot().Mode; return m.Mode == "normal" && m.ExpiresAt == nil })
}

func TestActivityNeverForwardsCommandOutput(t *testing.T) {
	fx := newFixture(t)
	lines := []string{
		`{"timestamp":"t","requestId":3,"action":"cat secret","reason":123,"profile":{"name":"x"},"decision":"allow","decisionReason":"Allowed by grant abcd","mode":"normal","grantId":"abcd","result":{"exitCode":0,"stdout":"SECRET_STDOUT","stderr":"SECRET_ERR","durationMs":5}}`,
		`{"timestamp":"12:01","result":{"stdout":"SECRET_STDOUT","stderr":"SECRET_ERR"}}`,
		`{not json SECRET_STDOUT`,
		`{"action":"ls","decision":"allow","decisionReason":"Allowed by policy rule","result":{"exitCode":2,"durationMs":500,"stdout":"SECRET_STDOUT","stderr":"SECRET_ERR"},"stdout":"SECRET_STDOUT"}`,
	}
	for _, l := range lines {
		fx.fb.send(map[string]any{"type": "activity", "line": l})
	}
	waitFor(t, "activity", func() bool { return len(fx.broker.Snapshot().Activity) == len(lines) })
	body := fx.get("/api/state", fx.phoneCookie()).Body.String()
	for _, banned := range []string{"SECRET", "stdout", "stderr"} {
		if strings.Contains(body, banned) {
			t.Fatalf("state leaks %q: %s", banned, body)
		}
	}
	containsAll(t, body, "exit 0 · 5ms", "exit 2 · 500ms", unreadableAudit, "12:01 "+unreadableAudit, "Grant #abcd")
}

func TestActivityStreamPresentsDecisionLinesAndGlyphs(t *testing.T) {
	fx := newFixture(t)
	for _, l := range []string{
		`{"action":"ls","decision":"allow","decisionReason":"Allowed by policy rule"}`,
		`{"action":"rm","decision":"deny","decisionReason":"Denied by policy rule"}`,
		`{"action":"git push","decision":"allow","decisionReason":"Approved by the operator","profile":"personal","reason":"ship","session":{"id":"s1","status":"verified"}}`,
		`{"action":"grant create: ls","decision":"grant-create","grantId":"g1","decisionReason":"g1 expires never uses 0 · session abcd1234 - note"}`,
	} {
		fx.fb.send(map[string]any{"type": "activity", "line": l})
	}
	waitFor(t, "activity", func() bool { return len(fx.broker.Snapshot().Activity) == 4 })
	rows := snapshotOf(t, fx)["activity"].([]any)
	want := []struct{ glyph, tone, decision string }{
		{"✓", "pass", "Allowed by policy rule"},
		{"✗", "fail", "Denied by policy rule"},
		{"✓", "pass", "Approved by the operator · personal — ship"},
		{"◆", "phos", "Grant #g1 (session abcd1234) — note"},
	}
	for i, w := range want {
		r := rows[i].(map[string]any)
		if r["glyph"] != w.glyph || r["tone"] != w.tone || r["decision"] != w.decision {
			t.Fatalf("row %d: %v", i, r)
		}
	}
}

func walkStrings(v any, visit func(string)) {
	switch x := v.(type) {
	case string:
		visit(x)
	case []any:
		for _, e := range x {
			walkStrings(e, visit)
		}
	case map[string]any:
		for k, e := range x {
			visit(k)
			walkStrings(e, visit)
		}
	}
}

func hasTerminalControl(s string) (rune, bool) {
	for _, r := range s {
		if r == '\n' {
			continue
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			return r, true
		}
	}
	return 0, false
}

const (
	dirt      = "\x1b[2J\x1b]52;c;cm0gLXJmIH4K\x07\u009b\u202e\u200f\u2066\x7f"
	dirtInert = "[2J]52;c;cm0gLXJmIH4K"
)

func TestEveryForwardedFieldIsSanitized(t *testing.T) {
	fx := newFixture(t)
	d := func(s string) string { return s + dirt }
	add := map[string]any{
		"type": "add", "requestId": 7,
		"action": d("git push"), "reason": d("why"), "details": d("--- a") + "\n" + d("+b"),
		"credentials": []string{d("TOK")}, "context": d("ctx"), "profile": d("prof"), "cwd": d("/x"),
		"aws":       map[string]any{"profile": d("aws"), "accountId": d("id"), "roleName": d("role")},
		"expiresAt": fx.clock.Now().Add(time.Minute).UnixMilli(), "timeoutMs": 60000,
		"argv": []string{"git", d("status")}, "grantable": true,
		"session": map[string]any{"id": d("sess"), "status": "verified", "herdrPane": d("P1"), "claims": d("other")},
	}
	fx.addPending(add)
	fx.fb.send(map[string]any{"type": "grants", "grants": []map[string]any{{
		"id": d("g"), "match": d("git"), "profile": d("p"), "awsProfile": d("a"), "awsAccountId": d("i"), "awsRoleName": d("r"),
		"creds": []string{d("C")}, "note": d("n"), "uses": 1, "expiresAt": nil,
		"session": map[string]any{"pid": 77, "starttime": 5, "label": d("lab")},
	}}})
	line, _ := json.Marshal(map[string]string{"timestamp": d("t"), "decision": d("allow"), "action": d("echo"), "decisionReason": d("r"), "grantId": d("g"), "reason": d("x"), "profile": d("pf")})
	fx.fb.send(map[string]any{"type": "activity", "line": string(line)})
	fx.fb.send(map[string]any{"type": "activity", "line": d("plain text")})
	fx.fb.send(map[string]any{"type": "activity.result", "ok": false, "error": d("activity off")})
	fx.fb.send(map[string]any{"type": "mode", "mode": d("lockdown")})
	waitFor(t, "all frames", func() bool {
		s := fx.broker.Snapshot()
		return len(s.Grants) == 1 && len(s.Activity) == 2 && s.Notice != "" && s.Mode.Mode != ""
	})
	state := decodeBody(t, fx.get("/api/state", fx.phoneCookie()))
	checked := 0
	walkStrings(state, func(s string) {
		checked++
		if r, bad := hasTerminalControl(s); bad {
			t.Fatalf("string %q carries %U", s, r)
		}
	})
	if checked < 40 {
		t.Fatalf("only %d strings were checked", checked)
	}
	card := state["pending"].([]any)[0].(map[string]any)
	if card["action"] != "git push"+dirtInert || card["details"] != "--- a"+dirtInert+"\n+b"+dirtInert || card["context"] != "ctx"+dirtInert {
		t.Fatalf("clean text was altered: %v", card)
	}
	preview := fx.post("/api/grant/preview", map[string]any{"requestId": 7, "fingerprint": fx.fp(7), "pattern": d("git status"), "duration": "15m", "note": "", "scopeThis": true}, fx.phoneCookie())
	walkStrings(decodeBody(t, preview), func(s string) {
		if r, bad := hasTerminalControl(s); bad {
			t.Fatalf("preview string %q carries %U", s, r)
		}
	})
	fx.fb.setHook(answerGrants(false, d("broker says no"), false))
	create := map[string]any{"requestId": 7, "fingerprint": fx.fp(7), "pattern": "git status", "duration": "15m", "note": ""}
	create["summary"] = decodeBody(t, fx.post("/api/grant/preview", create, fx.phoneCookie()))["summary"]
	rec := fx.post("/api/grant/create", create, fx.phoneCookie())
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("create %d %s", rec.Code, rec.Body)
	}
	walkStrings(decodeBody(t, rec), func(s string) {
		if r, bad := hasTerminalControl(s); bad {
			t.Fatalf("error string %q carries %U", s, r)
		}
	})
}

type eventStream struct {
	t      *testing.T
	events chan string
	ctx    context.Context
}

func openStream(t *testing.T, fx *fixture) *eventStream {
	t.Helper()
	return openStreamWith(t, fx, fx.session("nPHONE"))
}

func openStreamWith(t *testing.T, fx *fixture, cookie string) *eventStream {
	t.Helper()
	return openStreamAt(t, fx, cookie, "/api/events")
}

func openStreamAt(t *testing.T, fx *fixture, cookie, path string) *eventStream {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = phoneAddr
		fx.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+path, nil)
	req.Header.Set("Cookie", sessionCookie+"="+cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	es := &eventStream{t: t, events: make(chan string, 64), ctx: ctx}
	go func() {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<16), 1<<22)
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "event: ") || strings.HasPrefix(sc.Text(), "data: ") {
				es.events <- sc.Text()
			}
		}
		close(es.events)
	}()
	return es
}

func (es *eventStream) next() string {
	es.t.Helper()
	select {
	case e, ok := <-es.events:
		if !ok {
			return "<closed>"
		}
		return e
	case <-es.ctx.Done():
		es.t.Fatal("timed out reading the event stream")
		return ""
	}
}

func TestEventStreamPushesStateAndLocksWhenTheSessionExpires(t *testing.T) {
	fx := newFixture(t)
	fx.app.heartbeat = 30 * time.Millisecond
	es := openStream(t, fx)
	if got := es.next(); got != "event: state" {
		t.Fatalf("first event %q", got)
	}
	es.next()
	fx.fb.send(fullAdd(fx, 41))
	var sawAdd bool
	for i := 0; i < 8 && !sawAdd; i++ {
		sawAdd = strings.Contains(es.next(), `"id":41`)
	}
	if !sawAdd {
		t.Fatal("added request never reached the stream")
	}
	fx.clock.Advance(sessionIdle + time.Minute)
	var locked bool
	for i := 0; i < 20; i++ {
		e := es.next()
		if e == "event: locked" {
			locked = true
		}
		if e == "<closed>" {
			break
		}
	}
	if !locked {
		t.Fatal("stream stayed open after the session expired")
	}
}

func TestEventStreamHeartbeatIsANamedPingEventTheClientCanSee(t *testing.T) {
	fx := newFixture(t)
	fx.app.heartbeat = 20 * time.Millisecond
	es := openStream(t, fx)
	if got := es.next(); got != "event: state" {
		t.Fatalf("first event %q", got)
	}
	es.next()
	if got := es.next(); got != "event: ping" {
		t.Fatalf("heartbeat %q, want a ping event (a comment line is invisible to EventSource)", got)
	}
	if got := es.next(); got != "data: {}" {
		t.Fatalf("ping data %q", got)
	}
}

func TestEventStreamNeverPushesStateToAnExpiredSession(t *testing.T) {
	fx := newFixture(t)
	fx.app.heartbeat = time.Hour
	es := openStream(t, fx)
	es.next()
	es.next()
	fx.clock.Advance(sessionIdle + time.Minute)
	fx.fb.send(fullAdd(fx, 77))
	waitFor(t, "pending", func() bool { _, ok := fx.broker.Pending(77); return ok })
	for i := 0; i < 4; i++ {
		e := es.next()
		if strings.Contains(e, `"id":77`) || strings.Contains(e, "event: state") {
			t.Fatalf("state was pushed to an expired session: %q", e)
		}
		if e == "event: locked" || e == "<closed>" {
			return
		}
	}
	t.Fatal("stream neither locked nor closed")
}

func TestOpeningTheEventStreamDoesNotExtendTheIdleWindow(t *testing.T) {
	fx := newFixture(t)
	fx.app.heartbeat = time.Hour
	cookie := fx.session("nPHONE")
	fx.clock.Advance(59 * time.Minute)
	es := openStreamWith(t, fx, cookie)
	es.next()
	fx.clock.Advance(2 * time.Minute)
	if rec := fx.get("/api/state", withCookie(cookie)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("the event stream kept an idle session alive: %d", rec.Code)
	}
}
