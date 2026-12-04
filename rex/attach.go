package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/term"
)

const (
	attachSetupBudget = 10 * time.Second
	attachCallBudget  = 5 * time.Second
	disownBudget      = 2 * time.Second
	escapeFlushDelay  = 30 * time.Millisecond
	maxRestarts       = 3
	inputChunk        = 4096
	terminalReset     = "\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1005l\x1b[?1006l\x1b[?1004l\x1b[?2004l\x1b[<u\x1b[?1l\x1b>\x1b[?7h\x1b[?1049l\x1b[0m\x1b[?25h"
	paintPrefix       = terminalReset + "\x1b[H\x1b[2J\x1b[3J"
)

var (
	runeFlushDelay    = 200 * time.Millisecond
	snapshotMaxBytes  = 900 << 10
	snapshotTailBytes = 256 << 10
)

func init() {
	register("agent attach", commandSpec{run: runAttach})
}

type attachSession struct {
	c        *Client
	ref      blockRef
	in       *os.File
	out      *os.File
	takeover bool
	winch    chan os.Signal
	cancel   context.CancelCauseFunc
}

func runAttach(ctx context.Context, args []string, io streams) error {
	p, err := parseArgs(args, map[string]flagKind{"takeover": flagBool}, 1)
	if err != nil {
		return err
	}
	in, inOK := io.stdin.(*os.File)
	out, outOK := io.stdout.(*os.File)
	if !inOK || !outOK || !term.IsTerminal(int(in.Fd())) || !term.IsTerminal(int(out.Fd())) {
		return failf("not_a_terminal", "agent attach needs a terminal on stdin and stdout")
	}
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)
	cols, rows, err := term.GetSize(int(out.Fd()))
	if err != nil || cols < 1 || rows < 1 {
		return failf("not_a_terminal", "cannot read the terminal size")
	}
	setupCtx, cancelSetup := context.WithTimeout(ctx, attachSetupBudget)
	defer cancelSetup()
	c, err := connect(setupCtx)
	if err != nil {
		return err
	}
	defer c.Close()
	ref, err := c.resolveBlock(setupCtx, p.Positional[0])
	if err != nil {
		return err
	}
	a := &attachSession{c: c, ref: ref, in: in, out: out, takeover: p.Has("takeover"), winch: winch}
	if err := a.join(setupCtx, cols, rows); err != nil {
		return err
	}
	defer a.leave()
	cancelSetup()
	return a.interactive(ctx, cols, rows)
}

func (a *attachSession) join(ctx context.Context, cols, rows int) error {
	if err := a.c.Call(ctx, "session.attach", map[string]string{"session_id": a.ref.Session}, nil); err != nil {
		return err
	}
	if a.takeover {
		err := a.c.Call(ctx, "session.own_block", map[string]any{"session_id": a.ref.Session, "block_ids": []string{a.ref.Block}, "mode": "take"}, nil)
		if err != nil {
			return mapBlockError(err)
		}
	}
	return mapBlockError(a.resize(ctx, cols, rows))
}

func (a *attachSession) leave() {
	if !a.takeover {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), disownBudget)
	defer cancel()
	_ = a.c.Call(ctx, "session.disown_block", map[string]any{"session_id": a.ref.Session, "block_ids": []string{a.ref.Block}}, nil)
}

func (a *attachSession) resize(ctx context.Context, cols, rows int) error {
	return a.c.Terminal(ctx, a.ref.Session, a.ref.Block, "resize", map[string]int{"columns": cols, "rows": rows}, nil)
}

func (a *attachSession) interactive(ctx context.Context, cols, rows int) (result error) {
	fd := int(a.in.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return failf("not_a_terminal", "cannot put the terminal in raw mode: %v", err)
	}
	var restoreOnce sync.Once
	restore := func() {
		restoreOnce.Do(func() {
			_, _ = a.out.WriteString(terminalReset)
			_ = term.Restore(fd, state)
		})
	}
	defer func() {
		if r := recover(); r != nil {
			restore()
			panic(r)
		}
		restore()
	}()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	a.cancel = cancel
	go a.followWindowSize(ctx)
	go func() {
		select {
		case <-a.c.Done():
			cancel(failf("server_unreachable", "lost the rex server connection"))
		case <-ctx.Done():
		}
	}()
	in := newInputPump(a.in)
	go a.pumpInput(ctx, cancel, in)
	var streamErr error
	for attempt := 0; attempt <= maxRestarts; attempt++ {
		var restart bool
		restart, streamErr = a.runStream(ctx, cancel)
		if !restart {
			break
		}
	}
	if streamErr != nil && ctx.Err() == nil {
		cancel(streamErr)
	}
	cause := context.Cause(ctx)
	if cause == nil || errors.Is(cause, context.Canceled) || errors.Is(cause, errAttachDone) {
		return nil
	}
	restore()
	return cause
}

var errAttachDone = errors.New("attach finished")

func (a *attachSession) followWindowSize(ctx context.Context) {
	apply := func() {
		cols, rows, err := term.GetSize(int(a.out.Fd()))
		if err != nil || cols < 1 || rows < 1 {
			return
		}
		callCtx, cancel := context.WithTimeout(ctx, attachCallBudget)
		_ = a.resize(callCtx, cols, rows)
		cancel()
	}
	apply()
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.winch:
			apply()
		}
	}
}

func (a *attachSession) runStream(ctx context.Context, cancel context.CancelCauseFunc) (restart bool, err error) {
	setup, cancelSetup := context.WithTimeout(ctx, attachSetupBudget)
	defer cancelSetup()
	stream, err := a.c.openDataStream(setup, a.ref)
	if err != nil {
		return errors.Is(err, errStreamReset), err
	}
	defer stream.Close()
	paint, err := a.snapshot(setup)
	if err != nil {
		return false, err
	}
	cancelSetup()
	if _, err := a.out.WriteString(paintPrefix + paint); err != nil {
		cancel(errAttachDone)
		return false, nil
	}
	exited := false
	filter := newStreamFilter(stream.nonce, func(m rexMessage) {
		if m.Type == "child_exited" {
			exited = true
		}
	})
	writeFailed := false
	emit := func(p []byte) {
		if _, werr := a.out.Write(p); werr != nil {
			writeFailed = true
		}
	}
	for {
		chunk, err := stream.Next(ctx)
		if err != nil {
			switch {
			case errors.Is(err, io.EOF):
				cancel(errAttachDone)
				return false, nil
			case ctx.Err() != nil:
				return false, nil
			case errors.Is(err, errStreamReset):
				return true, err
			}
			return false, err
		}
		filter.Feed(chunk, emit)
		if writeFailed || exited {
			cancel(errAttachDone)
			return false, nil
		}
	}
}

func (a *attachSession) snapshot(ctx context.Context) (string, error) {
	var first struct {
		Content string `json:"content"`
		ID      int    `json:"id"`
		Total   int    `json:"total"`
	}
	args := map[string]any{
		"format": "vt", "max_bytes": snapshotMaxBytes, "extra_modes": true, "extra_cursor": true, "extra_style": true,
		"extra_charsets": true, "extra_scrolling_region": true, "extra_tabstops": true, "extra_keyboard": true,
		"extra_kitty_keyboard": true, "extra_protection": true, "extra_hyperlink": true,
	}
	if err := a.c.Terminal(ctx, a.ref.Session, a.ref.Block, "format", args, &first); err != nil {
		return "", mapBlockError(err)
	}
	if first.Total <= len(first.Content) {
		return first.Content, nil
	}
	tail, err := a.blobTail(ctx, first.ID, first.Total)
	if err != nil {
		return "", err
	}
	head := first.Content
	if i := strings.Index(head, "\x1b[H"); i >= 0 {
		head = head[:i+len("\x1b[H")]
	} else {
		head = ""
	}
	return head + tail, nil
}

func (a *attachSession) blobTail(ctx context.Context, id, total int) (string, error) {
	var chunk struct {
		Data string `json:"data"`
	}
	offset := max(0, total-snapshotTailBytes)
	var sb strings.Builder
	for offset < total {
		err := a.c.Terminal(ctx, a.ref.Session, a.ref.Block, "blob_read", map[string]any{"id": id, "offset": offset, "max_bytes": snapshotTailBytes}, &chunk)
		if err != nil {
			return "", mapBlockError(err)
		}
		if chunk.Data == "" {
			break
		}
		sb.WriteString(chunk.Data)
		offset += len(chunk.Data)
	}
	out := sb.String()
	if total > snapshotTailBytes {
		if i := strings.Index(out, "\r\n"); i >= 0 {
			out = out[i+2:]
		}
	}
	return out, nil
}

type inputPump struct {
	file   *os.File
	chunks chan []byte
}

func newInputPump(f *os.File) *inputPump {
	p := &inputPump{file: f, chunks: make(chan []byte)}
	go func() {
		defer close(p.chunks)
		for {
			buf := make([]byte, inputChunk)
			n, err := f.Read(buf)
			if n > 0 {
				p.chunks <- buf[:n]
			}
			if err != nil {
				return
			}
		}
	}()
	return p
}

func (a *attachSession) pumpInput(ctx context.Context, cancel context.CancelCauseFunc, in *inputPump) {
	var parser inputParser
	var timer <-chan time.Time
	router := &wheelRouter{a: a}
	handle := func(items []inputItem) bool {
		router.reset()
		for _, it := range items {
			if it.Wheel != nil {
				if !router.route(ctx, it.Wheel) {
					return false
				}
				continue
			}
			if !a.typeText(ctx, it.Data) {
				return false
			}
		}
		return true
	}
	for {
		select {
		case <-ctx.Done():
			return
		case chunk, ok := <-in.chunks:
			if !ok {
				cancel(errAttachDone)
				return
			}
			if !handle(parser.Feed(chunk)) {
				return
			}
			timer = nil
			if parser.Pending() {
				delay := runeFlushDelay
				if parser.PendingIsEscape() {
					delay = escapeFlushDelay
				}
				timer = time.After(delay)
			}
		case <-timer:
			timer = nil
			if !handle(parser.Flush()) {
				return
			}
		}
	}
}

func (a *attachSession) typeText(ctx context.Context, data []byte) bool {
	callCtx, cancel := context.WithTimeout(ctx, attachCallBudget)
	defer cancel()
	err := a.c.Terminal(callCtx, a.ref.Session, a.ref.Block, "write", map[string]string{"data": validUTF8(data)}, nil)
	if err == nil {
		return true
	}
	if ctx.Err() == nil && !isAPICode(err, "not_found") && a.cancel != nil {
		a.cancel(failf("input_failed", "could not deliver input to the terminal: %v", cleanText(err.Error())))
	}
	return false
}

func validUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	for len(b) > 0 {
		r, n := utf8.DecodeRune(b)
		if r == utf8.RuneError && n == 1 {
			sb.WriteRune(utf8.RuneError)
		} else {
			sb.Write(b[:n])
		}
		b = b[n:]
	}
	return sb.String()
}

type wheelRouter struct {
	a     *attachSession
	modes map[int]bool
	alt   bool
	known bool
}

func (r *wheelRouter) reset() { r.known = false }

func (r *wheelRouter) load(ctx context.Context) bool {
	if r.known {
		return true
	}
	callCtx, cancel := context.WithTimeout(ctx, attachCallBudget)
	defer cancel()
	var out struct {
		Screen string `json:"screen"`
		Modes  []struct {
			Number int  `json:"number"`
			ANSI   bool `json:"ansi"`
			Set    bool `json:"set"`
		} `json:"modes"`
	}
	if err := r.a.c.Terminal(callCtx, r.a.ref.Session, r.a.ref.Block, "modes", nil, &out); err != nil {
		return false
	}
	r.modes = map[int]bool{}
	for _, m := range out.Modes {
		if !m.ANSI {
			r.modes[m.Number] = m.Set
		}
	}
	r.alt = out.Screen == "alternate"
	r.known = true
	return true
}

func (r *wheelRouter) route(ctx context.Context, w *wheelEvent) bool {
	if w.Side || !r.load(ctx) {
		return true
	}
	if data := wheelBytes(w, r.modes, r.alt); data != "" {
		return r.a.typeText(ctx, []byte(data))
	}
	return true
}

func wheelBytes(w *wheelEvent, modes map[int]bool, alt bool) string {
	tracking := modes[9] || modes[1000] || modes[1002] || modes[1003]
	switch {
	case tracking && modes[1006]:
		return string(w.Raw)
	case tracking:
		cb := wheelButtonFlag
		if !w.Up {
			cb |= wheelDownNotch
		}
		if w.Cx < 1 || w.Cy < 1 || w.Cx > 94 || w.Cy > 94 {
			return ""
		}
		return "\x1b[M" + string([]byte{byte(32 + cb), byte(32 + w.Cx), byte(32 + w.Cy)})
	case alt && modes[1007]:
		intro := "\x1b["
		if modes[1] {
			intro = "\x1bO"
		}
		if w.Up {
			return intro + "A"
		}
		return intro + "B"
	}
	return ""
}
