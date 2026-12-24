//go:build rexlive

package main

import (
	"bytes"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

type attachedPTY struct {
	t    *testing.T
	cmd  *exec.Cmd
	proc *ptyProc
	mu   sync.Mutex
	out  bytes.Buffer
}

func attachShell(t *testing.T, h *Herdr, pane string, cols, rows uint16) *attachedPTY {
	t.Helper()
	cmd, err := h.AttachCmd("", pane)
	if err != nil {
		t.Fatal(err)
	}
	return attachCmd(t, cmd, cols, rows)
}

func attachCmd(t *testing.T, cmd *exec.Cmd, cols, rows uint16) *attachedPTY {
	t.Helper()
	proc, err := startPTY(cmd, cols, rows)
	if err != nil {
		t.Fatal(err)
	}
	a := &attachedPTY{t: t, cmd: cmd, proc: proc}
	t.Cleanup(proc.Stop)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := proc.master.Read(buf)
			a.mu.Lock()
			a.out.Write(buf[:n])
			a.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return a
}

func (a *attachedPTY) output() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.out.String()
}

func (a *attachedPTY) wait(want string) {
	a.t.Helper()
	waitRex(a.t, "attach output to contain "+want, func() bool { return strings.Contains(a.output(), want) })
}

func (a *attachedPTY) write(data string) {
	a.t.Helper()
	if _, err := a.proc.master.Write([]byte(data)); err != nil {
		a.t.Fatal(err)
	}
}

func (a *attachedPTY) exited(within time.Duration) bool {
	select {
	case <-a.proc.exited:
		return true
	case <-time.After(within):
		return false
	}
}

func wheelFrame(t *testing.T, dir string, n int) string {
	t.Helper()
	frame := `{"t":"wheel","dir":"` + dir + `","n":` + string(rune('0'+n)) + `}`
	raw, ok := parseWheel([]byte(frame))
	if !ok {
		t.Fatalf("parseWheel refused %s", frame)
	}
	return string(raw)
}

func TestRexLiveAttachPaintsTheScreenThenStreamsLiveOutputAndTruecolour(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	shell := r.newShell(h, "paint", t.TempDir())
	r.send(shell, "echo BEFORE-$((6*7))\r")
	waitRex(t, "the shell to answer", func() bool { return strings.Contains(r.capture(shell), "BEFORE-42") })

	a := attachShell(t, h, shell, 100, 30)
	a.wait("BEFORE-42")
	r.send(shell, "printf '\\033[38;2;10;20;30mT\\033[0m LIVE-%s\\n' $((20+22))\r")
	a.wait("LIVE-42")
	if out := a.output(); !strings.Contains(out, "38;2;10;20;30mT") {
		t.Fatalf("truecolour did not pass through unchanged: %q", out)
	}
}

func TestRexLiveAttachTypedInputReachesTheBlockIncludingMultiByteCharacters(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	shell := r.newShell(h, "typing", t.TempDir())
	a := attachShell(t, h, shell, 100, 30)
	a.wait("$ ")

	a.write("echo héllo 日本 | od -An -tx1 | tr -s ' '\r")
	a.wait("68 c3 a9 6c 6c 6f 20 e6 97 a5 e6 9c ac 0a")

	a.write("echo ab\xe6\x97")
	time.Sleep(60 * time.Millisecond)
	a.write("\xa5cd | od -An -tx1 | tr -s ' '\r")
	a.wait("61 62 e6 97 a5 63 64 0a")
}

func TestRexLiveAttachResizeReachesTheBlock(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	shell := r.newShell(h, "resize", t.TempDir())
	a := attachShell(t, h, shell, 100, 30)
	a.wait("$ ")
	a.write("stty size | sed s/^/SZ1:/\r")
	a.wait("SZ1:30 100")

	if err := a.proc.Resize(132, 43); err != nil {
		t.Fatal(err)
	}
	waitRex(t, "the block to follow the pty size", func() bool {
		a.write("stty size | sed s/^/SZ2:/\r")
		time.Sleep(150 * time.Millisecond)
		return strings.Contains(a.output(), "SZ2:43 132")
	})
}

func TestRexLiveAttachWheelBytesFromParseWheelFollowTheBlocksMouseMode(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	shell := r.newShell(h, "wheel", t.TempDir())
	a := attachShell(t, h, shell, 100, 30)
	a.wait("$ ")

	a.write("printf '\\033[?1000h\\033[?1006h'; stty raw -echo; echo TRACKING-$((1+1)); dd bs=1 count=20 2>/dev/null | od -An -c; stty sane\r")
	a.wait("TRACKING-2")
	a.write(wheelFrame(t, "up", 1) + wheelFrame(t, "down", 1))
	waitRex(t, "the wheel reports to reach a mouse-tracking program", func() bool {
		return strings.Contains(strings.Join(strings.Fields(a.output()), ""), `033[<64;1;1M033[<65;1;1M`)
	})
}

func TestRexLiveAttachWheelIsIgnoredWhenTheBlockHasNoMouseModeSoTheBrowserOwnsScrollback(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	shell := r.newShell(h, "nowheel", t.TempDir())
	a := attachShell(t, h, shell, 100, 30)
	a.wait("$ ")

	a.write("stty raw -echo; echo PLAIN-$((2+3)); dd bs=1 count=1 2>/dev/null | od -An -c; stty sane\r")
	a.wait("PLAIN-5")
	mark := len(a.output())
	a.write(wheelFrame(t, "up", 3))
	time.Sleep(400 * time.Millisecond)
	a.write("Z")
	waitRex(t, "the first byte the program reads", func() bool { return strings.Contains(a.output()[mark:], "Z") })
	if after := a.output()[mark:]; strings.Contains(after, "033") || strings.Contains(after, "[<6") {
		t.Fatalf("a wheel report reached a program that did not ask for the mouse: %q", after)
	}
}

func TestRexLiveAttachEndsWhenTheProgramExitsAndWhenThePtyIsStopped(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	shell := r.newShell(h, "exit", t.TempDir())
	a := attachShell(t, h, shell, 100, 30)
	a.wait("$ ")
	a.write("exit\r")
	if !a.exited(10 * time.Second) {
		t.Fatalf("the attach outlived the block's program: %q", a.output())
	}
	if code := a.cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("exit status %d after the program exited", code)
	}

	second := r.newShell(h, "stopped", t.TempDir())
	b := attachShell(t, h, second, 100, 30)
	b.wait("$ ")
	start := time.Now()
	b.proc.Stop()
	if took := time.Since(start); took > time.Second {
		t.Fatalf("the attach needed %s to stop: it ignored SIGHUP/SIGTERM and was killed", took)
	}
	if b.cmd.ProcessState.ExitCode() == -1 {
		t.Fatal("the attach was killed by a signal instead of exiting cleanly")
	}
}

func TestRexLiveAttachGivesTheBlocksSizeBackOnLeave(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	shell := r.newShell(h, "owner", t.TempDir())
	a := attachShell(t, h, shell, 90, 25)
	a.wait("$ ")
	waitRex(t, "the attach to own the block", func() bool { return r.blockOwner(shell) != "" })
	a.proc.Stop()
	waitRex(t, "the block to have no owner again", func() bool { return r.blockOwner(shell) == "" })
}
