package platform

import (
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

const dialAndWaitScript = `import os, socket, sys
print(os.getpid(), flush=True)
s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
s.connect(sys.argv[1])
s.recv(8)
`

func TestPeerCredReportsTheConnectingProcessNotTheListeningOne(t *testing.T) {
	ln, path := listen(t)
	if err := ln.(*net.UnixListener).SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	child := exec.Command("python3", "-I", "-c", dialAndWaitScript, path)
	child.Stdout = &out
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	t.Cleanup(func() {
		if !waited {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})
	server, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	peer, peerErr := Current().PeerCred(server)
	if _, err := server.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	server.Close()
	waited = true
	if err := child.Wait(); err != nil {
		t.Fatalf("child: %v", err)
	}
	childPid, err := strconv.Atoi(strings.TrimSpace(out.String()))
	if err != nil {
		t.Fatalf("child printed %q", out.String())
	}
	if peerErr != nil || peer.PID != childPid || peer.PID == os.Getpid() || peer.UID != uint32(os.Getuid()) {
		t.Errorf("SO_PEERCRED returns the connecting process pid: child %d, got %+v %v", childPid, peer, peerErr)
	}
}

func TestPeerCredOfADestroyedSocketFails(t *testing.T) {
	server, _ := connectedPair(t)
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	peer, err := Current().PeerCred(server)
	if err == nil || peer.PID != 0 {
		t.Errorf("a destroyed socket is unverified: got %+v %v", peer, err)
	}
}
