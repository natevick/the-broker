package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	dataProto         = "rex.data.terminal.v1"
	dataReadLimit     = 1 << 20
	msgHello          = 0x01
	msgResume         = 0x02
	msgWelcome        = 0x81
	msgReject         = 0x82
	welcomeSize       = 32
	resumeWindow      = 10 * time.Second
	resumeRetryDelay  = 150 * time.Millisecond
	closeBlockClosed  = 4000
	closeResetNeeded  = 1013
	closeUnavailable  = 1008
	closeProviderFail = 1011
)

var (
	errStreamReset = errors.New("terminal stream needs a restart")
	errStreamLost  = errors.New("terminal stream lost")
)

type dataStream struct {
	sock     string
	mu       sync.Mutex
	ws       *websocket.Conn
	token    [16]byte
	nonce    uint64
	received uint64
	keep     time.Duration

	beforeSwap func()
}

func (c *Client) openDataStream(ctx context.Context, ref blockRef) (*dataStream, error) {
	var ticket struct {
		Ticket string `json:"ticket"`
	}
	err := c.Call(ctx, "data.connect", map[string]string{
		"session_id": ref.Session, "block_id": ref.Block, "data_ref_id": "terminal", "subprotocol": dataProto,
	}, &ticket)
	if err != nil {
		return nil, err
	}
	raw, err := base64.RawURLEncoding.DecodeString(ticket.Ticket)
	if err != nil || len(raw) != 16 {
		return nil, failf("data_failed", "rex returned a malformed data ticket")
	}
	d := &dataStream{sock: c.sock}
	if err := d.handshake(ctx, append([]byte{msgHello}, raw...)); err != nil {
		return nil, err
	}
	return d, nil
}

func (d *dataStream) handshake(ctx context.Context, hello []byte) error {
	ws, err := dialSocket(ctx, d.sock, "/api/data", dataProto)
	if err != nil {
		return err
	}
	ws.SetReadLimit(dataReadLimit)
	if err := ws.Write(ctx, websocket.MessageBinary, hello); err != nil {
		ws.CloseNow()
		return err
	}
	_, reply, err := ws.Read(ctx)
	if err != nil {
		ws.CloseNow()
		return err
	}
	if len(reply) == 2 && reply[0] == msgReject {
		ws.CloseNow()
		return fmt.Errorf("%w: rex rejected the data connection (reason %d)", errStreamReset, reply[1])
	}
	if len(reply) != welcomeSize || reply[0] != msgWelcome {
		ws.CloseNow()
		return failf("data_failed", "rex sent an unexpected data welcome")
	}
	copy(d.token[:], reply[1:17])
	d.keep = time.Duration(binary.LittleEndian.Uint32(reply[20:24])) * time.Millisecond
	d.nonce = binary.LittleEndian.Uint64(reply[24:32])
	if d.beforeSwap != nil {
		d.beforeSwap()
	}
	d.mu.Lock()
	d.ws = ws
	d.mu.Unlock()
	return nil
}

func (d *dataStream) Next(ctx context.Context) ([]byte, error) {
	stop := context.AfterFunc(ctx, d.Close)
	defer stop()
	for {
		if ctx.Err() != nil {
			d.Close()
			return nil, ctx.Err()
		}
		_, msg, err := d.ws.Read(context.Background())
		if err == nil {
			d.received += uint64(len(msg))
			return msg, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		switch websocket.CloseStatus(err) {
		case websocket.StatusNormalClosure, closeBlockClosed:
			return nil, io.EOF
		case closeResetNeeded, closeUnavailable, closeProviderFail:
			return nil, fmt.Errorf("%w: %v", errStreamReset, err)
		}
		if err := d.resume(ctx); err != nil {
			return nil, err
		}
	}
}

func (d *dataStream) resume(ctx context.Context) error {
	d.ws.CloseNow()
	window := resumeWindow
	if d.keep > 0 && d.keep < window {
		window = d.keep
	}
	deadline := time.Now().Add(window)
	for {
		resume := make([]byte, 25)
		resume[0] = msgResume
		copy(resume[1:17], d.token[:])
		binary.LittleEndian.PutUint64(resume[17:], d.received)
		err := d.handshake(ctx, resume)
		if err == nil {
			return nil
		}
		if errors.Is(err, errStreamReset) || ctx.Err() != nil || time.Now().After(deadline) {
			if errors.Is(err, errStreamReset) {
				return err
			}
			return fmt.Errorf("%w: %v", errStreamLost, err)
		}
		sleepCtx(ctx, resumeRetryDelay)
	}
}

func (d *dataStream) Close() {
	d.mu.Lock()
	ws := d.ws
	d.mu.Unlock()
	if ws == nil {
		return
	}
	closed := make(chan struct{})
	go func() {
		_ = ws.Close(websocket.StatusNormalClosure, "")
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(closeWriteWindow):
	}
}
