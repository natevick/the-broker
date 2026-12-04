package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"
)

type fakePaneSource struct {
	mu       sync.Mutex
	machines []string
	panes    map[string][]PaneView
	errs     map[string]error
	calls    int
}

func newFakePaneSource(machines ...string) *fakePaneSource {
	return &fakePaneSource{machines: append([]string{""}, machines...), panes: map[string][]PaneView{}, errs: map[string]error{}}
}

func (f *fakePaneSource) Machines() []string { return f.machines }

func (f *fakePaneSource) List(_ context.Context, machine string) ([]PaneView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if err := f.errs[machine]; err != nil {
		return nil, err
	}
	return slices.Clone(f.panes[machine]), nil
}

func (f *fakePaneSource) set(machine string, panes ...PaneView) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range panes {
		panes[i].Machine = machine
	}
	f.panes[machine] = panes
}

func (f *fakePaneSource) fail(machine string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errs[machine] = err
}

func (f *fakePaneSource) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func pane(id, agent, state string) PaneView {
	return PaneView{Workspace: "ws", Pane: id, Agent: agent, State: state, Title: "t"}
}

type wakeLog struct {
	mu  sync.Mutex
	ids []string
}

func (w *wakeLog) add(_ context.Context, id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ids = append(w.ids, id)
}

func (w *wakeLog) got() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.ids)
}

func newTestPanes(t *testing.T, src *fakePaneSource) (*Panes, *wakeLog, *fakeClock) {
	t.Helper()
	clock := newFakeClock()
	wakes := &wakeLog{}
	return newPanes(src, clock.Now, slog.New(slog.NewTextHandler(&syncBuffer{}, nil)), wakes.add), wakes, clock
}

func TestPanesAreCachedBrieflyAndRefreshedAfterwards(t *testing.T) {
	src := newFakePaneSource()
	src.set("", pane("w1:p1", "claude", "idle"))
	p, _, clock := newTestPanes(t, src)
	for range 3 {
		if got := p.Get(t.Context()); len(got.Panes) != 1 {
			t.Fatalf("%+v", got)
		}
	}
	if src.callCount() != 1 {
		t.Fatalf("herdr listed %d times within the freshness window", src.callCount())
	}
	clock.Advance(panesFreshFor + time.Millisecond)
	p.Get(t.Context())
	if src.callCount() != 2 {
		t.Fatalf("stale cache served: %d", src.callCount())
	}
}

func TestPanesHasIsExactOnMachineAndPane(t *testing.T) {
	src := newFakePaneSource("agent")
	src.set("", pane("w1:p1", "claude", "idle"))
	src.set("agent", pane("w2:p2", "claude", "idle"))
	p, _, _ := newTestPanes(t, src)
	for _, tc := range []struct {
		machine, pane string
		want          bool
	}{{"", "w1:p1", true}, {"agent", "w2:p2", true}, {"agent", "w1:p1", false}, {"", "w2:p2", false}, {"evil", "w1:p1", false}, {"", "w1:p", false}} {
		if got := p.Has(t.Context(), tc.machine, tc.pane); got != tc.want {
			t.Errorf("Has(%q,%q)=%v", tc.machine, tc.pane, got)
		}
	}
}

func TestWaitingPushFiresOnceWhenAPaneBecomesBlockedAndNeverForTheFirstListing(t *testing.T) {
	src := newFakePaneSource()
	src.set("", pane("w1:p1", "claude", "working"), pane("w1:p2", "grok", "blocked"))
	p, wakes, clock := newTestPanes(t, src)
	step := func() {
		clock.Advance(panesFreshFor + time.Second)
		p.Get(t.Context())
	}
	p.Get(t.Context())
	step()
	if len(wakes.got()) != 0 {
		t.Fatalf("a pane that was already blocked on first sight notified: %v", wakes.got())
	}
	src.set("", pane("w1:p1", "claude", "blocked"), pane("w1:p2", "grok", "blocked"))
	step()
	waitFor(t, "a wake", func() bool { return len(wakes.got()) == 1 })
	step()
	step()
	src.set("", pane("w1:p1", "claude", "working"), pane("w1:p2", "grok", "blocked"))
	step()
	src.set("", pane("w1:p1", "claude", "blocked"), pane("w1:p2", "grok", "blocked"))
	step()
	waitFor(t, "a second wake", func() bool { return len(wakes.got()) == 2 })
	time.Sleep(20 * time.Millisecond)
	if got := wakes.got(); !slices.Equal(got, []string{"w1-p1", "w1-p1"}) {
		t.Fatalf("wakes %v", got)
	}
}

func TestWaitingPushIgnoresTheApprovalTUIAndHandlesNewPanes(t *testing.T) {
	src := newFakePaneSource()
	src.set("", pane("w1:p1", "claude", "idle"))
	p, wakes, clock := newTestPanes(t, src)
	p.Get(t.Context())
	clock.Advance(time.Minute)
	src.set("", pane("w1:p1", "claude", "idle"), pane("w2:p1", approvalTUIAgent, "blocked"), pane("w3:p1", "codex", "blocked"))
	p.Get(t.Context())
	waitFor(t, "the new blocked pane", func() bool { return len(wakes.got()) == 1 })
	time.Sleep(20 * time.Millisecond)
	if got := wakes.got(); !slices.Equal(got, []string{"w3-p1"}) {
		t.Fatalf("wakes %v: the approval TUI is not a session waiting for input", got)
	}
}

func TestAFailingMachineKeepsItsStateAndDoesNotReNotifyOnRecovery(t *testing.T) {
	src := newFakePaneSource("agent")
	src.set("agent", pane("w1:p1", "claude", "blocked"))
	p, wakes, clock := newTestPanes(t, src)
	p.Get(t.Context())
	clock.Advance(time.Minute)
	src.fail("agent", errors.New("herdr exited with status 255"))
	snap := p.Get(t.Context())
	if len(snap.Errors) != 1 || snap.Errors[0].Machine != "agent" || len(snap.Panes) != 0 {
		t.Fatalf("%+v", snap)
	}
	clock.Advance(time.Minute)
	src.fail("agent", nil)
	snap = p.Get(t.Context())
	if len(snap.Errors) != 0 || len(snap.Panes) != 1 {
		t.Fatalf("%+v", snap)
	}
	time.Sleep(20 * time.Millisecond)
	if len(wakes.got()) != 0 {
		t.Fatalf("recovery re-notified: %v", wakes.got())
	}
}

func TestWaitingIDIsOpaqueAndPushSafe(t *testing.T) {
	for in, want := range map[string]string{"w1:p1": "w1-p1", "w12:p3": "w12-p3", "a.b:c": "a-b-c", "plain": "plain"} {
		if got := waitingID(in); got != want || opaqueID(got) != want {
			t.Errorf("%q -> %q", in, got)
		}
	}
}

func TestWaitingNotificationReachesEveryDeviceWithOnlyTheOpaquePaneID(t *testing.T) {
	nf := newNotifyFixture(t)
	phone := nf.subscribe("credA", "nPHONE")
	src := newFakePaneSource("agent")
	src.set("agent", pane("w1:p1", "claude", "idle"))
	p := newPanes(src, nf.clock.Now, slog.New(slog.NewTextHandler(&syncBuffer{}, nil)), nf.notifier.NotifyWaiting)
	p.Get(t.Context())
	nf.clock.Advance(time.Minute)
	src.set("agent", PaneView{Workspace: "secret-workspace", Pane: "w1:p1", Agent: "claude", State: "blocked", Title: "rm -rf secret-title"})
	p.Get(t.Context())
	waitFor(t, "the waiting push", func() bool { return len(nf.sender.payloadsTo(phone)) == 1 })
	got := nf.sender.payloadsTo(phone)[0]
	if got != (PushPayload{Type: pushWaiting, ID: "w1-p1"}) {
		t.Fatalf("%+v", got)
	}
	for _, c := range nf.sender.sent() {
		assertNoContent(t, "waiting", c.payload, "secret", "agent", "claude", "rm -rf")
	}
}

func TestSessionsEndpointListsPanesAndMachineErrorsBehindTheUnlock(t *testing.T) {
	src := newFakePaneSource("agent")
	src.set("", pane("w1:p1", "claude", "blocked"))
	src.fail("agent", errors.New("herdr exited with status 255"))
	fx := newTermFixtureWith(t, src)
	fx.app.approvalSrc = []string{"agent"}
	if rec := fx.get("/api/sessions"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("locked: %d", rec.Code)
	}
	rec := fx.get("/api/sessions", fx.phoneCookie())
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	body := decodeBody(t, rec)
	panes := body["panes"].([]any)
	errs := body["errors"].([]any)
	if len(panes) != 1 || panes[0].(map[string]any)["pane"] != "w1:p1" || panes[0].(map[string]any)["state"] != "blocked" {
		t.Fatalf("%v", panes)
	}
	if len(errs) != 1 || errs[0].(map[string]any)["machine"] != "agent" {
		t.Fatalf("%v", errs)
	}
	if sources := body["approvalMachines"].([]any); len(sources) != 1 || sources[0] != "agent" {
		t.Fatalf("approvalMachines %v", sources)
	}
	if rec := fx.get("/api/sessions", fx.phoneCookie(), withHeader("Sec-Fetch-Site", "cross-site")); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site read: %d", rec.Code)
	}
}

func TestPendingViewCarriesTheCleanedHerdrPane(t *testing.T) {
	fx := newFixture(t)
	add := fullAdd(fx, 61)
	add["session"] = map[string]any{"id": "agent-main", "status": "verified", "herdrPane": "w1:p1\u001b[2J"}
	fx.addPending(add)
	bare := fullAdd(fx, 62)
	delete(bare, "session")
	fx.addPending(bare)
	snap := fx.broker.Snapshot()
	byID := map[int]string{}
	for _, p := range snap.Pending {
		if p.Session != nil {
			byID[p.ID] = p.Session.Pane
		}
	}
	if byID[61] != "w1:p1[2J" || byID[62] != "" {
		t.Fatalf("%v", byID)
	}
}

func TestPendingNameIsTheClaimedPanesWorkspaceLabelFromTheApprovalMachine(t *testing.T) {
	src := newFakePaneSource("agent", "mac-mini")
	src.set("", PaneView{Workspace: "local-ws", Pane: "w1:p1"})
	src.set("agent", PaneView{Workspace: "Widget\u001b[2J", Pane: "w1:p1"}, PaneView{Workspace: "Payment PCI", Pane: "w2:p1"})
	src.set("mac-mini", PaneView{Workspace: "home-lab", Pane: "w1:p1"}, PaneView{Workspace: "mini only", Pane: "w5:p1"})
	fx := newTermFixtureWith(t, src)
	fx.app.approvalSrc = []string{"agent"}
	fx.app.panes.Get(t.Context())
	claim := func(id int, session map[string]any) {
		add := plainAdd(fx.fixture, id, map[string]any{"session": session})
		fx.addPending(add)
	}
	claim(1, map[string]any{"id": "agent-main·4f2a91", "status": "verified", "herdrPane": "w1:p1"})
	claim(2, map[string]any{"id": "claude-7c1e02", "status": "mismatch", "herdrPane": "w9:p9"})
	claim(3, map[string]any{"status": "unverified", "claims": "agent-main"})
	claim(4, map[string]any{"id": "x", "status": "verified", "herdrPane": "w5:p1"})
	byID := map[float64]map[string]any{}
	for _, c := range snapshotOf(t, fx.fixture)["pending"].([]any) {
		card := c.(map[string]any)
		byID[card["id"].(float64)] = card["session"].(map[string]any)
	}
	if s := byID[1]; s["name"] != "Widget[2J" || s["nameSource"] != "pane" || s["status"] != "verified" || s["id"] != "agent-main·4f2a91" || s["pane"] != "w1:p1" {
		t.Fatalf("claimed pane on the approval machine: %v", s)
	}
	if s := byID[2]; s["name"] != "claude-7c1e02" || s["nameSource"] != "session" || s["status"] != "mismatch" {
		t.Fatalf("a pane that is not listed falls back to the session id: %v", s)
	}
	if s := byID[3]; s["name"] != "agent-main" || s["nameSource"] != "claims" {
		t.Fatalf("no id and no pane falls back to the claim: %v", s)
	}
	if s := byID[4]; s["name"] != "x" || s["nameSource"] != "session" {
		t.Fatalf("a pane that only exists on another machine is not used: %v", s)
	}
}

func TestAmbiguousClaimedPaneIsNotUsedAsAName(t *testing.T) {
	src := newFakePaneSource("agent", "mac-mini")
	src.set("agent", PaneView{Workspace: "Widget", Pane: "w1:p1"})
	src.set("mac-mini", PaneView{Workspace: "home-lab", Pane: "w1:p1"})
	fx := newTermFixtureWith(t, src)
	fx.app.approvalSrc = []string{"agent", "mac-mini"}
	fx.app.panes.Get(t.Context())
	fx.addPending(plainAdd(fx.fixture, 1, map[string]any{"session": map[string]any{"id": "agent-main", "status": "verified", "herdrPane": "w1:p1"}}))
	s := snapshotOf(t, fx.fixture)["pending"].([]any)[0].(map[string]any)["session"].(map[string]any)
	if s["name"] != "agent-main" || s["nameSource"] != "session" {
		t.Fatalf("%v", s)
	}
}

func TestAWorkspaceRenameOnAPaneRefreshPokesTheStateStream(t *testing.T) {
	src := newFakePaneSource("agent")
	src.set("agent", PaneView{Workspace: "Widget", Pane: "w1:p1"})
	fx := newTermFixtureWith(t, src)
	fx.app.approvalSrc = []string{"agent"}
	fx.fb.send(map[string]any{"type": "add", "requestId": 7, "action": "ls", "argv": []string{"ls"}, "session": map[string]any{"id": "s1", "status": "verified", "herdrPane": "w1:p1"}})
	waitFor(t, "pending", func() bool { _, ok := fx.broker.Pending(7); return ok })
	changes, cancel := fx.broker.Subscribe()
	defer cancel()
	fx.app.panes.Get(t.Context())
	select {
	case <-changes:
	case <-time.After(2 * time.Second):
		t.Fatal("the first pane listing did not poke the stream")
	}
	nameOf := func() string {
		return snapshotOf(t, fx.fixture)["pending"].([]any)[0].(map[string]any)["session"].(map[string]any)["name"].(string)
	}
	if nameOf() != "Widget" {
		t.Fatalf("name %q", nameOf())
	}
	fx.clock.Advance(10 * time.Second)
	src.set("agent", PaneView{Workspace: "Renamed by the agent", Pane: "w1:p1"})
	fx.app.panes.Get(t.Context())
	select {
	case <-changes:
	case <-time.After(2 * time.Second):
		t.Fatal("a renamed workspace did not poke the stream")
	}
	if nameOf() != "Renamed by the agent" {
		t.Fatalf("name %q", nameOf())
	}
	fx.clock.Advance(10 * time.Second)
	fx.app.panes.Get(t.Context())
	select {
	case <-changes:
		t.Fatal("an unchanged listing poked the stream")
	case <-time.After(150 * time.Millisecond):
	}
}
