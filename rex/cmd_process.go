package main

import (
	"context"
	"path"
	"time"
)

const processInfoBudget = 1200 * time.Millisecond

func init() {
	register("pane process-info", commandSpec{remote: true, budget: fixedBudget(processInfoBudget), caller: 1500 * time.Millisecond, run: runProcessInfo})
}

func runProcessInfo(ctx context.Context, args []string, io streams) error {
	p, err := parseArgs(args, map[string]flagKind{"pane": flagValue}, 0)
	if err != nil {
		return err
	}
	pane := p.Value("pane")
	if pane == "" {
		return usagef("--pane is required")
	}
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	ref, err := c.resolveAttached(ctx, pane)
	if err != nil {
		return err
	}
	var proc struct {
		Child      *processInfo `json:"child"`
		Foreground *processInfo `json:"foreground"`
	}
	if err := c.Terminal(ctx, ref.Session, ref.Block, "process", nil, &proc); err != nil {
		if isAPICode(err, "not_found") {
			return failf("pane_not_found", "pane not found")
		}
		return err
	}
	type fgProcess struct {
		Argv    []string `json:"argv"`
		Cmdline string   `json:"cmdline"`
		Cwd     string   `json:"cwd"`
		Name    string   `json:"name"`
		PID     int      `json:"pid"`
	}
	info := map[string]any{"pane_id": ref.Block, "foreground_processes": []fgProcess{}}
	if proc.Child != nil {
		info["shell_pid"] = proc.Child.PID
	}
	if fg := proc.Foreground; fg != nil {
		argv0 := cleanText(path.Base(fg.Argv0))
		if fg.Argv0 == "" {
			argv0 = cleanText(fg.Name)
		}
		info["foreground_process_group_id"] = fg.PID
		info["foreground_processes"] = []fgProcess{{Argv: []string{argv0}, Cmdline: argv0, Cwd: fg.Cwd, Name: cleanText(fg.label()), PID: fg.PID}}
	}
	return emit(io.stdout, map[string]any{"id": "cli:pane:process_info", "result": map[string]any{"process_info": info, "type": "pane_process_info"}})
}
