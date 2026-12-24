package daemon

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"broker/internal/platform"
)

type fakeSystem struct {
	platform.System
	peer    platform.Peer
	err     error
	arrival platform.Arrival
}

func (f fakeSystem) Arrive() (platform.Arrival, error) { return f.arrival, nil }

func (f fakeSystem) PeerCred(net.Conn) (platform.Peer, error) { return f.peer, f.err }

func serveOverUnix(t *testing.T, sys platform.System, handler http.HandlerFunc) *http.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "d")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler, ConnContext: connContext(sys)}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}}
}

func TestRequestsCarryThePeerReadAtAccept(t *testing.T) {
	var got Caller
	var found bool
	client := serveOverUnix(t, platform.Current(), func(w http.ResponseWriter, r *http.Request) {
		got, found = CallerFrom(r.Context())
		io.WriteString(w, "ok")
	})
	resp, err := client.Get("http://unix/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !found || got.Err != nil {
		t.Fatalf("found %v err %v", found, got.Err)
	}
	if got.Peer.PID != os.Getpid() || got.Peer.UID != uint32(os.Getuid()) {
		t.Errorf("got %+v, want pid %d uid %d", got.Peer, os.Getpid(), os.Getuid())
	}
}

func TestAPeerReadFailureIsCarriedNotFatal(t *testing.T) {
	boom := errors.New("boom")
	var got Caller
	client := serveOverUnix(t, fakeSystem{err: boom}, func(w http.ResponseWriter, r *http.Request) {
		got, _ = CallerFrom(r.Context())
		io.WriteString(w, "ok")
	})
	resp, err := client.Get("http://unix/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !errors.Is(got.Err, boom) || got.Peer.PID != 0 {
		t.Errorf("got %+v", got)
	}
}

func TestCallerFromWithoutAConnectionContext(t *testing.T) {
	if _, ok := CallerFrom(context.Background()); ok {
		t.Error("a bare context has no caller")
	}
}
