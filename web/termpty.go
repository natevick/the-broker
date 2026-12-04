package main

import (
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
)

const (
	termKillGrace = 2 * time.Second
	termReapWait  = 5 * time.Second
)

type ptyProc struct {
	master   *os.File
	pid      int
	exited   chan struct{}
	stopOnce sync.Once
}

func startPTY(cmd *exec.Cmd, cols, rows uint16) (*ptyProc, error) {
	master, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: rows, Cols: cols})
	if err != nil {
		return nil, err
	}
	p := &ptyProc{master: master, pid: cmd.Process.Pid, exited: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(p.exited)
	}()
	return p, nil
}

func (p *ptyProc) signalGroup(sig syscall.Signal) { _ = syscall.Kill(-p.pid, sig) }

func (p *ptyProc) Resize(cols, rows int) error {
	return pty.Setsize(p.master, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)})
}

func (p *ptyProc) Stop() {
	p.stopOnce.Do(func() {
		_ = p.master.Close()
		p.signalGroup(syscall.SIGTERM)
		select {
		case <-p.exited:
		case <-time.After(termKillGrace):
		}
		p.signalGroup(syscall.SIGKILL)
		select {
		case <-p.exited:
		case <-time.After(termReapWait):
		}
	})
}
