package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	listBudget   = 2500 * time.Millisecond
	listParallel = 16
)

func init() {
	register("agent list", commandSpec{remote: true, budget: fixedBudget(listBudget), caller: 3 * time.Second, run: runAgentList})
	register("workspace list", commandSpec{remote: true, budget: fixedBudget(listBudget), caller: 3 * time.Second, run: runWorkspaceList})
	register("machine list", commandSpec{run: runMachineList})
}

type agentRow struct {
	Agent                 string `json:"agent"`
	AgentStatus           string `json:"agent_status"`
	Cwd                   string `json:"cwd"`
	Focused               bool   `json:"focused"`
	ForegroundCwd         string `json:"foreground_cwd"`
	PaneID                string `json:"pane_id"`
	TabID                 string `json:"tab_id"`
	TerminalTitle         string `json:"terminal_title"`
	TerminalTitleStripped string `json:"terminal_title_stripped"`
	WorkspaceID           string `json:"workspace_id"`
}

type viewBlock struct {
	Creator   string `json:"creator_name"`
	Flavor    string `json:"flavor"`
	BlockID   string `json:"block_id"`
	WindowID  string
	Focused   bool
	SessionID string
}

type sessionView struct {
	ActiveWindowID string `json:"active_window_id"`
	Windows        []struct {
		WindowID       string `json:"window_id"`
		FocusedBlockID string `json:"focused_block_id"`
		Layers         []struct {
			Blocks []viewBlock `json:"blocks"`
		} `json:"layers"`
	} `json:"windows"`
}

func (v sessionView) terminalBlocks(session string) []viewBlock {
	var out []viewBlock
	for _, w := range v.Windows {
		for _, l := range w.Layers {
			for _, b := range l.Blocks {
				if b.Creator != terminalCreator && b.Flavor != terminalFlavor {
					continue
				}
				b.WindowID, b.SessionID = w.WindowID, session
				b.Focused = v.ActiveWindowID == w.WindowID && w.FocusedBlockID == b.BlockID
				out = append(out, b)
			}
		}
	}
	return out
}

type blockSnapshot struct {
	Foreground *processInfo
	Child      *processInfo
	Records    []statusRecord
	Title      string
}

func (c *Client) snapshotBlock(ctx context.Context, session, block string) (blockSnapshot, error) {
	var snap blockSnapshot
	var proc struct {
		Foreground *processInfo `json:"foreground"`
		Child      *processInfo `json:"child"`
	}
	if err := c.Terminal(ctx, session, block, "process", nil, &proc); err != nil {
		return snap, err
	}
	snap.Foreground, snap.Child = proc.Foreground, proc.Child
	var status struct {
		Records []statusRecord `json:"records"`
	}
	if err := c.Terminal(ctx, session, block, "program_status", nil, &status); err != nil {
		return snap, err
	}
	snap.Records = status.Records
	var title struct {
		Title string `json:"title"`
	}
	if err := c.Terminal(ctx, session, block, "title", nil, &title); err == nil {
		snap.Title = title.Title
	}
	return snap, nil
}

func runAgentList(ctx context.Context, args []string, io streams) error {
	if _, err := parseArgs(args, nil, 0); err != nil {
		return err
	}
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	var attached struct {
		Sessions []sessionInfo `json:"sessions"`
	}
	if err := c.Call(ctx, "session.attach_all", map[string]string{"event_scope": "session"}, &attached); err != nil {
		return err
	}
	perSession := make([][]viewBlock, len(attached.Sessions))
	viewErrs := make([]error, len(attached.Sessions))
	parallel(listParallel, attached.Sessions, func(i int, s sessionInfo) {
		var view sessionView
		if err := c.Call(ctx, "session.view", map[string]string{"session_id": s.ID}, &view); err != nil {
			viewErrs[i] = err
			return
		}
		perSession[i] = view.terminalBlocks(s.ID)
	})
	if err := listFailure(ctx, viewErrs); err != nil {
		return err
	}
	var blocks []viewBlock
	for _, b := range perSession {
		blocks = append(blocks, b...)
	}
	rows := make([]*agentRow, len(blocks))
	snapErrs := make([]error, len(blocks))
	parallel(listParallel, blocks, func(i int, b viewBlock) {
		snap, err := c.snapshotBlock(ctx, b.SessionID, b.BlockID)
		if err != nil {
			snapErrs[i] = err
			return
		}
		view, ok := detectAgent(snap.Foreground, snap.Records)
		if !ok || !validPrefixedID(b.BlockID, "block") {
			return
		}
		row := &agentRow{
			Agent: view.Kind, AgentStatus: view.Status, Focused: b.Focused, PaneID: b.BlockID,
			TabID: b.WindowID, WorkspaceID: b.SessionID,
			TerminalTitle: cleanText(snap.Title), TerminalTitleStripped: stripTitleGlyph(snap.Title),
		}
		if snap.Child != nil {
			row.Cwd = snap.Child.Cwd
		}
		if snap.Foreground != nil {
			row.ForegroundCwd = snap.Foreground.Cwd
		}
		rows[i] = row
	})
	if err := listFailure(ctx, snapErrs); err != nil {
		return err
	}
	agents := []*agentRow{}
	for _, r := range rows {
		if r != nil {
			agents = append(agents, r)
		}
	}
	return emit(io.stdout, map[string]any{"id": "cli:agent:list", "result": map[string]any{"agents": agents, "type": "agent_list"}})
}

func listFailure(ctx context.Context, errs []error) error {
	if ctx.Err() != nil {
		return failf("list_timeout", "the rex server did not answer the listing in time")
	}
	for _, err := range errs {
		if err != nil && !isAPICode(err, "not_found", "session_not_found") {
			return err
		}
	}
	return nil
}

func runWorkspaceList(ctx context.Context, args []string, io streams) error {
	if _, err := parseArgs(args, nil, 0); err != nil {
		return err
	}
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	sessions, err := c.listSessions(ctx)
	if err != nil {
		return err
	}
	type workspace struct {
		Label       string `json:"label"`
		Number      int    `json:"number"`
		WorkspaceID string `json:"workspace_id"`
	}
	list := make([]workspace, 0, len(sessions))
	for i, s := range sessions {
		list = append(list, workspace{Label: cleanText(s.Label), Number: i + 1, WorkspaceID: s.ID})
	}
	return emit(io.stdout, map[string]any{"id": "cli:workspace:list", "result": map[string]any{"type": "workspace_list", "workspaces": list}})
}

func runMachineList(ctx context.Context, args []string, io streams) error {
	p, err := parseArgs(args, map[string]flagKind{"json": flagBool}, 0)
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	type machine struct {
		ID       string `json:"id"`
		Label    string `json:"label"`
		Target   string `json:"target"`
		Session  string `json:"session"`
		Enabled  bool   `json:"enabled"`
		Selected bool   `json:"selected"`
	}
	machines := []machine{}
	for _, name := range cfg.machineNames() {
		machines = append(machines, machine{ID: name, Label: name, Target: cfg.Machines[name].SSH, Session: "default", Enabled: true})
	}
	if !p.Has("json") {
		for _, m := range machines {
			fmt.Fprintf(io.stdout, "%s\t%s\n", m.Label, m.Target)
		}
		return nil
	}
	raw, err := json.MarshalIndent(machines, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(io.stdout, "%s\n", strings.TrimSpace(string(raw)))
	return err
}
