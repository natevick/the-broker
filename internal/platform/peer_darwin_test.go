package platform

import (
	"errors"
	"syscall"
	"testing"
)

func TestPeerCredAfterTheClientClosesFailsWithNotConnected(t *testing.T) {
	server, client := connectedPair(t)
	if _, err := Current().PeerCred(server); err != nil {
		t.Fatal(err)
	}
	client.Close()
	if _, err := Current().PeerCred(server); !errors.Is(err, syscall.ENOTCONN) {
		t.Fatalf("got %v, want ENOTCONN", err)
	}
}
