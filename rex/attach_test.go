package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

type syncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type attachProc struct {
	t    *testing.T
	cmd  *exec.Cmd
	pty  *os.File
	out  *syncBuf
	done chan struct{}
	code int

	stopRead  atomic.Bool
	readerEnd chan struct{}
}

func startAttach(t *testing.T, s *rexServer, pane string, cols, rows uint16, extraEnv ...string) *attachProc {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "agent", "attach", pane, "--takeover")
	cmd.Env = []string{cliEnv + "=1", "BROKER_REX_SOCKET=" + s.sock, "BROKER_REX_CONFIG=" + s.dir + "/none.json", "HOME=" + s.home, "TERM=xterm-256color"}
	cmd.Env = append(cmd.Env, extraEnv...)
	master, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: cols, Rows: rows})
	if err != nil {
		t.Fatal(err)
	}
	p := &attachProc{t: t, cmd: cmd, pty: master, out: &syncBuf{}, done: make(chan struct{}), readerEnd: make(chan struct{})}
	go func() {
		defer close(p.readerEnd)
		buf := make([]byte, 4096)
		fd := int32(master.Fd())
		for !p.stopRead.Load() {
			fds := []unix.PollFd{{Fd: fd, Events: unix.POLLIN}}
			if n, _ := unix.Poll(fds, 50); n <= 0 {
				continue
			}
			n, err := syscall.Read(int(fd), buf)
			if n > 0 {
				p.out.Write(buf[:n])
			}
			if err != nil || n == 0 {
				return
			}
		}
	}()
	go func() {
		err := cmd.Wait()
		p.code = cmd.ProcessState.ExitCode()
		_ = err
		close(p.done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-p.done
		p.closeMaster()
	})
	return p
}

func (p *attachProc) closeMaster() {
	p.stopRead.Store(true)
	<-p.readerEnd
	p.pty.Close()
}

func (p *attachProc) waitOutput(want string) {
	p.t.Helper()
	waitFor(p.t, 15*time.Second, "attach output to contain "+want, func() bool { return strings.Contains(p.out.String(), want) })
}

func (p *attachProc) send(data string) {
	p.t.Helper()
	if _, err := p.pty.Write([]byte(data)); err != nil {
		p.t.Fatal(err)
	}
}

func (p *attachProc) waitExit(d time.Duration) int {
	p.t.Helper()
	select {
	case <-p.done:
		return p.code
	case <-time.After(d):
		p.t.Fatalf("attach did not exit; output: %q", p.out.String())
		return -1
	}
}

var rxRE = regexp.MustCompile(`rx:([0-9a-f]+)`)

func (p *attachProc) received() []byte {
	var all []byte
	for _, m := range rxRE.FindAllStringSubmatch(p.out.String(), -1) {
		b, _ := hex.DecodeString(m[1])
		all = append(all, b...)
	}
	return all
}

func startEchoProgram(t *testing.T, s *rexServer, setup string, banner string, extra ...string) createdBlock {
	t.Helper()
	fake := installFakeAgent(t)
	b := s.newBlock(t, "echo-"+banner, "")
	c, ctx := s.client(t)
	cmd := fake.command("echo", append([]string{fakeSetupEnv + "=" + hex.EncodeToString([]byte(setup)), fakeBannerEnv + "=" + banner}, extra...)...)
	typeInto(t, c, ctx, b, cmd+"\r")
	waitScreen(t, c, ctx, b, "ECHO READY")
	return b
}

func blockSize(t *testing.T, s *rexServer, b createdBlock) (cols, rows int, owner string) {
	t.Helper()
	c, ctx := s.client(t)
	var out struct {
		Columns int    `json:"columns"`
		Rows    int    `json:"rows"`
		Owner   string `json:"owner"`
	}
	if err := c.Terminal(ctx, b.Session, b.Block, "size", nil, &out); err != nil {
		t.Fatal(err)
	}
	return out.Columns, out.Rows, out.Owner
}

func TestAttachPaintsTheCurrentScreenThenStreamsLiveOutputAndInput(t *testing.T) {
	s := startRex(t)
	b := startEchoProgram(t, s, "", "BANNERONE")
	p := startAttach(t, s, b.Block, 100, 30)
	p.waitOutput("\x1b[H\x1b[2J")
	p.waitOutput("BANNERONE")
	p.send("abc")
	p.waitOutput("rx:616263")
	if got := strings.Index(p.out.String(), "BANNERONE"); got > strings.Index(p.out.String(), "rx:616263") {
		t.Fatal("the initial paint must come before live output")
	}
}

func TestAttachSetsTheBlockSizeAndFollowsResizes(t *testing.T) {
	s := startRex(t)
	b := startEchoProgram(t, s, "", "SIZE")
	p := startAttach(t, s, b.Block, 91, 27)
	p.waitOutput("SIZE")
	waitFor(t, 10*time.Second, "initial size", func() bool {
		cols, rows, _ := blockSize(t, s, b)
		return cols == 91 && rows == 27
	})
	if err := pty.Setsize(p.pty, &pty.Winsize{Cols: 120, Rows: 40}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "resized block", func() bool {
		cols, rows, _ := blockSize(t, s, b)
		return cols == 120 && rows == 40
	})
}

func TestAttachDeliversUTF8AndControlKeysInOrder(t *testing.T) {
	s := startRex(t)
	b := startEchoProgram(t, s, "", "KEYS")
	p := startAttach(t, s, b.Block, 100, 30)
	p.waitOutput("KEYS")
	want := []byte("héllo ✓ 日本\x03\x1b[A\x7f\t\r")
	for _, r := range []string{"héllo ✓ ", "日", "本", "\x03", "\x1b[A", "\x7f\t\r"} {
		p.send(r)
		time.Sleep(40 * time.Millisecond)
	}
	waitFor(t, 10*time.Second, "all keys echoed", func() bool { return bytes.Equal(p.received(), want) })
}

func TestAttachHoldsBackAnIncompleteUTF8Sequence(t *testing.T) {
	s := startRex(t)
	b := startEchoProgram(t, s, "", "SPLIT")
	p := startAttach(t, s, b.Block, 100, 30, "BROKER_REX_TEST_RUNE_FLUSH_MS=5000")
	p.waitOutput("SPLIT")
	p.send("\xe6\x97")
	time.Sleep(400 * time.Millisecond)
	if got := p.received(); len(got) != 0 {
		t.Fatalf("half a rune was delivered early: %x", got)
	}
	p.send("\xa5")
	waitFor(t, 10*time.Second, "the full rune", func() bool { return bytes.Equal(p.received(), []byte("日")) })
	if strings.Contains(p.out.String(), "efbfbd") {
		t.Fatal("a split rune was corrupted into replacement characters")
	}
}

func TestAttachPassesAMouseWheelThroughWhenTheAppTracksTheMouse(t *testing.T) {
	s := startRex(t)
	b := startEchoProgram(t, s, "\x1b[?1049h\x1b[?1000h\x1b[?1006h", "SGRMOUSE")
	p := startAttach(t, s, b.Block, 100, 30)
	p.waitOutput("SGRMOUSE")
	p.send("\x1b[<64;1;1M\x1b[<65;1;1M")
	waitFor(t, 10*time.Second, "sgr wheel", func() bool { return string(p.received()) == "\x1b[<64;1;1M\x1b[<65;1;1M" })
}

func TestAttachEncodesAWheelInLegacyMouseMode(t *testing.T) {
	s := startRex(t)
	b := startEchoProgram(t, s, "\x1b[?1000h", "X10MOUSE")
	p := startAttach(t, s, b.Block, 100, 30)
	p.waitOutput("X10MOUSE")
	p.send("\x1b[<64;1;1M")
	waitFor(t, 10*time.Second, "x10 wheel", func() bool { return string(p.received()) == "\x1b[M`!!" })
}

func TestAttachTurnsAWheelIntoArrowKeysOnTheAlternateScreen(t *testing.T) {
	s := startRex(t)
	b := startEchoProgram(t, s, "\x1b[?1049h", "ALTSCREEN")
	p := startAttach(t, s, b.Block, 100, 30)
	p.waitOutput("ALTSCREEN")
	p.send("\x1b[<64;1;1M")
	p.send("\x1b[<65;1;1M")
	waitFor(t, 10*time.Second, "arrows", func() bool { return string(p.received()) == "\x1b[A\x1b[B" })
}

func TestAttachUsesApplicationArrowKeysWhenTheAppAsksForThem(t *testing.T) {
	s := startRex(t)
	b := startEchoProgram(t, s, "\x1b[?1049h\x1b[?1h", "APPCURSOR")
	p := startAttach(t, s, b.Block, 100, 30)
	p.waitOutput("APPCURSOR")
	p.send("\x1b[<64;1;1M")
	waitFor(t, 10*time.Second, "application arrows", func() bool { return string(p.received()) == "\x1bOA" })
}

func TestAttachIgnoresAWheelOnThePrimaryScreenWithoutMouseTracking(t *testing.T) {
	s := startRex(t)
	b := startEchoProgram(t, s, "", "PRIMARY")
	p := startAttach(t, s, b.Block, 100, 30)
	p.waitOutput("PRIMARY")
	p.send("\x1b[<64;1;1M\x1b[<65;1;1Mx")
	waitFor(t, 10*time.Second, "the key after the wheel", func() bool { return string(p.received()) == "x" })
}

func TestAttachPassesNonWheelMouseReportsThrough(t *testing.T) {
	s := startRex(t)
	b := startEchoProgram(t, s, "\x1b[?1000h\x1b[?1006h", "CLICKS")
	p := startAttach(t, s, b.Block, 100, 30)
	p.waitOutput("CLICKS")
	p.send("\x1b[<0;10;5M\x1b[<0;10;5m")
	waitFor(t, 10*time.Second, "clicks", func() bool { return string(p.received()) == "\x1b[<0;10;5M\x1b[<0;10;5m" })
}

func TestAttachRestoresAnAlternateScreenAndModesInThePaint(t *testing.T) {
	s := startRex(t)
	b := startEchoProgram(t, s, "\x1b[?1049h\x1b[?1000h\x1b[?1006h\x1b[?2004h", "RESTORE")
	p := startAttach(t, s, b.Block, 100, 30)
	p.waitOutput("RESTORE")
	for _, mode := range []string{"\x1b[?1049h", "\x1b[?1000h", "\x1b[?1006h", "\x1b[?2004h"} {
		if !strings.Contains(p.out.String(), mode) {
			t.Errorf("paint does not restore %q", mode)
		}
	}
}

func TestAttachPassesTruecolorAndLookAlikeAPCsButNotRexMessages(t *testing.T) {
	s := startRex(t)
	lookalike := "\x1b_rex1;999;{\"type\":\"child_exited\",\"exit_code\":0}\x1b\\"
	truecolor := "\x1b[38;2;12;34;56mTRUE\x1b[0m"
	b := startEchoProgram(t, s, "", "APC", fakeEmitEnv+"="+hex.EncodeToString([]byte(truecolor+lookalike+"AFTERAPC")))
	p := startAttach(t, s, b.Block, 100, 30)
	p.waitOutput("APC")
	p.send("G")
	p.waitOutput("AFTERAPC")
	out := p.out.String()
	if !strings.Contains(out, truecolor) {
		t.Error("truecolor must pass through unchanged")
	}
	if !strings.Contains(out, lookalike) {
		t.Error("an APC with a different nonce is program output and must pass through")
	}
	if strings.Count(out, "\x1b_rex1;") != 1 {
		t.Errorf("rex's own APC messages must be stripped, got %d rex1 APCs", strings.Count(out, "\x1b_rex1;"))
	}
	select {
	case <-p.done:
		t.Fatal("a look-alike child_exited must not end the attach")
	default:
	}
}

func TestAttachExitsZeroWhenTheProgramExitsAndResetsTheTerminal(t *testing.T) {
	s := startRex(t)
	b := startEchoProgram(t, s, "\x1b[?1049h\x1b[?1000h\x1b[?2004h", "BYE")
	p := startAttach(t, s, b.Block, 100, 30)
	p.waitOutput("BYE")
	p.send("Q")
	p.waitOutput("rx:51")
	p.send("exit\r")
	if code := p.waitExit(15 * time.Second); code != 0 {
		t.Fatalf("exit %d, output %q", code, p.out.String())
	}
	tail := p.out.String()[strings.LastIndex(p.out.String(), "rx:"):]
	for _, reset := range []string{"\x1b[?1049l", "\x1b[?1000l", "\x1b[?2004l", "\x1b[?25h"} {
		if !strings.Contains(tail, reset) {
			t.Errorf("exit did not reset %q", reset)
		}
	}
}

func TestAttachExitsZeroWhenTheBlockCloses(t *testing.T) {
	s := startRex(t)
	b := startEchoProgram(t, s, "", "CLOSING")
	p := startAttach(t, s, b.Block, 100, 30)
	p.waitOutput("CLOSING")
	c, ctx := s.client(t)
	if err := c.Call(ctx, "block.close", map[string]string{"session_id": b.Session, "block_id": b.Block}, nil); err != nil {
		t.Fatal(err)
	}
	if code := p.waitExit(15 * time.Second); code != 0 {
		t.Fatalf("exit %d", code)
	}
}

func ownerOf(t *testing.T, s *rexServer, b createdBlock) string {
	t.Helper()
	_, _, owner := blockSize(t, s, b)
	return owner
}

type ownerChange struct {
	Owner    string
	Previous string
	Reason   string
}

func watchOwnerChanges(t *testing.T, s *rexServer, block string) func() []ownerChange {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ws, err := dialSocket(ctx, s.sock, "/api/control", controlProto)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.CloseNow() })
	ws.SetReadLimit(maxControlBytes)
	hello, _ := json.Marshal(map[string]any{"type": "hello", "api_revision": apiRevision, "api_min_revision": apiRevision, "client": map[string]string{"kind": "cli", "platform": "linux", "name": "owner-watch", "version": "1"}})
	if err := ws.Write(ctx, websocket.MessageText, hello); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ws.Read(ctx); err != nil {
		t.Fatal(err)
	}
	attach, _ := json.Marshal(map[string]any{"type": "request", "id": "1", "method": "session.attach_all", "payload": map[string]string{"event_scope": "session"}})
	if err := ws.Write(ctx, websocket.MessageText, attach); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var changes []ownerChange
	go func() {
		for {
			_, raw, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var msg struct {
				Payload struct {
					Type    string `json:"type"`
					Payload struct {
						Event struct {
							Type    string `json:"type"`
							Payload struct {
								BlockID  string `json:"block_id"`
								Owner    string `json:"owner"`
								Previous string `json:"previous"`
								Reason   string `json:"reason"`
							} `json:"payload"`
						} `json:"event"`
					} `json:"payload"`
				} `json:"payload"`
			}
			if json.Unmarshal(raw, &msg) != nil || msg.Payload.Type != "session_event" {
				continue
			}
			if ev := msg.Payload.Payload.Event; ev.Type == "block_owner_changed" && ev.Payload.BlockID == block {
				mu.Lock()
				changes = append(changes, ownerChange{ev.Payload.Owner, ev.Payload.Previous, ev.Payload.Reason})
				mu.Unlock()
			}
		}
	}()
	return func() []ownerChange {
		mu.Lock()
		defer mu.Unlock()
		return append([]ownerChange(nil), changes...)
	}
}

func lastOwnerChange(changes func() []ownerChange) ownerChange {
	all := changes()
	if len(all) == 0 {
		return ownerChange{}
	}
	return all[len(all)-1]
}

func TestAttachDisownsTheBlockOnSIGHUPAndSIGTERM(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			s := startRex(t)
			b := startEchoProgram(t, s, "", "SIG")
			before := ownerOf(t, s, b)
			changes := watchOwnerChanges(t, s, b.Block)
			p := startAttach(t, s, b.Block, 100, 30)
			p.waitOutput("SIG")
			waitFor(t, 10*time.Second, "takeover", func() bool { return ownerOf(t, s, b) != before })
			taken := ownerOf(t, s, b)
			if err := p.cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			if code := p.waitExit(15 * time.Second); code != 0 {
				t.Fatalf("exit %d", code)
			}
			requireExplicitDisown(t, changes, taken)
		})
	}
}

func TestAttachExitsAndDisownsWhenTheTerminalHangsUp(t *testing.T) {
	s := startRex(t)
	b := startEchoProgram(t, s, "", "HANGUP")
	before := ownerOf(t, s, b)
	changes := watchOwnerChanges(t, s, b.Block)
	p := startAttach(t, s, b.Block, 100, 30)
	p.waitOutput("HANGUP")
	waitFor(t, 10*time.Second, "takeover", func() bool { return ownerOf(t, s, b) != before })
	taken := ownerOf(t, s, b)
	p.closeMaster()
	p.waitExit(15 * time.Second)
	requireExplicitDisown(t, changes, taken)
}

func requireExplicitDisown(t *testing.T, changes func() []ownerChange, taker string) {
	t.Helper()
	waitFor(t, 10*time.Second, "the block to leave the attach's ownership", func() bool { return lastOwnerChange(changes).Previous == taker })
	if got := lastOwnerChange(changes); got.Reason != "disown" {
		t.Fatalf("the block changed owner with reason %q; the attach must call session.disown_block itself, not rely on its connection dropping (%+v)", got.Reason, got)
	}
}

func TestAttachRestoresTheTerminalModeOnExit(t *testing.T) {
	s := startRex(t)
	b := startEchoProgram(t, s, "", "TERMIOS")
	p := startAttach(t, s, b.Block, 100, 30)
	before, err := unix.IoctlGetTermios(int(p.pty.Fd()), termiosRequest)
	if err != nil {
		t.Fatal(err)
	}
	p.waitOutput("TERMIOS")
	waitFor(t, 5*time.Second, "raw mode", func() bool {
		t, err := unix.IoctlGetTermios(int(p.pty.Fd()), termiosRequest)
		return err == nil && t.Lflag&unix.ICANON == 0
	})
	p.send("Q")
	p.waitOutput("rx:51")
	p.send("exit\r")
	p.waitExit(15 * time.Second)
	after, err := unix.IoctlGetTermios(int(p.pty.Fd()), termiosRequest)
	if err != nil {
		t.Fatal(err)
	}
	if after.Lflag != before.Lflag || after.Iflag != before.Iflag || after.Oflag != before.Oflag {
		t.Fatalf("terminal flags not restored: before %+v after %+v", before, after)
	}
}

func TestAttachRefusesToRunWithoutATerminal(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	b := s.newBlock(t, "notty", "")
	_, errOut, code := runCLI(t, "agent", "attach", b.Block, "--takeover")
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code != exitFailure || reply.Error.Code != "not_a_terminal" {
		t.Fatalf("exit %d: %s", code, errOut)
	}
}

func TestAttachReportsAMissingPaneAsJSONOnStderr(t *testing.T) {
	s := startRex(t)
	p := startAttach(t, s, "block:01a1e2bb-ee7b-7a07-ad4f-7c214fa9060b", 80, 24)
	if code := p.waitExit(15 * time.Second); code != exitFailure {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(p.out.String(), `"code":"pane_not_found"`) {
		t.Fatalf("output %q", p.out.String())
	}
}

func TestAttachDeliversALoneEscapeKey(t *testing.T) {
	s := startRex(t)
	b := startEchoProgram(t, s, "", "ESCKEY")
	p := startAttach(t, s, b.Block, 100, 30)
	p.waitOutput("ESCKEY")
	p.send("\x1b")
	waitFor(t, 10*time.Second, "escape", func() bool { return string(p.received()) == "\x1b" })
}

func TestSnapshotOfAHugeScrollbackKeepsTheModesAndTheVisibleScreen(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	oldMax, oldTail := snapshotMaxBytes, snapshotTailBytes
	snapshotMaxBytes, snapshotTailBytes = 400, 600
	t.Cleanup(func() { snapshotMaxBytes, snapshotTailBytes = oldMax, oldTail })
	b := s.newBlock(t, "snap-big", "")
	c, ctx := s.client(t)
	typeInto(t, c, ctx, b, `printf '\033[?2004h'; i=0; while [ $i -lt 200 ]; do echo "line-$i"; i=$((i+1)); done`+"\r")
	waitScreen(t, c, ctx, b, "line-199")
	a := &attachSession{c: c, ref: blockRef{Session: b.Session, Window: b.Window, Block: b.Block}}
	got, err := a.snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "\x1b[?2004h") || !strings.Contains(got, "line-199") || strings.Contains(got, "line-0\r") {
		t.Fatalf("snapshot %q", got)
	}
	if len(got) > 1200 {
		t.Fatalf("snapshot not bounded: %d bytes", len(got))
	}
	if !strings.HasPrefix(got[strings.Index(got, "\x1b[H")+3:], "line-") && !strings.Contains(got, "\r\nline-") {
		t.Fatalf("tail does not start on a line boundary: %q", got)
	}
}

func TestAttachAppliesAResizeThatArrivesWhileItIsStillStartingUp(t *testing.T) {
	s := startRex(t)
	b := startEchoProgram(t, s, "", "EARLY")
	for i := 0; i < 16; i++ {
		p := startAttach(t, s, b.Block, 90, 25)
		time.Sleep(time.Duration(i) * 2 * time.Millisecond)
		wantCols, wantRows := 130+i, 41+i
		if err := pty.Setsize(p.pty, &pty.Winsize{Cols: uint16(wantCols), Rows: uint16(wantRows)}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 5*time.Second, "the block to follow the early resize (attempt "+strconv.Itoa(i)+")", func() bool {
			cols, rows, _ := blockSize(t, s, b)
			return cols == wantCols && rows == wantRows
		})
		p.waitOutput("EARLY")
		_ = p.cmd.Process.Signal(syscall.SIGTERM)
		p.waitExit(15 * time.Second)
		p.closeMaster()
	}
}

func TestAttachEndsWithAnErrorInsteadOfDroppingInputWhenAWriteFails(t *testing.T) {
	fake := startFakeControl(t, func(method string, _ json.RawMessage) (any, *apiError, bool) {
		if method == terminalPrefix+"write" {
			return nil, &apiError{Code: "internal", Message: "boom"}, false
		}
		return map[string]any{}, nil, false
	})
	c, ctx := fake.dial(t)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	a := &attachSession{c: c, ref: blockRef{Session: "session:s", Block: "block:b"}, cancel: cancel}
	in := &inputPump{chunks: make(chan []byte)}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		a.pumpInput(ctx, cancel, in)
	}()
	in.chunks <- []byte("first")
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("a failed write did not end the attach")
	}
	var ce *cliError
	if cause := context.Cause(ctx); !errors.As(cause, &ce) || ce.Code != "input_failed" || ce.Exit != exitFailure {
		t.Fatalf("cause %v", context.Cause(ctx))
	}
	<-finished
	if got := fake.seen(terminalPrefix + "write"); got != 1 {
		t.Fatalf("%d writes reached the server", got)
	}
}
