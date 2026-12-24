package main

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"testing"
	"time"
)

type movingHost struct {
	mu  sync.Mutex
	id  HostIdentity
	err error
}

func (m *movingHost) HostIdentity(ctx context.Context) (HostIdentity, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.id, m.err
}

func (m *movingHost) set(id HostIdentity, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.id, m.err = id, err
}

func addrs(ss ...string) []netip.Addr {
	var out []netip.Addr
	for _, s := range ss {
		out = append(out, netip.MustParseAddr(s))
	}
	return out
}

func refreshGate(t *testing.T) (*Gate, *fakeWho, *movingHost) {
	t.Helper()
	who := newFakeWho()
	host := &movingHost{id: HostIdentity{StableID: "nHOST", Addrs: addrs("100.64.0.2")}}
	g := gateFor(t, who, &syncBuffer{})
	g.SetHostSource(host)
	return g, who, host
}

func admitted(g *Gate, remote string) bool {
	_, err := g.Admit(context.Background(), remote)
	return err == nil
}

func TestGateDeniesAHostIdentityThatChangesAfterStartup(t *testing.T) {
	g, who, host := refreshGate(t)
	who.set("100.64.0.54:1", Identity{StableID: "nNEWHOST", LoginName: testOwner, Addrs: addrs("100.64.0.54")})
	if !admitted(g, "100.64.0.54:1") {
		t.Fatal("a node nobody has flagged is admitted at first")
	}
	host.set(HostIdentity{StableID: "nNEWHOST", Addrs: addrs("100.64.0.54")}, nil)
	if err := g.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if admitted(g, "100.64.0.54:1") {
		t.Fatal("the host's new identity was not denied after a refresh")
	}
}

func TestGateRefreshesOnAnUnknownOwnerNodeBeforeAdmittingIt(t *testing.T) {
	g, who, host := refreshGate(t)
	host.set(HostIdentity{StableID: "nLATE", Addrs: addrs("100.64.0.60")}, nil)
	who.set("100.64.0.60:1", Identity{StableID: "nLATE", LoginName: testOwner, Addrs: addrs("100.64.0.60")})
	if admitted(g, "100.64.0.60:1") {
		t.Fatal("a never-seen node that the system tailscaled calls the host was admitted")
	}
	who.set("100.64.0.61:1", Identity{StableID: "nPHONE2", LoginName: testOwner, Addrs: addrs("100.64.0.61")})
	if !admitted(g, "100.64.0.61:1") {
		t.Fatal("an ordinary new device was refused")
	}
}

func TestGateNeverForgetsOldHostIdentifiers(t *testing.T) {
	g, who, host := refreshGate(t)
	host.set(HostIdentity{StableID: "nHOST2", Addrs: addrs("100.64.0.70")}, nil)
	if err := g.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	who.set("100.64.0.2:1", Identity{StableID: "nSOMEONE", LoginName: testOwner})
	who.set("100.64.0.71:1", Identity{StableID: "nHOST", LoginName: testOwner, Addrs: addrs("100.64.0.71")})
	who.set("100.64.0.70:1", Identity{StableID: "nSOMEONE2", LoginName: testOwner})
	for _, remote := range []string{"100.64.0.2:1", "100.64.0.71:1", "100.64.0.70:1"} {
		if admitted(g, remote) {
			t.Fatalf("%s was admitted after the host identity moved on", remote)
		}
	}
}

func TestGateRefusesEverythingWhileRefreshFailsAndRecovers(t *testing.T) {
	g, _, host := refreshGate(t)
	if !admitted(g, phoneAddr) {
		t.Fatal("baseline admit")
	}
	host.set(HostIdentity{}, errors.New("tailscaled gone"))
	if err := g.Refresh(context.Background()); err == nil {
		t.Fatal("refresh should report the failure")
	}
	if admitted(g, phoneAddr) || admitted(g, tabletAddr) {
		t.Fatal("requests were served while the host identity could not be refreshed")
	}
	host.set(HostIdentity{StableID: "nHOST", Addrs: addrs("100.64.0.2")}, nil)
	if err := g.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !admitted(g, phoneAddr) {
		t.Fatal("service did not resume after a successful refresh")
	}
	host.set(HostIdentity{}, nil)
	if g.Refresh(context.Background()) == nil || admitted(g, phoneAddr) {
		t.Fatal("an empty host identity must count as a failed refresh")
	}
}

func TestGateRefreshFailureOnAnUnknownNodeRefusesIt(t *testing.T) {
	g, who, host := refreshGate(t)
	who.set("100.64.0.80:1", Identity{StableID: "nNEW", LoginName: testOwner, Addrs: addrs("100.64.0.80")})
	host.set(HostIdentity{}, errors.New("boom"))
	if admitted(g, "100.64.0.80:1") {
		t.Fatal("an unknown node was admitted though the host identity could not be refreshed")
	}
}

func TestGateRunRefreshesPeriodically(t *testing.T) {
	g, who, host := refreshGate(t)
	who.set("100.64.0.54:1", Identity{StableID: "nNEWHOST", LoginName: testOwner, Addrs: addrs("100.64.0.54")})
	if !admitted(g, "100.64.0.54:1") {
		t.Fatal("baseline admit")
	}
	host.set(HostIdentity{StableID: "nNEWHOST", Addrs: addrs("100.64.0.54")}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go g.Run(ctx, 10*time.Millisecond)
	waitFor(t, "periodic refresh to deny the new host", func() bool { return !admitted(g, "100.64.0.54:1") })
}

func TestHostRefreshIntervalIsSixtySeconds(t *testing.T) {
	if hostRefreshInterval != 60*time.Second {
		t.Fatal(hostRefreshInterval)
	}
}

type hangingHost struct {
	release chan struct{}
	calls   chan struct{}
}

func (h *hangingHost) HostIdentity(ctx context.Context) (HostIdentity, error) {
	select {
	case h.calls <- struct{}{}:
	default:
	}
	<-h.release
	return HostIdentity{StableID: "nHOST", Addrs: addrs("100.64.0.2")}, nil
}

func hungGate(t *testing.T) (*Gate, *fakeWho, *hangingHost) {
	t.Helper()
	who := newFakeWho()
	hh := &hangingHost{release: make(chan struct{}), calls: make(chan struct{}, 8)}
	t.Cleanup(func() { close(hh.release) })
	g := gateFor(t, who, &syncBuffer{})
	g.SetHostSource(hh)
	g.refreshWait = 50 * time.Millisecond
	return g, who, hh
}

func TestHungHostRefreshTimesOutAndRefusesRequests(t *testing.T) {
	g, who, _ := hungGate(t)
	who.set("100.64.0.90:1", Identity{StableID: "nNEWDEV", LoginName: testOwner, Addrs: addrs("100.64.0.90")})
	start := time.Now()
	err := g.Refresh(context.Background())
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("refresh err %v after %v", err, time.Since(start))
	}
	if admitted(g, phoneAddr) {
		t.Fatal("requests are served while the host identity refresh is hung")
	}
}

func TestAdmitNeverBlocksPastItsRequestContextOnAHungRefresh(t *testing.T) {
	g, who, hh := hungGate(t)
	g.refreshWait = time.Hour
	who.set("100.64.0.90:1", Identity{StableID: "nNEWDEV", LoginName: testOwner, Addrs: addrs("100.64.0.90")})
	who.set("100.64.0.91:1", Identity{StableID: "nNEWDEV2", LoginName: testOwner, Addrs: addrs("100.64.0.91")})
	first, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := g.Admit(first, "100.64.0.90:1"); err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("first admit err %v after %v", err, time.Since(start))
	}
	<-hh.calls
	second, cancel2 := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel2()
	start = time.Now()
	if _, err := g.Admit(second, "100.64.0.91:1"); err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("second admit queued behind the hung refresh: err %v after %v", err, time.Since(start))
	}
}

func TestAbandonedRequestDoesNotPoisonTheGate(t *testing.T) {
	g, who, _ := hungGate(t)
	g.refreshWait = time.Hour
	who.set("100.64.0.90:1", Identity{StableID: "nNEWDEV", LoginName: testOwner, Addrs: addrs("100.64.0.90")})
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if _, err := g.Admit(ctx, "100.64.0.90:1"); err == nil {
		t.Fatal("expected failure")
	}
	if !g.isHealthy() {
		t.Fatal("a client giving up marked the whole gate unhealthy")
	}
}

func TestGateNeverReadsASuccessfulRefreshAsATimeout(t *testing.T) {
	g, _, _ := refreshGate(t)
	for i := range 20000 {
		if err := g.Refresh(context.Background()); err != nil {
			t.Fatalf("refresh %d succeeded and was reported as: %v", i, err)
		}
	}
}
