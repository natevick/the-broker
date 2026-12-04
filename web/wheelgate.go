package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

const (
	wheelProbeTimeout = 1500 * time.Millisecond
	wheelCacheTTL     = time.Second
	wheelRecheck      = 2 * time.Second
	wheelClaudeName   = "claude"
)

func (h *Herdr) ForegroundNames(ctx context.Context, machine, pane string) ([]string, error) {
	if pane == "" || h.checked(machine, pane) != nil {
		return nil, errors.New("invalid pane")
	}
	raw, _, err := h.exec(ctx, wheelProbeTimeout, machine, "pane", "process-info", "--pane", pane)
	if err != nil {
		return nil, err
	}
	var info struct {
		Result struct {
			Info struct {
				Processes []struct {
					Name string `json:"name"`
				} `json:"foreground_processes"`
			} `json:"process_info"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &info) != nil {
		return nil, errors.New("unreadable process info")
	}
	names := make([]string, 0, len(info.Result.Info.Processes))
	for _, p := range info.Result.Info.Processes {
		names = append(names, p.Name)
	}
	return names, nil
}

func onlyClaude(names []string) bool {
	if len(names) == 0 {
		return false
	}
	for _, n := range names {
		if n != wheelClaudeName {
			return false
		}
	}
	return true
}

type fgEntry struct {
	mu sync.Mutex
	at time.Time
	ok bool
}

type fgProbe struct {
	herdr   *Herdr
	ttl     time.Duration
	mu      sync.Mutex
	entries map[attachKey]*fgEntry
}

func newFgProbe(h *Herdr, ttl time.Duration) *fgProbe {
	return &fgProbe{herdr: h, ttl: ttl, entries: map[attachKey]*fgEntry{}}
}

func (p *fgProbe) entry(key attachKey) *fgEntry {
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.entries[key]
	if e == nil {
		e = &fgEntry{}
		p.entries[key] = e
	}
	return e
}

func (p *fgProbe) claudeOnly(ctx context.Context, key attachKey) bool {
	if p == nil || p.herdr == nil {
		return false
	}
	e := p.entry(key)
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.at.IsZero() && time.Since(e.at) < p.ttl {
		return e.ok
	}
	names, err := p.herdr.ForegroundNames(ctx, key.machine, key.pane)
	ok := err == nil && onlyClaude(names)
	if ctx.Err() != nil {
		return false
	}
	e.at, e.ok = time.Now(), ok
	return ok
}

type wheelGate struct {
	always  bool
	allowed atomic.Bool
	checked atomic.Int64
	kick    chan struct{}
	stale   time.Duration
}

func newWheelGate(always, initial bool, stale time.Duration) *wheelGate {
	g := &wheelGate{always: always, kick: make(chan struct{}, 1), stale: stale}
	g.allowed.Store(initial)
	g.checked.Store(time.Now().UnixNano())
	return g
}

func (g *wheelGate) allow() bool {
	if g.always {
		return true
	}
	if time.Since(time.Unix(0, g.checked.Load())) > g.stale {
		select {
		case g.kick <- struct{}{}:
		default:
		}
		return false
	}
	return g.allowed.Load()
}

func (a *App) watchWheel(ctx context.Context, conn *websocket.Conn, key attachKey, g *wheelGate) {
	every := time.NewTicker(a.wheelEvery)
	defer every.Stop()
	for {
		ok := a.fg.claudeOnly(ctx, key)
		if ctx.Err() != nil {
			return
		}
		g.checked.Store(time.Now().UnixNano())
		if g.allowed.Swap(ok) != ok {
			a.tellWheel(ctx, conn, ok)
		}
		select {
		case <-ctx.Done():
			return
		case <-every.C:
		case <-g.kick:
		}
	}
}

func (a *App) tellWheel(ctx context.Context, conn *websocket.Conn, ok bool) {
	writeCtx, cancel := context.WithTimeout(ctx, termWriteWait)
	defer cancel()
	_ = conn.Write(writeCtx, websocket.MessageText, []byte(fmt.Sprintf(`{"t":"wheel","ok":%t}`, ok)))
}
