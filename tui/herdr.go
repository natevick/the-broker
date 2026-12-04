package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const herdrTimeout = 2 * time.Second

type herdr struct {
	bin, pane string
	seq       int64
	last      string
	noted     bool
	jobs      chan []string
	done      chan struct{}
	failed    atomic.Bool
	startWait time.Duration
	lastMove  chan struct{}
}

const rexAdapter = "broker-rex"

func inRex() bool {
	return os.Getenv("HERDR_ENV") != "1" && os.Getenv("REX_BLOCK") != ""
}

func safeAdapter(path string, uid int) (string, bool) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false
	}
	file, err := os.Stat(resolved)
	if err != nil || !file.Mode().IsRegular() || file.Mode().Perm()&0o111 == 0 || !trustedEntry(file, uid) {
		return "", false
	}
	dir, err := os.Stat(filepath.Dir(resolved))
	if err != nil || !dir.IsDir() || !trustedEntry(dir, uid) {
		return "", false
	}
	return resolved, true
}

func trustedEntry(info os.FileInfo, uid int) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.Mode().Perm()&0o022 == 0 && (stat.Uid == 0 || int(stat.Uid) == uid)
}

func rexBin() string {
	uid := os.Getuid()
	if bin := os.Getenv("BROKER_REX_BIN"); bin != "" {
		resolved, _ := safeAdapter(bin, uid)
		return resolved
	}
	if exe, err := os.Executable(); err == nil {
		if resolved, ok := safeAdapter(filepath.Join(filepath.Dir(exe), rexAdapter), uid); ok {
			return resolved
		}
	}
	if onPath, err := exec.LookPath(rexAdapter); err == nil {
		if resolved, ok := safeAdapter(onPath, uid); ok {
			return resolved
		}
	}
	return ""
}

func sessionsBin() string {
	if inRex() {
		return rexBin()
	}
	return os.Getenv("HERDR_BIN_PATH")
}

func newSessions() herdrSessions {
	if inRex() && sessionsBin() == "" {
		return herdrSessions{run: func(...string) ([]byte, error) {
			return nil, errors.New("broker-rex was not found, or it or its directory is writable by others or owned by someone else")
		}}
	}
	return herdrSessions{bin: sessionsBin()}
}

func newHerdr() *herdr {
	bin, pane := os.Getenv("HERDR_BIN_PATH"), os.Getenv("HERDR_PANE_ID")
	switch {
	case inRex():
		bin, pane = rexBin(), os.Getenv("REX_BLOCK")
		if bin == "" {
			return nil
		}
	case os.Getenv("HERDR_ENV") != "1" || bin == "" || pane == "":
		return nil
	}
	h := &herdr{bin: bin, pane: pane, seq: time.Now().UnixMilli(), jobs: make(chan []string, 64), done: make(chan struct{}), startWait: overlayStartWait}
	go h.run()
	return h
}

func (h *herdr) run() {
	defer close(h.done)
	for args := range h.jobs {
		ctx, cancel := context.WithTimeout(context.Background(), herdrTimeout)
		cmd := exec.CommandContext(ctx, h.bin, args...)
		cmd.WaitDelay = time.Second
		if cmd.Run() != nil {
			h.failed.Store(true)
		}
		cancel()
	}
}

func (h *herdr) send(sub string, extra ...string) {
	h.seq++
	args := []string{"pane", sub, h.pane, "--seq", strconv.FormatInt(h.seq, 10), "--source", "the-broker-approve", "--agent", "broker-approve"}
	select {
	case h.jobs <- append(args, extra...):
	default:
		h.failed.Store(true)
	}
}

func (h *herdr) sync(reqs []event) {
	if h == nil {
		return
	}
	extra := []string{"--state", "idle"}
	if n := len(reqs); n > 0 {
		newest := reqs[n-1]
		msg := fmt.Sprintf("%d pending · %s ⚷%s", n, cleanLine(newest.Context), cleanLine(newest.Profile))
		extra = []string{"--state", "blocked", "--message", strings.TrimSpace(msg)}
	}
	if key := strings.Join(extra, "\x00"); key != h.last {
		h.last = key
		h.send("report-agent", extra...)
	}
}

func (h *herdr) release() {
	if h != nil {
		h.send("release-agent")
	}
}

func (h *herdr) close() {
	if h == nil {
		return
	}
	close(h.jobs)
	select {
	case <-h.done:
	case <-time.After(herdrTimeout + time.Second):
	}
}

func (h *herdr) takeFailure() bool {
	if h == nil || h.noted || !h.failed.Load() {
		return false
	}
	h.noted = true
	return true
}
