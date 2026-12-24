package platform

import (
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const helperEnv = "PLATFORM_TEST_BLOCK"

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "1" {
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func listen(t *testing.T) (net.Listener, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "p")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln, path
}

func connectedPair(t *testing.T) (server, client net.Conn) {
	t.Helper()
	ln, path := listen(t)
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			close(accepted)
			return
		}
		accepted <- c
	}()
	client, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	server = <-accepted
	if server == nil {
		t.Fatal("accept failed")
	}
	t.Cleanup(func() { server.Close() })
	return server, client
}

func TestPeerCredOfAConnectedClient(t *testing.T) {
	server, _ := connectedPair(t)
	peer, err := Current().PeerCred(server)
	if err != nil {
		t.Fatal(err)
	}
	if peer.PID != os.Getpid() || peer.UID != uint32(os.Getuid()) || peer.GID != uint32(os.Getegid()) {
		t.Errorf("got %+v, want pid %d uid %d gid %d", peer, os.Getpid(), os.Getuid(), os.Getegid())
	}
}

func TestPeerCredRefusesANonUnixConnection(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if _, err := Current().PeerCred(a); !errors.Is(err, ErrNotUnix) {
		t.Errorf("got %v", err)
	}
}

func TestBootIDIsStableAndNormalized(t *testing.T) {
	first, err := Current().BootID()
	if err != nil {
		t.Fatal(err)
	}
	second, err := Current().BootID()
	if err != nil || first != second {
		t.Fatalf("boot id changed between calls: %q %q %v", first, second, err)
	}
	if again, ok := NormalizeBootID(first); !ok || again != first {
		t.Errorf("%q is not a lowercase uuid", first)
	}
}

func TestSnapshotOfThisProcess(t *testing.T) {
	arrival, err := Current().Arrive()
	if err != nil {
		t.Fatal(err)
	}
	snap, err := Current().Snapshot(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if snap.PID != os.Getpid() || snap.PPID != os.Getppid() {
		t.Errorf("pid %d ppid %d, want %d %d", snap.PID, snap.PPID, os.Getpid(), os.Getppid())
	}
	if !arrival.Covers(snap.StartTime) {
		t.Errorf("a running process started before an arrival taken now: start %d", snap.StartTime)
	}
	again, err := Current().Snapshot(os.Getpid())
	if err != nil || again.StartTime != snap.StartTime {
		t.Errorf("start time is not stable: %v %v", again, err)
	}
	exe, _ := os.Executable()
	exe, _ = filepath.EvalSymlinks(exe)
	if snap.Exe != exe {
		t.Errorf("exe %q, want %q", snap.Exe, exe)
	}
	if snap.Comm == "" || snap.Argv0() == "" {
		t.Errorf("comm %q argv0 %q", snap.Comm, snap.Argv0())
	}
}

func TestSnapshotOfAnotherProcess(t *testing.T) {
	args := []string{"hello world", "--session-id", "x"}
	child := exec.Command(os.Args[0], args...)
	child.Env = append(os.Environ(), helperEnv+"=1")
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stdin.Close()
		_ = child.Wait()
	})
	snap, err := Current().Snapshot(child.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if snap.PPID != os.Getpid() {
		t.Errorf("ppid %d, want %d", snap.PPID, os.Getpid())
	}
	want := child.Args
	if !snap.ArgvExact {
		want = ParsePSArgs(strings.Join(child.Args, " ") + "\n")
	}
	if !reflect.DeepEqual(snap.Argv, want) {
		t.Errorf("argv %q, want %q", snap.Argv, want)
	}
}

func TestSnapshotOfAMissingProcess(t *testing.T) {
	if _, err := Current().Snapshot(1 << 30); !errors.Is(err, ErrNoProcess) {
		t.Errorf("got %v", err)
	}
	if _, err := Current().Snapshot(0); !errors.Is(err, ErrNoProcess) {
		t.Errorf("pid 0: got %v", err)
	}
}

func TestLookupUID(t *testing.T) {
	self, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	uid, ok := Current().LookupUID(self.Username)
	if !ok || uid != uint64(os.Getuid()) {
		t.Errorf("%s: got %d %v, want %d", self.Username, uid, ok, os.Getuid())
	}
	if _, ok := Current().LookupUID("no-such-user-for-the-broker-test"); ok {
		t.Error("an unknown user was found")
	}
	if _, ok := Current().LookupUID("../etc"); ok {
		t.Error("a path was accepted as a name")
	}
}
