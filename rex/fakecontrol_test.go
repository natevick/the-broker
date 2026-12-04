package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type fakeControl struct {
	sock       string
	mu         sync.Mutex
	methods    []string
	stall      bool
	delay      func(method string) time.Duration
	stallAfter func(method string) bool
	handler    func(method string, payload json.RawMessage) (reply any, apiErr *apiError, hang bool)
}

func startFakeControl(t *testing.T, handler func(method string, payload json.RawMessage) (any, *apiError, bool)) *fakeControl {
	t.Helper()
	dir, err := os.MkdirTemp("/var/tmp", "bfc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &fakeControl{sock: filepath.Join(dir, "c.sock"), handler: handler}
	ln, err := net.Listen("unix", f.sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(f.serve)}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return f
}

func (f *fakeControl) serve(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{controlProto}})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ctx := r.Context()
	if _, _, err := ws.Read(ctx); err != nil {
		return
	}
	welcome, _ := json.Marshal(map[string]any{"type": "welcome", "protocol": controlProto, "client": map[string]string{"id": "fake"}})
	if ws.Write(ctx, websocket.MessageText, welcome) != nil {
		return
	}
	if f.stall {
		<-ctx.Done()
		return
	}
	for {
		_, raw, err := ws.Read(ctx)
		if err != nil {
			return
		}
		var req struct {
			ID      string          `json:"id"`
			Method  string          `json:"method"`
			Payload json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(raw, &req) != nil {
			continue
		}
		f.mu.Lock()
		f.methods = append(f.methods, req.Method)
		f.mu.Unlock()
		payload, apiErr, hang := f.handler(req.Method, req.Payload)
		if hang {
			continue
		}
		if f.delay != nil {
			time.Sleep(f.delay(req.Method))
		}
		reply := map[string]any{"type": "response", "id": req.ID, "payload": payload}
		if apiErr != nil {
			reply = map[string]any{"type": "response", "id": req.ID, "error": apiErr}
		}
		out, _ := json.Marshal(reply)
		if ws.Write(ctx, websocket.MessageText, out) != nil {
			return
		}
		if f.stallAfter != nil && f.stallAfter(req.Method) {
			<-ctx.Done()
			return
		}
	}
}

func (f *fakeControl) seen(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, m := range f.methods {
		if m == method {
			n++
		}
	}
	return n
}

func (f *fakeControl) dial(t *testing.T) (*Client, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	c, err := Dial(ctx, f.sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c, ctx
}
