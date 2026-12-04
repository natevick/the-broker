package main

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type fakeDataServer struct {
	t       *testing.T
	sock    string
	mu      sync.Mutex
	resumes []resumeSeen
	script  []func(ctx context.Context, c *websocket.Conn, hello []byte)
	next    int
}

type resumeSeen struct {
	token    [16]byte
	received uint64
}

func welcome(token byte, keepMs uint32, nonce uint64) []byte {
	w := make([]byte, welcomeSize)
	w[0] = msgWelcome
	for i := 1; i < 17; i++ {
		w[i] = token
	}
	binary.LittleEndian.PutUint32(w[20:24], keepMs)
	binary.LittleEndian.PutUint64(w[24:32], nonce)
	return w
}

func startFakeData(t *testing.T, script ...func(ctx context.Context, c *websocket.Conn, hello []byte)) *fakeDataServer {
	t.Helper()
	dir, err := mkShortDir(t)
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeDataServer{t: t, sock: filepath.Join(dir, "d.sock"), script: script}
	l, err := net.Listen("unix", s.sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/data", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{dataProto}})
		if err != nil {
			return
		}
		_, hello, err := c.Read(r.Context())
		if err != nil {
			return
		}
		s.mu.Lock()
		if hello[0] == msgResume {
			var seen resumeSeen
			copy(seen.token[:], hello[1:17])
			seen.received = binary.LittleEndian.Uint64(hello[17:25])
			s.resumes = append(s.resumes, seen)
		}
		step := s.script[min(s.next, len(s.script)-1)]
		s.next++
		s.mu.Unlock()
		step(r.Context(), c, hello)
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return s
}

func readAll(t *testing.T, d *dataStream) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var got []byte
	for {
		chunk, err := d.Next(ctx)
		if err != nil {
			return string(got), err
		}
		got = append(got, chunk...)
	}
}

func connectFake(t *testing.T, s *fakeDataServer) *dataStream {
	t.Helper()
	d := &dataStream{sock: s.sock}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.handshake(ctx, append([]byte{msgHello}, make([]byte, 16)...)); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDataStreamResumesWithTheExactByteCountAndLatestToken(t *testing.T) {
	s := startFakeData(t,
		func(ctx context.Context, c *websocket.Conn, _ []byte) {
			c.Write(ctx, websocket.MessageBinary, welcome(1, 5000, 77))
			c.Write(ctx, websocket.MessageBinary, []byte("AAAA"))
			c.Write(ctx, websocket.MessageBinary, []byte("BBBB"))
			time.Sleep(50 * time.Millisecond)
			c.CloseNow()
		},
		func(ctx context.Context, c *websocket.Conn, _ []byte) {
			c.Write(ctx, websocket.MessageBinary, welcome(2, 5000, 77))
			c.Write(ctx, websocket.MessageBinary, []byte("CCCC"))
			time.Sleep(50 * time.Millisecond)
			c.CloseNow()
		},
		func(ctx context.Context, c *websocket.Conn, _ []byte) {
			c.Write(ctx, websocket.MessageBinary, welcome(3, 5000, 77))
			c.Write(ctx, websocket.MessageBinary, []byte("DD"))
			c.Close(websocket.StatusNormalClosure, "")
		},
	)
	d := connectFake(t, s)
	if d.nonce != 77 || d.keep != 5*time.Second {
		t.Fatalf("welcome parsed wrong: nonce %d keep %v", d.nonce, d.keep)
	}
	got, err := readAll(t, d)
	if !errors.Is(err, io.EOF) || got != "AAAABBBBCCCCDD" {
		t.Fatalf("got %q err %v", got, err)
	}
	if len(s.resumes) != 2 || s.resumes[0].received != 8 || s.resumes[0].token[0] != 1 || s.resumes[1].received != 12 || s.resumes[1].token[0] != 2 {
		t.Fatalf("resumes %+v", s.resumes)
	}
}

func TestDataStreamEndsOnBlockClosed(t *testing.T) {
	s := startFakeData(t, func(ctx context.Context, c *websocket.Conn, _ []byte) {
		c.Write(ctx, websocket.MessageBinary, welcome(1, 5000, 1))
		c.Write(ctx, websocket.MessageBinary, []byte("bye"))
		c.Close(websocket.StatusCode(closeBlockClosed), "block closed")
	})
	got, err := readAll(t, connectFake(t, s))
	if !errors.Is(err, io.EOF) || got != "bye" || len(s.resumes) != 0 {
		t.Fatalf("got %q err %v resumes %d", got, err, len(s.resumes))
	}
}

func TestDataStreamAskForARestartWhenResumeIsRejected(t *testing.T) {
	s := startFakeData(t,
		func(ctx context.Context, c *websocket.Conn, _ []byte) {
			c.Write(ctx, websocket.MessageBinary, welcome(1, 5000, 1))
			c.Write(ctx, websocket.MessageBinary, []byte("x"))
			time.Sleep(50 * time.Millisecond)
			c.CloseNow()
		},
		func(ctx context.Context, c *websocket.Conn, _ []byte) {
			c.Write(ctx, websocket.MessageBinary, []byte{msgReject, 0x03})
			c.Close(websocket.StatusCode(closeResetNeeded), "data handshake rejected")
		},
	)
	_, err := readAll(t, connectFake(t, s))
	if !errors.Is(err, errStreamReset) {
		t.Fatalf("err %v", err)
	}
}

func TestDataStreamAskForARestartWhenTheServerDemandsOne(t *testing.T) {
	s := startFakeData(t, func(ctx context.Context, c *websocket.Conn, _ []byte) {
		c.Write(ctx, websocket.MessageBinary, welcome(1, 5000, 1))
		c.Close(websocket.StatusCode(closeResetNeeded), "data reconnect required")
	})
	_, err := readAll(t, connectFake(t, s))
	if !errors.Is(err, errStreamReset) {
		t.Fatalf("err %v", err)
	}
}

func TestDataStreamRejectsAMalformedWelcome(t *testing.T) {
	s := startFakeData(t, func(ctx context.Context, c *websocket.Conn, _ []byte) {
		c.Write(ctx, websocket.MessageBinary, []byte{msgWelcome, 1, 2})
		time.Sleep(100 * time.Millisecond)
	})
	d := &dataStream{sock: s.sock}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.handshake(ctx, append([]byte{msgHello}, make([]byte, 16)...)); err == nil {
		t.Fatal("a short welcome must be refused")
	}
}

func TestDataStreamIsClosedWithNormalClosureWhenTheReaderIsCancelled(t *testing.T) {
	status := make(chan websocket.StatusCode, 1)
	s := startFakeData(t, func(ctx context.Context, c *websocket.Conn, _ []byte) {
		c.Write(ctx, websocket.MessageBinary, welcome(1, 5000, 1))
		_, _, err := c.Read(ctx)
		status <- websocket.CloseStatus(err)
	})
	d := connectFake(t, s)
	ctx, cancel := context.WithCancel(context.Background())
	nextDone := make(chan error, 1)
	go func() {
		_, err := d.Next(ctx)
		nextDone <- err
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	if err := <-nextDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("Next returned %v", err)
	}
	d.Close()
	select {
	case got := <-status:
		if got != websocket.StatusNormalClosure {
			t.Fatalf("the server saw close status %d, want 1000", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the server never saw the connection close")
	}
}

func TestDataStreamDoesNotHangWhenTheReaderIsCancelledWhileItReconnects(t *testing.T) {
	s := startFakeData(t,
		func(ctx context.Context, c *websocket.Conn, _ []byte) {
			c.Write(ctx, websocket.MessageBinary, welcome(1, 5000, 1))
			time.Sleep(50 * time.Millisecond)
			c.CloseNow()
		},
		func(ctx context.Context, c *websocket.Conn, _ []byte) {
			c.Write(ctx, websocket.MessageBinary, welcome(2, 5000, 1))
			<-ctx.Done()
		},
	)
	d := connectFake(t, s)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.beforeSwap = func() {
		cancel()
		time.Sleep(100 * time.Millisecond)
	}
	done := make(chan error, 1)
	go func() {
		_, err := d.Next(ctx)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Next returned %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Next is blocked reading a socket nobody will ever close")
	}
}
