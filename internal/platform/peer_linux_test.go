package platform

import (
	"os"
	"testing"
)

func TestPeerCredAfterTheClientClosesStillReportsTheConnectTimeCredentials(t *testing.T) {
	server, client := connectedPair(t)
	client.Close()
	peer, err := Current().PeerCred(server)
	if err != nil {
		t.Fatal(err)
	}
	if peer.PID != os.Getpid() || peer.UID != uint32(os.Getuid()) {
		t.Errorf("got %+v", peer)
	}
}
