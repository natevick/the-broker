package main

import (
	"bufio"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeBroker struct {
	path  string
	ln    net.Listener
	conns chan net.Conn
}

func startBroker(t *testing.T, path string) *fakeBroker {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	b := &fakeBroker{path: path, ln: ln, conns: make(chan net.Conn, 4)}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			b.conns <- c
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return b
}

func (b *fakeBroker) accept(t *testing.T) net.Conn {
	t.Helper()
	select {
	case c := <-b.conns:
		t.Cleanup(func() { c.Close() })
		return c
	case <-time.After(2 * time.Second):
		t.Fatal("client never connected")
		return nil
	}
}

func (b *fakeBroker) stop() {
	b.ln.Close()
	os.Remove(b.path)
}

func shortSock(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "nb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "a.sock")
}

func fastRedial(t *testing.T) {
	t.Helper()
	prev := redialDelays
	redialDelays = []time.Duration{time.Millisecond, 2 * time.Millisecond}
	t.Cleanup(func() { redialDelays = prev; reader = nil })
}

func TestRedialBackoffIsOneTwoFiveTenThenHolds(t *testing.T) {
	want := []time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second, 10 * time.Second, 10 * time.Second}
	for i, d := range want {
		if got := redialDelay(i); got != d {
			t.Fatalf("attempt %d: %v want %v", i, got, d)
		}
	}
}

func TestBrokerRestartKeepsModelShowsOfflineThenReconnectsAndReplays(t *testing.T) {
	fastRedial(t)
	sock := shortSock(t)
	broker := startBroker(t, sock)
	m := quietModel(t)
	m.sock = sock

	m = step(m, dial(sock)())
	server := broker.accept(t)
	fmt := bufio.NewReader(server)
	for _, want := range []string{"grant.subscribe", "activity.subscribe", "mode.subscribe"} {
		line, _ := fmt.ReadString('\n')
		if !strings.Contains(line, want) {
			t.Fatalf("subscribe line %q, want %s", line, want)
		}
	}
	server.Write([]byte(`{"type":"add","requestId":11,"action":"psql","context":"a/b"}` + "\n"))
	m = step(m, readNextFrom(m.conn)())
	if len(m.reqs) != 1 || m.selID != 11 {
		t.Fatalf("reqs %v", m.reqs)
	}

	server.Close()
	broker.stop()
	next, cmd := m.Update(readNextFrom(m.conn)())
	m = next.(model)
	retry := cmd()
	if _, ok := retry.(retryMsg); !ok || m.quitting {
		t.Fatalf("the pane did not schedule a redial (got %T) or quit", retry)
	}
	if m.conn != nil || m.offlineSince.IsZero() || len(m.reqs) != 1 {
		t.Fatalf("offline state not kept: conn %v since %v reqs %d", m.conn, m.offlineSince, len(m.reqs))
	}
	view := m.View()
	if !strings.Contains(view, "offline") || !strings.Contains(view, "stale") || !strings.Contains(view, "psql") {
		t.Fatalf("offline view:\n%s", view)
	}
	pinClock(t, m.offlineSince.Add(12*time.Second))
	if !strings.Contains(m.View(), "offline 12s") {
		t.Fatalf("offline seconds missing:\n%s", m.View())
	}
	m, _ = press(m, "a")
	if len(m.reqs) != 1 || m.flash != offlineNote {
		t.Fatalf("a decided against a dead socket: reqs %d flash %q", len(m.reqs), m.flash)
	}
	m, _ = press(m, "q")
	if !m.confirmQuit {
		t.Fatal("q must still ask while offline")
	}
	m, _ = press(m, "esc")

	next, cmd = m.Update(retry)
	m = next.(model)
	next, cmd = m.Update(cmd())
	m = next.(model)
	if m.conn != nil || m.redials != 2 {
		t.Fatalf("a failed redial connected or did not count: conn %v redials %d", m.conn, m.redials)
	}

	broker = startBroker(t, sock)
	next, cmd = m.Update(cmd())
	m = next.(model)
	next, cmd = m.Update(cmd())
	m = next.(model)
	server = broker.accept(t)
	if m.conn == nil || !m.offlineSince.IsZero() || m.redials != 0 {
		t.Fatalf("did not reconnect: conn %v since %v redials %d", m.conn, m.offlineSince, m.redials)
	}
	if len(m.reqs) != 0 || m.selID != 0 {
		t.Fatalf("stale queue survived the reconnect: %v", m.reqs)
	}
	fmt = bufio.NewReader(server)
	for _, want := range []string{"grant.subscribe", "activity.subscribe", "mode.subscribe"} {
		line, _ := fmt.ReadString('\n')
		if !strings.Contains(line, want) {
			t.Fatalf("resubscribe line %q, want %s", line, want)
		}
	}
	server.Write([]byte(`{"type":"add","requestId":22,"action":"ls","context":"a/b"}` + "\n"))
	m = step(m, cmd())
	if len(m.reqs) != 1 || m.selID != 22 || !m.guarded() {
		t.Fatalf("replay not selected under guard: reqs %v sel %d", m.reqs, m.selID)
	}
	if !strings.Contains(m.View(), " live") {
		t.Fatalf("not live:\n%s", m.View())
	}
}

func TestStartingWithoutABrokerWaitsAndRetries(t *testing.T) {
	fastRedial(t)
	sock := shortSock(t)
	m := quietModel(t)
	m.sock = sock

	next, cmd := m.Update(dial(sock)())
	m = next.(model)
	if m.quitting || m.offlineSince.IsZero() {
		t.Fatal("no broker at startup must wait, not exit")
	}
	broker := startBroker(t, sock)
	next, cmd = m.Update(cmd())
	m = next.(model)
	m = step(m, cmd())
	broker.accept(t)
	if m.conn == nil || !strings.Contains(m.View(), " live") {
		t.Fatalf("never connected once the broker came up:\n%s", m.View())
	}
}

func TestOverlayExitsWhenTheBrokerDrops(t *testing.T) {
	m, _ := overlayClient(t)
	if _, cmd := m.Update(errMsg{}); !quits(cmd) {
		t.Fatal("the popup must close, the main window owns the redial")
	}
}
