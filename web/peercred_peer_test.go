package main

import (
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const peerHoldScript = `import socket, sys
s = socket.socket(socket.AF_UNIX)
s.connect(sys.argv[1])
sys.stdout.write("connected\n")
sys.stdout.flush()
sys.stdin.read()
`

func TestPeerCheckReportsASecondLocalUsersUID(t *testing.T) {
	peer := os.Getenv("BROKER_TEST_PEER_USER")
	if peer == "" {
		t.Skip("BROKER_TEST_PEER_USER names no second local user")
	}
	out, err := exec.Command("id", "-u", peer).Output()
	if err != nil {
		t.Fatal(err)
	}
	peerUID, err := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	ownUID := uint32(os.Getuid())
	if uint32(peerUID) == ownUID {
		t.Fatal("BROKER_TEST_PEER_USER must be a different user")
	}

	dir := shortTempDir(t)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "p.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	accepted := make(chan net.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		accepted <- c
	}()

	child := exec.Command("sudo", "-n", "-u", peer, "python3", "-c", peerHoldScript, path)
	child.Dir = "/"
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stdin.Close()
		child.Wait()
	}()
	ready := make([]byte, len("connected\n"))
	if _, err := io.ReadFull(stdout, ready); err != nil {
		t.Fatalf("the second user's client never connected: %v", err)
	}
	server := <-accepted
	if server == nil {
		t.Fatal("no connection was accepted")
	}
	defer server.Close()

	if err := checkPeer(server, uint32(peerUID)); err != nil {
		t.Fatalf("the second user's own uid refused: %v", err)
	}
	if err := checkPeer(server, ownUID); err == nil {
		t.Fatal("the server's uid must not accept a connection from the second user")
	}
	if err := checkPeer(server, 0); err == nil {
		t.Fatal("uid 0 must not accept a connection from the second user")
	}
}
