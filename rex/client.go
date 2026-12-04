package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	apiRevision      = 16
	clientName       = "broker-rex"
	controlProto     = "rex.control.v1"
	maxControlBytes  = 4 << 20
	dialTimeout      = 3 * time.Second
	terminalPrefix   = "com.superlogical.terminal."
	terminalFlavor   = "com.superlogical.terminal.shell"
	terminalCreator  = "com.superlogical.terminal"
	helloMaxBytes    = 512
	closeWriteWindow = 500 * time.Millisecond
)

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Status  int    `json:"status"`
}

func (e *apiError) Error() string { return e.Code + ": " + e.Message }

func isAPICode(err error, codes ...string) bool {
	var ae *apiError
	if !errors.As(err, &ae) {
		return false
	}
	for _, c := range codes {
		if ae.Code == c {
			return true
		}
	}
	return false
}

type reply struct {
	payload json.RawMessage
	err     *apiError
}

type Client struct {
	sock     string
	ws       *websocket.Conn
	ClientID string

	deadline time.Time
	writeMu  sync.Mutex
	mu       sync.Mutex
	next     int
	pending  map[string]chan reply
	done     chan struct{}
	doneErr  error
}

func dialSocket(ctx context.Context, sock, path, proto string) (*websocket.Conn, error) {
	hc := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: dialTimeout}).DialContext(ctx, "unix", sock)
		},
		DisableCompression: true,
	}}
	conn, resp, err := websocket.Dial(ctx, "ws://localhost"+path, &websocket.DialOptions{
		HTTPClient:      hc,
		Subprotocols:    []string{proto},
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		return nil, err
	}
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	return conn, nil
}

func clientPlatform() string {
	switch runtime.GOOS {
	case "darwin":
		return "macos"
	case "linux", "windows", "freebsd":
		return runtime.GOOS
	}
	return "other"
}

func Dial(ctx context.Context, sock string) (*Client, error) {
	ws, err := dialSocket(ctx, sock, "/api/control", controlProto)
	if err != nil {
		return nil, failf("server_unreachable", "cannot reach the rex server at %s: %v", cleanText(sock), cleanText(err.Error()))
	}
	ws.SetReadLimit(maxControlBytes)
	hello, _ := json.Marshal(map[string]any{
		"type":             "hello",
		"api_revision":     apiRevision,
		"api_min_revision": apiRevision,
		"client":           map[string]string{"kind": "cli", "platform": clientPlatform(), "name": clientName, "version": version},
	})
	if len(hello) >= helloMaxBytes {
		ws.CloseNow()
		return nil, failf("internal", "hello message too large")
	}
	if err := ws.Write(ctx, websocket.MessageText, hello); err != nil {
		ws.CloseNow()
		return nil, failf("server_unreachable", "the rex server closed the connection during hello")
	}
	_, raw, err := ws.Read(ctx)
	if err != nil {
		ws.CloseNow()
		return nil, failf("server_unreachable", "the rex server closed the connection during hello: %v", cleanText(err.Error()))
	}
	var welcome struct {
		Type     string `json:"type"`
		Protocol string `json:"protocol"`
		Client   struct {
			ID string `json:"id"`
		} `json:"client"`
		Revision int `json:"api_revision"`
	}
	if json.Unmarshal(raw, &welcome) != nil || welcome.Type != "welcome" || welcome.Protocol != controlProto {
		ws.CloseNow()
		return nil, failf("server_unreachable", "the rex server sent an unexpected welcome")
	}
	c := &Client{sock: sock, ws: ws, ClientID: welcome.Client.ID, pending: map[string]chan reply{}, done: make(chan struct{})}
	c.deadline, _ = ctx.Deadline()
	go c.readLoop()
	return c, nil
}

func (c *Client) readLoop() {
	defer close(c.done)
	for {
		_, raw, err := c.ws.Read(context.Background())
		if err != nil {
			c.mu.Lock()
			c.doneErr = err
			c.mu.Unlock()
			return
		}
		var m struct {
			Type    string          `json:"type"`
			ID      string          `json:"id"`
			Payload json.RawMessage `json:"payload"`
			Error   *apiError       `json:"error"`
		}
		if json.Unmarshal(raw, &m) != nil || m.Type != "response" {
			continue
		}
		c.mu.Lock()
		ch := c.pending[m.ID]
		delete(c.pending, m.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- reply{payload: m.Payload, err: m.Error}
		}
	}
}

func (c *Client) Call(ctx context.Context, method string, payload, out any) error {
	c.mu.Lock()
	c.next++
	id := strconv.Itoa(c.next)
	ch := make(chan reply, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	forget := func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}
	body, err := json.Marshal(map[string]any{"type": "request", "id": id, "method": method, "payload": payload})
	if err != nil {
		forget()
		return err
	}
	c.writeMu.Lock()
	err = c.ws.Write(ctx, websocket.MessageText, body)
	c.writeMu.Unlock()
	if err != nil {
		forget()
		return failf("server_unreachable", "lost the rex server connection: %v", cleanText(err.Error()))
	}
	select {
	case r := <-ch:
		if r.err != nil {
			return r.err
		}
		if out != nil && len(r.payload) > 0 {
			return json.Unmarshal(r.payload, out)
		}
		return nil
	case <-c.done:
		forget()
		return failf("server_unreachable", "lost the rex server connection")
	case <-ctx.Done():
		forget()
		return ctx.Err()
	}
}

func (c *Client) Terminal(ctx context.Context, session, block, method string, args, out any) error {
	if args == nil {
		args = map[string]any{}
	}
	return c.Call(ctx, terminalPrefix+method, map[string]any{"session_id": session, "block_id": block, "args": args}, out)
}

func (c *Client) Close() {
	closed := make(chan struct{})
	go func() {
		_ = c.ws.Close(websocket.StatusNormalClosure, "")
		close(closed)
	}()
	wait := closeWriteWindow
	if !c.deadline.IsZero() {
		wait = min(wait, time.Until(c.deadline))
	}
	if wait <= 0 {
		return
	}
	select {
	case <-closed:
	case <-time.After(wait):
	}
}

func (c *Client) Done() <-chan struct{} { return c.done }

func (c *Client) attachAll(ctx context.Context) error {
	return c.Call(ctx, "session.attach_all", map[string]string{"event_scope": "session"}, nil)
}
