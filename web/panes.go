package main

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	panesFreshFor     = 2 * time.Second
	panesPollInterval = 5 * time.Second
	approvalTUIAgent  = "broker-approve"
)

type PaneSource interface {
	Machines() []string
	List(ctx context.Context, machine string) ([]PaneView, error)
}

type MachineError struct {
	Machine string `json:"machine"`
	Error   string `json:"error"`
}

type PanesSnapshot struct {
	Panes  []PaneView     `json:"panes"`
	Errors []MachineError `json:"errors"`
}

type Panes struct {
	src      PaneSource
	clock    func() time.Time
	log      *slog.Logger
	notify   func(ctx context.Context, id string)
	onRename func()

	refreshMu sync.Mutex
	mu        sync.Mutex
	snap      PanesSnapshot
	at        time.Time
	prev      map[string]string
	seeded    map[string]bool
	failing   map[string]bool
}

func newPanes(src PaneSource, clock func() time.Time, log *slog.Logger, notify func(context.Context, string)) *Panes {
	return &Panes{src: src, clock: clock, log: log, notify: notify, prev: map[string]string{}, seeded: map[string]bool{}, failing: map[string]bool{}}
}

func waitingID(pane string) string {
	return strings.NewReplacer(":", "-", ".", "-").Replace(pane)
}

func paneKey(machine, pane string) string { return machine + "\x00" + pane }

func (p *Panes) cached() (PanesSnapshot, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.snap, !p.at.IsZero() && p.clock().Sub(p.at) < panesFreshFor
}

func (p *Panes) Get(ctx context.Context) PanesSnapshot {
	if snap, fresh := p.cached(); fresh {
		return snap
	}
	return p.refresh(ctx)
}

func (p *Panes) Invalidate() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.at = time.Time{}
}

func (p *Panes) Has(ctx context.Context, machine, pane string) bool {
	return slices.ContainsFunc(p.Get(ctx).Panes, func(v PaneView) bool { return v.Machine == machine && v.Pane == pane })
}

func workspaceLabels(snap PanesSnapshot) string {
	var b strings.Builder
	for _, v := range snap.Panes {
		b.WriteString(v.Machine + "\x00" + v.Pane + "\x00" + v.Workspace + "\x01")
	}
	return b.String()
}

func (p *Panes) ClaimedPane(machines []string, pane string) (PaneView, bool) {
	p.mu.Lock()
	snap := p.snap
	p.mu.Unlock()
	var found PaneView
	matches := 0
	for _, v := range snap.Panes {
		if v.Pane == pane && slices.Contains(machines, v.Machine) {
			found = v
			matches++
		}
	}
	return found, matches == 1
}

func (p *Panes) ClaimedWorkspace(machines []string, pane string) string {
	v, ok := p.ClaimedPane(machines, pane)
	if !ok {
		return ""
	}
	return v.Workspace
}

func (p *Panes) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	p.refresh(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.refresh(ctx)
		}
	}
}

type listing struct {
	panes []PaneView
	err   error
}

func (p *Panes) refresh(ctx context.Context) PanesSnapshot {
	p.refreshMu.Lock()
	defer p.refreshMu.Unlock()
	if snap, fresh := p.cached(); fresh {
		return snap
	}
	machines := p.src.Machines()
	results := make([]listing, len(machines))
	var wg sync.WaitGroup
	for i, machine := range machines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i].panes, results[i].err = p.src.List(ctx, machine)
		}()
	}
	wg.Wait()

	snap := PanesSnapshot{Panes: []PaneView{}, Errors: []MachineError{}}
	next := map[string]string{}
	var woke []string
	p.mu.Lock()
	for i, machine := range machines {
		if err := results[i].err; err != nil {
			snap.Errors = append(snap.Errors, MachineError{Machine: machine, Error: cleanLine(err.Error())})
			if !p.failing[machine] {
				p.log.Warn("herdr listing failed", "machine", machine, "err", cleanLine(err.Error()))
			}
			p.failing[machine] = true
			for key, state := range p.prev {
				if strings.HasPrefix(key, machine+"\x00") {
					next[key] = state
				}
			}
			continue
		}
		p.failing[machine] = false
		for _, pane := range results[i].panes {
			key := paneKey(machine, pane.Pane)
			next[key] = pane.State
			snap.Panes = append(snap.Panes, pane)
			if p.seeded[machine] && pane.State == "blocked" && pane.Agent != approvalTUIAgent && p.prev[key] != "blocked" {
				woke = append(woke, pane.Pane)
			}
		}
		p.seeded[machine] = true
	}
	renamed := workspaceLabels(p.snap) != workspaceLabels(snap)
	p.prev = next
	p.snap = snap
	p.at = p.clock()
	p.mu.Unlock()
	if renamed && p.onRename != nil {
		p.onRename()
	}

	if p.notify != nil {
		for _, pane := range woke {
			go p.notify(context.WithoutCancel(ctx), waitingID(pane))
		}
	}
	return snap
}
