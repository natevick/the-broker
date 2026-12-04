package main

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func queuedExec(id int) map[string]any {
	return map[string]any{
		"id": id, "command": "touch", "args": []string{"/srv/agent/x/a"}, "profile": "workco", "awsProfile": "corp-rw",
		"credentials": []string{"GH_TOKEN"}, "cwd": "/srv/empty", "fullCommand": "touch /srv/agent/x/a", "reason": "needs a marker\x1b[2J",
		"queuedAt": "2026-10-24T01:02:03.000Z",
	}
}

func queuedWrite(id int, content string) map[string]any {
	return map[string]any{
		"id": id, "command": "", "fullCommand": "write /srv/agent/x/w.txt", "queuedAt": "2026-10-24T01:02:04.000Z",
		"writeFile": map[string]any{"path": "/srv/agent/x/w.txt", "content": content},
	}
}

func (fx *fixture) pushQueue(items ...map[string]any) {
	fx.t.Helper()
	fx.fb.send(map[string]any{"type": "queue", "items": items})
	n := len(items)
	waitFor(fx.t, "queue push", func() bool { return len(fx.snapshotQueue()) == n })
}

func (fx *fixture) snapshotQueue() []QueueView {
	return fx.broker.Snapshot().Queue
}

func answerQueue(ok bool, errText string) func(*fakeBroker, map[string]any) {
	return func(f *fakeBroker, frame map[string]any) {
		typ, _ := frame["type"].(string)
		if typ != "queue.approve" && typ != "queue.deny" {
			return
		}
		res := map[string]any{"type": "queue.result", "op": typ[6:], "ref": frame["ref"], "ok": ok, "id": frame["id"]}
		if ok && typ == "queue.approve" {
			res["status"], res["exitCode"] = 200, 0
		}
		if !ok {
			res["error"] = errText
		}
		f.send(res)
	}
}

func TestQueuedItemsReachTheSnapshotWithCleanedContextAndTheFullWriteContent(t *testing.T) {
	fx := newFixture(t)
	body := "<script>alert(1)</script>\n\x1b[31mred\x1b[0m\n" + strings.Repeat("line\n", 200)
	fx.pushQueue(queuedExec(1792000000001), queuedWrite(1792000000002, body))
	q := fx.snapshotQueue()
	exec, write := q[0], q[1]
	if exec.Kind != "command" || exec.Action != "touch /srv/agent/x/a" || exec.Cwd != "/srv/empty" || exec.Profile != "workco" || exec.AWSProfile != "corp-rw" ||
		len(exec.Creds) != 1 || exec.Creds[0] != "GH_TOKEN" || exec.Reason != "needs a marker[2J" || exec.QueuedAt != 1792803723000 {
		t.Fatalf("exec %+v", exec)
	}
	want := "<script>alert(1)</script>\n[31mred[0m\n" + strings.Repeat("line\n", 200)
	if write.Kind != "write" || write.Path != "/srv/agent/x/w.txt" || write.Bytes != len(body) || write.Content != want {
		t.Fatalf("write %q bytes %d content %q", write.Path, write.Bytes, write.Content[:60])
	}
	if strings.ContainsRune(write.Content, 0x1b) || strings.ContainsRune(exec.Reason, 0x1b) {
		t.Fatal("an escape character reached the view")
	}
}

func TestQueuePushesReplaceTheListAndADisconnectEmptiesIt(t *testing.T) {
	fx := newFixture(t)
	fx.pushQueue(queuedExec(1), queuedExec(2))
	fx.pushQueue(queuedExec(2))
	if q := fx.snapshotQueue(); q[0].ID != 2 {
		t.Fatalf("after a removal push: %+v", q)
	}
	fx.fb.dropConn()
	waitFor(t, "disconnect", func() bool { return len(fx.snapshotQueue()) == 0 })
}

func TestApproveAndDenyReachTheBrokerFromAnUnlockedSession(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerQueue(true, ""))
	fx.pushQueue(queuedExec(1), queuedExec(2))
	cookie := fx.phoneCookie()
	rec := fx.post("/api/queue/approve", map[string]any{"id": 1}, cookie)
	if rec.Code != http.StatusOK || decodeBody(t, rec)["exitCode"] != float64(0) {
		t.Fatalf("approve %d %s", rec.Code, rec.Body)
	}
	if rec := fx.post("/api/queue/deny", map[string]any{"id": 2}, cookie); rec.Code != http.StatusOK {
		t.Fatalf("deny %d %s", rec.Code, rec.Body)
	}
	if a, d := fx.fb.framesOfType("queue.approve"), fx.fb.framesOfType("queue.deny"); len(a) != 1 || a[0]["id"] != float64(1) || len(d) != 1 || d[0]["id"] != float64(2) {
		t.Fatalf("frames %v %v", a, d)
	}
}

func TestQueueDecisionsAreRefusedLockedForgedOrForAnItemNeverShown(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerQueue(true, ""))
	fx.pushQueue(queuedExec(1))
	cookie := fx.phoneCookie()
	locked := fx.phoneCookie()
	fx.post("/api/lock", map[string]any{}, locked)
	for _, path := range []string{"/api/queue/approve", "/api/queue/deny"} {
		body := map[string]any{"id": 1}
		cases := map[string]struct {
			want int
			opts []reqOpt
		}{
			"no cookie":   {http.StatusUnauthorized, nil},
			"locked":      {http.StatusUnauthorized, []reqOpt{locked}},
			"no csrf":     {http.StatusForbidden, []reqOpt{cookie, withoutHeader("X-Broker-Web")}},
			"bad origin":  {http.StatusForbidden, []reqOpt{cookie, withHeader("Origin", "https://evil.example")}},
			"cross site":  {http.StatusForbidden, []reqOpt{cookie, withHeader("Sec-Fetch-Site", "cross-site")}},
			"never shown": {http.StatusConflict, []reqOpt{cookie}},
		}
		for name, c := range cases {
			b := body
			if name == "never shown" {
				b = map[string]any{"id": 99}
			}
			if rec := fx.post(path, b, c.opts...); rec.Code != c.want {
				t.Fatalf("%s %s: %d %s", path, name, rec.Code, rec.Body)
			}
		}
	}
	fx.barrier()
	if n := len(fx.fb.framesOfType("queue.approve")) + len(fx.fb.framesOfType("queue.deny")); n != 0 {
		t.Fatalf("%d refused requests reached the broker", n)
	}
}

func TestABrokerRefusalIsRelayedAndNothingIsClaimedDone(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerQueue(false, "Proxy is in lockdown mode"))
	fx.pushQueue(queuedExec(1))
	rec := fx.post("/api/queue/approve", map[string]any{"id": 1}, fx.phoneCookie())
	if rec.Code != http.StatusUnprocessableEntity || decodeBody(t, rec)["error"] != "Proxy is in lockdown mode" {
		t.Fatalf("approve in lockdown: %d %s", rec.Code, rec.Body)
	}
}

func denyAllBody(ids ...int) map[string]any { return map[string]any{"ids": ids} }

func answerQueueExcept(refused map[int]string) func(*fakeBroker, map[string]any) {
	return func(f *fakeBroker, frame map[string]any) {
		if frame["type"] != "queue.deny" {
			return
		}
		res := map[string]any{"type": "queue.result", "op": "deny", "ref": frame["ref"], "ok": true, "id": frame["id"]}
		if why, no := refused[int(frame["id"].(float64))]; no {
			res["ok"], res["error"] = false, why
		}
		f.send(res)
	}
}

func resultsOf(t *testing.T, rec *httptest.ResponseRecorder) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, r := range decodeBody(t, rec)["results"].([]any) {
		out = append(out, r.(map[string]any))
	}
	return out
}

func TestDenyAllDeniesOnlyTheIdsSentAndAuditsEachLikeASingleDeny(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerQueueExcept(nil))
	fx.pushQueue(queuedExec(1), queuedExec(2), queuedWrite(3, "x"))
	rec := fx.post("/api/queue/deny-batch", denyAllBody(1, 2), fx.phoneCookie())
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got := resultsOf(t, rec); len(got) != 2 || got[0]["ok"] != true || got[1]["ok"] != true {
		t.Fatalf("results %v", got)
	}
	frames := fx.fb.framesOfType("queue.deny")
	if len(frames) != 2 || frames[0]["id"] != float64(1) || frames[1]["id"] != float64(2) {
		t.Fatalf("frames %v", frames)
	}
	if len(fx.fb.framesOfType("queue.approve")) != 0 || len(fx.fb.decisions()) != 0 {
		t.Fatal("something other than a queue deny was sent")
	}
	logs := fx.logs.String()
	containsAll(t, logs, "action=queue.deny", "request=1 batch=2", "request=2 batch=2")
	if strings.Contains(logs, "request=3") {
		t.Fatalf("an id that was not sent was audited:\n%s", logs)
	}
	single := fx.post("/api/queue/deny", map[string]any{"id": 3}, fx.phoneCookie())
	if single.Code != http.StatusOK || strings.Count(fx.logs.String(), "action=queue.deny") != 3 {
		t.Fatalf("a single deny stopped matching the batch audit: %d\n%s", single.Code, fx.logs.String())
	}
}

func TestDenyAllSkipsWhatIsGoneOrBusyAndStillDeniesTheRest(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerQueueExcept(map[int]string{2: "queued item not found", 3: "queued item is being approved"}))
	fx.pushQueue(queuedExec(1), queuedExec(2), queuedExec(3), queuedExec(4))
	rec := fx.post("/api/queue/deny-batch", denyAllBody(1, 2, 3, 99, 4), fx.phoneCookie())
	got := resultsOf(t, rec)
	var oks []bool
	for _, r := range got {
		oks = append(oks, r["ok"] == true)
	}
	if rec.Code != http.StatusOK || !reflect.DeepEqual(oks, []bool{true, false, false, false, true}) {
		t.Fatalf("%d %v", rec.Code, got)
	}
	if got[1]["error"] != "queued item not found" || got[2]["error"] != "queued item is being approved" || got[3]["error"] != errNotQueued.Error() {
		t.Fatalf("skip reasons %v", got)
	}
	if n := len(fx.fb.framesOfType("queue.deny")); n != 4 {
		t.Fatalf("%d frames: an id that was never shown reached the broker", n)
	}
	if logs := fx.logs.String(); strings.Contains(logs, "request=2 ") || strings.Contains(logs, "request=3 ") || strings.Contains(logs, "request=99") {
		t.Fatalf("a skipped id was audited as denied:\n%s", logs)
	}
}

func TestDenyAllRefusesAMalformedBatchBeforeAnythingIsSent(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerQueueExcept(nil))
	fx.pushQueue(queuedExec(1))
	cookie := fx.phoneCookie()
	big := make([]int, denyBatchLimit+1)
	for i := range big {
		big[i] = i + 1
	}
	for name, body := range map[string]any{
		"empty":      denyAllBody(),
		"missing":    map[string]any{},
		"oversized":  denyAllBody(big...),
		"zero":       denyAllBody(1, 0),
		"negative":   denyAllBody(-1),
		"duplicate":  denyAllBody(1, 1),
		"string id":  map[string]any{"ids": []string{"1"}},
		"fraction":   map[string]any{"ids": []float64{1.5}},
		"single id":  map[string]any{"id": 1},
		"extra keys": map[string]any{"ids": []int{1}, "decision": "approve"},
	} {
		if rec := fx.post("/api/queue/deny-batch", body, cookie); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	fx.barrier()
	if n := len(fx.fb.framesOfType("queue.deny")); n != 0 {
		t.Fatalf("%d frames from refused batches", n)
	}
}

func TestDenyAllIsRefusedLockedForgedOrCrossSite(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerQueueExcept(nil))
	fx.pushQueue(queuedExec(1))
	cookie := fx.phoneCookie()
	locked := fx.phoneCookie()
	fx.post("/api/lock", map[string]any{}, locked)
	cases := map[string]struct {
		want int
		opts []reqOpt
	}{
		"no cookie":  {http.StatusUnauthorized, nil},
		"locked":     {http.StatusUnauthorized, []reqOpt{locked}},
		"no csrf":    {http.StatusForbidden, []reqOpt{cookie, withoutHeader("X-Broker-Web")}},
		"bad origin": {http.StatusForbidden, []reqOpt{cookie, withHeader("Origin", "https://evil.example")}},
		"cross site": {http.StatusForbidden, []reqOpt{cookie, withHeader("Sec-Fetch-Site", "cross-site")}},
	}
	for name, c := range cases {
		if rec := fx.post("/api/queue/deny-batch", denyAllBody(1), c.opts...); rec.Code != c.want {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	fx.barrier()
	if n := len(fx.fb.framesOfType("queue.deny")); n != 0 {
		t.Fatalf("%d refused requests reached the broker", n)
	}
}

func TestDenyAllOnAnIdThatIsAlsoALivePromptLeavesThePromptAlone(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerQueueExcept(nil))
	fx.addPending(plainAdd(fx, 5, nil))
	fx.pushQueue(queuedExec(5))
	rec := fx.post("/api/queue/deny-batch", denyAllBody(5), fx.phoneCookie())
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(fx.fb.decisions()) != 0 {
		t.Fatalf("a live prompt got a decision: %v", fx.fb.decisions())
	}
	if _, ok := fx.broker.Pending(5); !ok {
		t.Fatal("the live prompt was dropped")
	}
}

func TestDenyAllIsDrawnOnlyForANonEmptyQueueAndConfirmsBeforeSendingTheIdsItDrew(t *testing.T) {
	js := staticFiles(t, ".js")
	containsAll(t, js["queued.js"], "const ids = items.map((item) => item.id);", "ids.length > 0 ?", `["Deny all", `+"`(${ids.length})`"+`].join(" ")`, "ctx.actions.queuedDenyAll(ids)")
	app := js["app.js"]
	containsAll(t, app, "async function queuedDenyAll(ids)", `api("/api/queue/deny-batch", { ids })`)
	if sheet, call := strings.Index(app, "await sheet.show({ title: `Deny all ${count}?`"), strings.Index(app, `api("/api/queue/deny-batch"`); sheet < 0 || call < sheet {
		t.Fatal("the batch is sent before the confirmation sheet")
	}
}
