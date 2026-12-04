package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

type fakeNode struct {
	*fakeWho
	mu      sync.Mutex
	domain  string
	listens int
	ln      net.Listener
}

func (n *fakeNode) Domain(ctx context.Context) (string, error) { return n.domain, nil }
func (n *fakeNode) SelfAddrs() []netip.Addr                    { return []netip.Addr{netip.MustParseAddr("100.64.0.9")} }
func (n *fakeNode) Close() error                               { return nil }
func (n *fakeNode) ListenTLS() (net.Listener, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.listens++
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	n.ln = ln
	return ln, err
}

func (n *fakeNode) addr() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ln == nil {
		return ""
	}
	return n.ln.Addr().String()
}

type fakeHost struct {
	id  HostIdentity
	err error
}

func (h fakeHost) HostIdentity(ctx context.Context) (HostIdentity, error) { return h.id, h.err }

var goodHost = fakeHost{id: HostIdentity{StableID: "nHOST", Addrs: []netip.Addr{netip.MustParseAddr("100.64.0.2")}}}

func serveConfig(t *testing.T, approve string) Config {
	t.Helper()
	return Config{Owner: testOwner, Hostname: "broker", StateDir: filepath.Join(shortTempDir(t), "state"), ApproveSocket: approve}
}

func discardLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestServeListensOnlyThroughTheNodeAndWiresTheStack(t *testing.T) {
	fb := newFakeBroker(t)
	cfg := serveConfig(t, fb.path)
	who := newFakeWho()
	who.set("127.0.0.1:1", Identity{StableID: "nLOOP", LoginName: testOwner, Addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1")}})
	node := &fakeNode{fakeWho: who, domain: testFQDN}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, cfg, node, goodHost, discardLog()) }()
	waitFor(t, "listener", func() bool { return node.addr() != "" })
	waitFor(t, "broker connection", func() bool { return len(fb.frames()) >= 3 })

	resp, err := http.Get("http://" + node.addr() + "/api/auth/status")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatalf("status %d headers %v", resp.StatusCode, resp.Header)
	}
	if node.listens != 1 {
		t.Fatalf("ListenTLS called %d times", node.listens)
	}
	info, err := os.Stat(cfg.adminSocket())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("admin socket %v %v", info, err)
	}
	dirInfo, _ := os.Stat(cfg.StateDir)
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("state dir mode %o", dirInfo.Mode().Perm())
	}
	if _, err := os.Stat(cfg.vapidPath()); err != nil {
		t.Fatalf("push is not on by default when no subject is configured: %v", err)
	}
	if info, err := os.Stat(cfg.terminalAuditPath()); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("terminal audit file %v %v", info, err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not stop")
	}
}

func TestServeRejectsTheHostBoxOverTheRealStack(t *testing.T) {
	fb := newFakeBroker(t)
	cfg := serveConfig(t, fb.path)
	who := newFakeWho()
	who.set("127.0.0.1:1", Identity{StableID: "nHOST", LoginName: testOwner})
	node := &fakeNode{fakeWho: who, domain: testFQDN}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go serve(ctx, cfg, node, goodHost, discardLog())
	waitFor(t, "listener", func() bool { return node.addr() != "" })
	resp, err := http.Get("http://" + node.addr() + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("host box admitted: %d", resp.StatusCode)
	}
}

func TestServeFailsClosedWithoutTheHostIdentity(t *testing.T) {
	fb := newFakeBroker(t)
	for name, host := range map[string]fakeHost{
		"system tailscaled unreachable": {err: errors.New("dial unix /var/run/tailscale/tailscaled.sock: connect: no such file")},
		"empty identity":                {},
		"no addresses":                  {id: HostIdentity{StableID: "nHOST"}},
	} {
		node := &fakeNode{fakeWho: newFakeWho(), domain: testFQDN}
		err := serve(context.Background(), serveConfig(t, fb.path), node, host, discardLog())
		if err == nil || node.listens != 0 {
			t.Fatalf("%s: err %v listens %d", name, err, node.listens)
		}
	}
}

func TestServeRefusesToStartWithoutAnOwner(t *testing.T) {
	cfg := serveConfig(t, "/nonexistent")
	cfg.Owner = ""
	node := &fakeNode{fakeWho: newFakeWho(), domain: testFQDN}
	if err := serve(context.Background(), cfg, node, goodHost, discardLog()); err == nil || node.listens != 0 {
		t.Fatalf("err %v listens %d", err, node.listens)
	}
}

func TestLoadConfigDefaultsAndRequirements(t *testing.T) {
	env := map[string]string{}
	get := func(k string) string { return env[k] }
	c, err := loadConfig(get, "/home/nate")
	if err != nil {
		t.Fatal(err)
	}
	if c.Hostname != "broker" || c.StateDir != "/home/nate/.local/state/broker-web" || c.ApproveSocket != "/run/the-broker/approve.sock" || c.Owner != "" || len(c.RefuseNodes) != 0 {
		t.Fatalf("defaults %+v", c)
	}
	if c.requireOwner() == nil {
		t.Fatal("the owner is required to serve")
	}
	env["BROKER_WEB_OWNER"] = " nate@example.com "
	env["BROKER_WEB_HOSTNAME"] = "approvals"
	env["BROKER_WEB_STATE"] = "/var/lib/bw"
	env["BROKER_APPROVE_SOCKET"] = "/tmp/a.sock"
	env["BROKER_WEB_REFUSE_NODES"] = "nAAA, nBBB ,,nCCC"
	c, err = loadConfig(get, "/home/nate")
	if err != nil || c.requireOwner() != nil {
		t.Fatalf("%+v %v", c, err)
	}
	if c.Owner != "nate@example.com" || c.Hostname != "approvals" || c.StateDir != "/var/lib/bw" || c.ApproveSocket != "/tmp/a.sock" ||
		!reflect.DeepEqual(c.RefuseNodes, []string{"nAAA", "nBBB", "nCCC"}) {
		t.Fatalf("%+v", c)
	}
	if c.adminSocket() != "/var/lib/bw/admin.sock" || c.credentialsPath() != "/var/lib/bw/credentials.json" {
		t.Fatalf("paths %s %s", c.adminSocket(), c.credentialsPath())
	}
	if _, err := loadConfig(func(string) string { return "" }, ""); err == nil {
		t.Fatal("no home and no state dir must fail")
	}
}

func TestEnsureStateDirCreatesAndTightens(t *testing.T) {
	dir := filepath.Join(shortTempDir(t), "a", "state")
	if err := ensureStateDir(dir); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(dir); info.Mode().Perm() != 0o700 {
		t.Fatalf("mode %o", info.Mode().Perm())
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ensureStateDir(dir); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(dir); info.Mode().Perm() != 0o700 {
		t.Fatalf("loose directory was not tightened: %o", info.Mode().Perm())
	}
}
