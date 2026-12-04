package main

import (
	"bufio"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// writeAuth drops a relay credential file where relayAuthFor expects it.
func writeAuth(t *testing.T, home, port, id, token string) {
	t.Helper()
	dir := filepath.Join(home, ".cmux", "relay")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(relayAuth{RelayID: id, RelayToken: token})
	if err := os.WriteFile(filepath.Join(dir, port+".auth"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// fakeRelay speaks just enough of the handshake to accept or reject a caller.
// alive=false reproduces the failure that actually bit us: the listener accepts
// the connection and then never sends a challenge, so the client blocks until
// its deadline rather than getting a refusal.
func fakeRelay(t *testing.T, relayID, token string, alive bool, reply string) (addr string, hits *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	hits = new(atomic.Int32)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			hits.Add(1)
			if !alive {
				continue // hold it open, say nothing — the dead-relay behaviour
			}
			go func(c net.Conn) {
				defer c.Close()
				nonce := "nonce-123"
				fmt.Fprintf(c, `{"protocol":"cmux-relay-auth","version":1,"relay_id":%q,"nonce":%q}`+"\n", relayID, nonce)
				br := bufio.NewReader(c)
				line, err := br.ReadString('\n')
				if err != nil {
					return
				}
				var got struct{ RelayID, Mac string }
				_ = json.Unmarshal([]byte(line), &got)
				key, _ := hex.DecodeString(token)
				mac := hmac.New(sha256.New, key)
				fmt.Fprintf(mac, "relay_id=%s\nnonce=%s\nversion=%d", relayID, nonce, 1)
				if got.Mac != hex.EncodeToString(mac.Sum(nil)) {
					fmt.Fprint(c, `{"ok":false}`+"\n")
					return
				}
				fmt.Fprint(c, `{"ok":true}`+"\n")
				if _, err := br.ReadString('\n'); err != nil { // the command line
					return
				}
				fmt.Fprint(c, reply+"\n")
			}(c)
		}
	}()
	return ln.Addr().String(), hits
}

func portOf(t *testing.T, addr string) string {
	t.Helper()
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The regression: a stale relay must not wedge the pane forever. cmux never
// corrects ~/.cmux/socket_addr when a relay dies, so the pointer keeps naming a
// listener that accepts and hangs.
func TestSendV1FallsBackPastDeadRelay(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CMUX_FOCUS_LOG", filepath.Join(home, "focus.log")) // never the real log
	t.Setenv("CMUX_SOCKET_PATH", "")
	goodRelay = ""

	token := hex.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	deadAddr, deadHits := fakeRelay(t, "dead", token, false, "")
	liveAddr, _ := fakeRelay(t, "live", token, true, "OK")

	writeAuth(t, home, portOf(t, deadAddr), "dead", token)
	time.Sleep(20 * time.Millisecond) // make the live slot strictly newer on disk
	writeAuth(t, home, portOf(t, liveAddr), "live", token)

	// The rotted pointer names the dead relay — exactly the post-crash state.
	if err := os.WriteFile(filepath.Join(home, ".cmux", "socket_addr"), []byte(deadAddr), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := sendV1("right_sidebar hide")
	if err != nil {
		t.Fatalf("expected fallback to the live relay, got error: %v", err)
	}
	if out != "OK" {
		t.Fatalf("reply = %q, want %q", out, "OK")
	}
	if deadHits.Load() == 0 {
		t.Fatal("dead relay was never tried; the test proves nothing")
	}
	if goodRelay != liveAddr {
		t.Fatalf("goodRelay = %q, want the live relay %q", goodRelay, liveAddr)
	}
}

// Once a relay is known good it should be tried first, not rediscovered.
func TestSendV1PrefersKnownGoodRelay(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CMUX_FOCUS_LOG", filepath.Join(home, "focus.log")) // never the real log
	t.Setenv("CMUX_SOCKET_PATH", "")

	token := hex.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	deadAddr, deadHits := fakeRelay(t, "dead", token, false, "")
	liveAddr, _ := fakeRelay(t, "live", token, true, "OK")
	writeAuth(t, home, portOf(t, deadAddr), "dead", token)
	writeAuth(t, home, portOf(t, liveAddr), "live", token)
	_ = os.WriteFile(filepath.Join(home, ".cmux", "socket_addr"), []byte(deadAddr), 0o600)

	goodRelay = liveAddr
	if _, err := sendV1("right_sidebar hide"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if deadHits.Load() != 0 {
		t.Fatalf("dead relay was dialled %d time(s) despite a known-good relay", deadHits.Load())
	}
}

// A known-good relay that has since died must be dropped, not preferred forever.
func TestSendV1ForgetsRelayThatDied(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CMUX_FOCUS_LOG", filepath.Join(home, "focus.log")) // never the real log
	t.Setenv("CMUX_SOCKET_PATH", "")

	token := hex.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	deadAddr, _ := fakeRelay(t, "dead", token, false, "")
	writeAuth(t, home, portOf(t, deadAddr), "dead", token)

	goodRelay = deadAddr
	if _, err := sendV1("right_sidebar hide"); err == nil {
		t.Fatal("expected an error when every candidate is dead")
	}
	if goodRelay != "" {
		t.Fatalf("goodRelay = %q, want it cleared after the relay stopped answering", goodRelay)
	}
}

func TestRelayCandidatesOrdersNewestFirstAndDedupes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CMUX_FOCUS_LOG", filepath.Join(home, "focus.log")) // never the real log
	t.Setenv("CMUX_SOCKET_PATH", "")
	goodRelay = ""

	writeAuth(t, home, "1111", "a", "aa")
	time.Sleep(20 * time.Millisecond)
	writeAuth(t, home, "2222", "b", "bb")
	// Pointer names the OLDER slot; it should still be offered, but the newer
	// slot must appear too rather than being masked by the stale pointer.
	_ = os.WriteFile(filepath.Join(home, ".cmux", "socket_addr"), []byte("127.0.0.1:1111"), 0o600)

	got := relayCandidates()
	if len(got) != 2 {
		t.Fatalf("candidates = %v, want both slots exactly once", got)
	}
	if got[0] != "127.0.0.1:1111" {
		t.Fatalf("candidates[0] = %q, want the pointer tried first", got[0])
	}
	if got[1] != "127.0.0.1:2222" {
		t.Fatalf("candidates[1] = %q, want the newest remaining slot", got[1])
	}
}

// The cmux CLI resolves its own socket from the same rotted pointer, so every
// invocation has to be pinned to a relay we have actually shaken hands with.
func TestCmuxCmdPinsVerifiedRelay(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CMUX_FOCUS_LOG", filepath.Join(home, "focus.log")) // never the real log
	t.Setenv("CMUX_SOCKET_PATH", "")

	token := hex.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	deadAddr, _ := fakeRelay(t, "dead", token, false, "")
	liveAddr, _ := fakeRelay(t, "live", token, true, "OK")
	writeAuth(t, home, portOf(t, deadAddr), "dead", token)
	time.Sleep(20 * time.Millisecond)
	writeAuth(t, home, portOf(t, liveAddr), "live", token)
	_ = os.WriteFile(filepath.Join(home, ".cmux", "socket_addr"), []byte(deadAddr), 0o600)

	goodRelay = ""
	var got string
	for _, kv := range cmuxCmd("ping").Env {
		if v, ok := strings.CutPrefix(kv, "CMUX_SOCKET_PATH="); ok {
			got = v
		}
	}
	if got != liveAddr {
		t.Fatalf("CMUX_SOCKET_PATH = %q, want the live relay %q (not the stale pointer %q)", got, liveAddr, deadAddr)
	}
}
