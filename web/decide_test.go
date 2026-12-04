package main

import (
	"net/http"
	"reflect"
	"testing"
)

func TestAlwaysSendsTheAlwaysFrameWithTheFingerprintAndDropsTheRequest(t *testing.T) {
	fx := newFixture(t)
	fx.addPending(plainAdd(fx, 41, nil))
	cookie := fx.phoneCookie()
	if rec := fx.post("/api/always", map[string]any{"id": 41}, cookie); rec.Code != http.StatusConflict {
		t.Fatalf("always without a fingerprint: %d", rec.Code)
	}
	fx.barrier()
	if len(fx.fb.decisions()) != 0 {
		t.Fatal("an unbound always reached the broker")
	}
	if rec := fx.post("/api/always", map[string]any{"id": 41, "fingerprint": fx.fp(41)}, cookie); rec.Code != http.StatusOK {
		t.Fatalf("always %d %s", rec.Code, rec.Body)
	}
	waitFor(t, "always frame", func() bool { return len(fx.fb.decisions()) == 1 })
	if got := fx.fb.decisions()[0]; !reflect.DeepEqual(got, map[string]any{"id": float64(41), "decision": "always"}) {
		t.Fatalf("frame %v", got)
	}
	if _, ok := fx.broker.Pending(41); ok {
		t.Fatal("request not dropped locally")
	}
}

func TestAlwaysIsRefusedUnlessTheServerOffersItAndSendsNothing(t *testing.T) {
	cases := map[string]map[string]any{
		"root":        {"root": true},
		"credentials": {"credentials": []string{"GH_TOKEN"}},
		"aws":         {"aws": map[string]any{"profile": "p", "accountId": "1", "roleName": "r"}},
		"no preview":  {"allowAlwaysRule": ""},
	}
	for name, extra := range cases {
		t.Run(name, func(t *testing.T) {
			fx := newFixture(t)
			fx.addPending(plainAdd(fx, 41, extra))
			if v := snapshotOf(t, fx)["pending"].([]any)[0].(map[string]any); v["allowAlways"] != false {
				t.Fatalf("offered: %v", v["allowAlways"])
			}
			rec := fx.post("/api/always", map[string]any{"id": 41, "fingerprint": fx.fp(41)}, fx.phoneCookie())
			if rec.Code != http.StatusConflict {
				t.Fatalf("always %d %s", rec.Code, rec.Body)
			}
			fx.barrier()
			if len(fx.fb.decisions()) != 0 {
				t.Fatal("a refused always reached the broker")
			}
			if _, ok := fx.broker.Pending(41); !ok {
				t.Fatal("a refused always dropped the request")
			}
		})
	}
}

func TestAlwaysOnAChangedRuleIsStale(t *testing.T) {
	fx := newFixture(t)
	fx.addPending(plainAdd(fx, 41, nil))
	shown := fx.fp(41)
	fx.fb.send(plainAdd(fx, 41, map[string]any{"allowAlwaysRule": "git *"}))
	waitFor(t, "replay", func() bool { e, _ := fx.broker.Pending(41); return e.AllowAlwaysRule == "git *" })
	if rec := fx.post("/api/always", map[string]any{"id": 41, "fingerprint": shown}, fx.phoneCookie()); rec.Code != http.StatusConflict {
		t.Fatalf("always on a rule that changed: %d", rec.Code)
	}
	fx.barrier()
	if len(fx.fb.decisions()) != 0 {
		t.Fatal("a stale always reached the broker")
	}
}

func batchBody(fx *fixture, ids ...int) map[string]any {
	items := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		items = append(items, map[string]any{"id": id, "fingerprint": fx.fp(id)})
	}
	return map[string]any{"items": items}
}

func TestBatchDenyChecksEveryItemAndReportsEachOne(t *testing.T) {
	fx := newFixture(t)
	for _, id := range []int{41, 42, 43} {
		fx.addPending(plainAdd(fx, id, nil))
	}
	body := batchBody(fx, 41, 42, 43)
	fx.fb.send(plainAdd(fx, 42, map[string]any{"reason": "changed after it was shown"}))
	waitFor(t, "replay", func() bool { e, _ := fx.broker.Pending(42); return e.Reason == "changed after it was shown" })
	body["items"] = append(body["items"].([]map[string]any), map[string]any{"id": 99, "fingerprint": "x"})
	rec := fx.post("/api/deny-batch", body, fx.phoneCookie())
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var got []bool
	for _, r := range decodeBody(t, rec)["results"].([]any) {
		got = append(got, r.(map[string]any)["ok"] == true)
	}
	if !reflect.DeepEqual(got, []bool{true, false, true, false}) {
		t.Fatalf("results %v", got)
	}
	waitFor(t, "deny frames", func() bool { return len(fx.fb.decisions()) == 2 })
	for i, id := range []float64{41, 43} {
		if frame := fx.fb.decisions()[i]; !reflect.DeepEqual(frame, map[string]any{"id": id, "decision": "deny"}) {
			t.Fatalf("frame %d: %v", i, frame)
		}
	}
	if _, ok := fx.broker.Pending(42); !ok {
		t.Fatal("the changed request was denied or dropped")
	}
}

func TestBatchDenyRefusesEmptyOversizedAndMalformedBodies(t *testing.T) {
	fx := newFixture(t)
	cookie := fx.phoneCookie()
	big := make([]map[string]any, denyBatchLimit+1)
	for i := range big {
		big[i] = map[string]any{"id": i + 1, "fingerprint": "x"}
	}
	for name, body := range map[string]any{
		"empty":     map[string]any{"items": []any{}},
		"missing":   map[string]any{},
		"oversized": map[string]any{"items": big},
		"decision":  map[string]any{"items": []map[string]any{{"id": 1, "fingerprint": "x", "decision": "approve"}}},
	} {
		if rec := fx.post("/api/deny-batch", body, cookie); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", name, rec.Code)
		}
	}
	fx.barrier()
	if len(fx.fb.decisions()) != 0 {
		t.Fatal("a refused batch reached the broker")
	}
}

func TestThereIsNoBatchApprove(t *testing.T) {
	fx := newFixture(t)
	fx.addPending(plainAdd(fx, 41, nil))
	cookie := fx.phoneCookie()
	for _, path := range []string{"/api/approve-batch", "/api/batch", "/api/decide-batch", "/api/always-batch"} {
		if rec := fx.post(path, batchBody(fx, 41), cookie); rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s is routed: %d", path, rec.Code)
		}
	}
	fx.barrier()
	if len(fx.fb.decisions()) != 0 {
		t.Fatal("something approved")
	}
}

func TestBatchDenyOffline(t *testing.T) {
	fx := newFixture(t)
	fx.addPending(plainAdd(fx, 41, nil))
	body := batchBody(fx, 41)
	fx.fb.dropConn()
	waitFor(t, "disconnect", func() bool { return !fx.broker.Snapshot().Connected })
	rec := fx.post("/api/deny-batch", body, fx.phoneCookie())
	results := decodeBody(t, rec)["results"].([]any)
	if rec.Code != http.StatusOK || len(results) != 1 || results[0].(map[string]any)["ok"] == true {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
