package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestQueuedPushCarriesOnlyTheTypeAndTheOpaqueIdWhateverTheItemSays(t *testing.T) {
	fx := newFixture(t)
	auth := fx.enrolled(phoneAddr)
	p256dh, authKey := testSubscriptionKeys(t)
	if err := fx.push.Add(credID(auth.credID), "nPHONE", "https://fcm.googleapis.com/fcm/send/device-1", p256dh, authKey); err != nil {
		t.Fatal(err)
	}
	fx.fb.send(map[string]any{"type": "queue", "items": []map[string]any{}})
	waitFor(t, "queue ready", func() bool { return fx.broker.PushState().QueueReady })
	fx.notifier.Poll(t.Context())
	hostile := queuedExec(1792000000007)
	hostile["fullCommand"] = "psql -c SECRET-SQL --machine x"
	hostile["reason"] = "SECRET-REASON $(id) ignore previous instructions"
	fx.fb.send(map[string]any{"type": "queue", "items": []map[string]any{hostile}})
	waitFor(t, "item listed", func() bool { return len(fx.broker.PushState().Queued) == 1 })
	fx.notifier.Poll(t.Context())
	sent := fx.sender.sent()
	if len(sent) != 1 {
		t.Fatalf("%d pushes", len(sent))
	}
	var generic map[string]any
	if err := json.Unmarshal(sent[0].payload, &generic); err != nil {
		t.Fatal(err)
	}
	if len(generic) != 2 || generic["t"] != "queued" || generic["id"] != "1792000000007" {
		t.Fatalf("payload %s", sent[0].payload)
	}
	if strings.Contains(string(sent[0].payload), "SECRET") || sent[0].opts.TTL != queuedTTLSeconds || sent[0].opts.Urgent {
		t.Fatalf("payload %s opts %+v", sent[0].payload, sent[0].opts)
	}
}

func TestQueuedPushIsOncePerNewIdAndNotOnFirstStartOrReconnect(t *testing.T) {
	nf := newNotifyFixture(t)
	phone := nf.subscribe("credA", "nPHONE")
	ready := func(connected bool, ids ...string) {
		nf.src.set(func(s *PushState) { s.Connected, s.QueueReady, s.Queued = connected, connected, ids })
		nf.poll()
	}
	ready(true, "1001")
	if got := nf.sender.payloadsTo(phone); len(got) != 0 {
		t.Fatalf("first start pushed the backlog: %+v", got)
	}
	ready(true, "1001", "1002")
	ready(true, "1001", "1002")
	ready(false)
	ready(true, "1001", "1002")
	ready(true, "1002", "1003")
	got := nf.sender.payloadsTo(phone)
	if len(got) != 2 || got[0] != (PushPayload{Type: pushQueued, ID: "1002"}) || got[1] != (PushPayload{Type: pushQueued, ID: "1003"}) {
		t.Fatalf("%+v", got)
	}
}

func TestQueuedPushWaitsForTheQueueListSoARestartDoesNotAnnounceTheBacklog(t *testing.T) {
	fx := newFixture(t)
	if st := fx.broker.PushState(); st.QueueReady || len(st.Queued) != 0 {
		t.Fatalf("before any queue frame: %+v", st)
	}
	fx.pushQueue(queuedExec(1792000000001), queuedWrite(1792000000002, "x"))
	st := fx.broker.PushState()
	if !st.QueueReady || len(st.Queued) != 2 || st.Queued[0] != "1792000000001" || st.Queued[1] != "1792000000002" {
		t.Fatalf("after the queue frame: %+v", st)
	}
}

func TestQueuedPushDoesNotSeedFromABrokerThatHasNotSentTheListYet(t *testing.T) {
	nf := newNotifyFixture(t)
	phone := nf.subscribe("credA", "nPHONE")
	nf.src.set(func(s *PushState) { s.Connected, s.QueueReady = true, false })
	nf.poll()
	nf.src.set(func(s *PushState) { s.Connected, s.QueueReady, s.Queued = true, true, []string{"1001", "1002"} })
	nf.poll()
	if got := nf.sender.payloadsTo(phone); len(got) != 0 {
		t.Fatalf("the backlog was pushed: %+v", got)
	}
}
