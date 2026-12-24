package main

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	createBudget       = 12 * time.Second
	createCwdWait      = 5 * time.Second
	startDefaultMs     = 30000
	startMaxMs         = 300000
	startMargin        = 10 * time.Second
	startPoll          = 200 * time.Millisecond
	startShellWait     = 5 * time.Second
	startSilentGrace   = 3 * time.Second
	startNotSeenGrace  = 2 * time.Second
	labelMax           = 128
	nameMax            = 128
	promptBudget       = 12 * time.Second
	promptMaxBytes     = 256 << 10
	promptPasteSettle  = 120 * time.Millisecond
	agentBlockedDetail = 200
)

var beforeEnter func()

func init() {
	register("workspace create", commandSpec{remote: true, budget: fixedBudget(createBudget), caller: 15 * time.Second, run: runWorkspaceCreate})
	register("agent start", commandSpec{remote: true, budget: startBudget, caller: 75 * time.Second, run: runAgentStart})
	register("agent prompt", commandSpec{remote: true, budget: fixedBudget(promptBudget), caller: 15 * time.Second, run: runAgentPrompt})
}

func startBudget(args []string) time.Duration {
	ms := startDefaultMs
	for i, a := range args {
		if a == "--timeout" && i+1 < len(args) {
			if n, err := strconv.Atoi(args[i+1]); err == nil && n > 0 {
				ms = min(n, startMaxMs)
			}
		}
	}
	return time.Duration(ms)*time.Millisecond + startMargin
}

func singleLine(s string, max int) string {
	r := []rune(strings.TrimSpace(cleanText(s)))
	if len(r) > max {
		r = r[:max]
	}
	return string(r)
}

func runWorkspaceCreate(ctx context.Context, args []string, io streams) error {
	p, err := parseArgs(args, map[string]flagKind{"cwd": flagValue, "label": flagValue, "focus": flagBool, "no-focus": flagBool}, 0)
	if err != nil {
		return err
	}
	if p.Has("focus") && p.Has("no-focus") {
		return usagef("--focus and --no-focus conflict")
	}
	cwd := p.Value("cwd")
	if cwd != "" && (cleanText(cwd) != cwd || !filepath.IsAbs(cwd)) {
		return usagef("--cwd must be an absolute path without control characters")
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	options := map[string]any{"cwd": cwd}
	if cfg.Shell != "" {
		options["shell"] = cfg.Shell
	}
	create := map[string]any{"initial_windows": []any{map[string]any{"layout": map[string]any{"block": map[string]any{"flavor": terminalFlavor, "options": options}}}}}
	label := singleLine(p.Value("label"), labelMax)
	if label != "" {
		create["label"] = label
	}
	var created struct {
		SessionID      string `json:"session_id"`
		InitialWindows []struct {
			WindowID string   `json:"window_id"`
			BlockIDs []string `json:"block_ids"`
		} `json:"initial_windows"`
	}
	if err := c.Call(ctx, "session.create", create, &created); err != nil {
		return err
	}
	if len(created.InitialWindows) != 1 || len(created.InitialWindows[0].BlockIDs) != 1 {
		c.destroySession(created.SessionID)
		return failf("create_failed", "rex created a workspace without a terminal")
	}
	ref := blockRef{Session: created.SessionID, Window: created.InitialWindows[0].WindowID, Block: created.InitialWindows[0].BlockIDs[0]}
	actual, err := c.shellCwd(ctx, ref, cwd)
	if err != nil {
		c.destroySession(created.SessionID)
		return err
	}
	if !p.Has("no-focus") {
		_, _ = c.focusBlock(ctx, ref, "")
	}
	return emit(io.stdout, map[string]any{"id": "cli:workspace:create", "result": map[string]any{
		"type":      "workspace_created",
		"workspace": map[string]string{"workspace_id": ref.Session, "label": label},
		"root_pane": map[string]string{"pane_id": ref.Block, "cwd": actual, "workspace_id": ref.Session, "tab_id": ref.Window},
	}})
}

func (c *Client) destroySession(session string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = c.Call(ctx, "session.destroy", map[string]string{"session_id": session}, nil)
}

func (c *Client) shellCwd(ctx context.Context, ref blockRef, requested string) (string, error) {
	if err := c.attachAll(ctx); err != nil {
		return "", err
	}
	deadline := time.Now().Add(createCwdWait)
	for {
		var proc struct {
			Child      *processInfo `json:"child"`
			Foreground *processInfo `json:"foreground"`
		}
		err := c.Terminal(ctx, ref.Session, ref.Block, "process", nil, &proc)
		if cwd := paneCwd(proc.Child, proc.Foreground); err == nil && cwd != "" {
			return reportedCwd(cwd, requested), nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return "", failf("shell_not_started", "the new terminal's shell did not start")
		}
		sleepCtx(ctx, 50*time.Millisecond)
	}
}

func reportedCwd(actual, requested string) string {
	if requested == "" {
		return actual
	}
	if resolved, err := filepath.EvalSymlinks(requested); err == nil && resolved == actual {
		return filepath.Clean(requested)
	}
	return actual
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

func runAgentStart(ctx context.Context, args []string, io streams) error {
	p, err := parseArgs(args, map[string]flagKind{"kind": flagValue, "pane": flagValue, "timeout": flagValue}, 1)
	if err != nil {
		return err
	}
	name := p.Positional[0]
	if name == "" || len([]rune(name)) > nameMax || cleanText(name) != name || strings.HasPrefix(name, "-") {
		return usagef("invalid agent name")
	}
	pane := p.Value("pane")
	if !validPrefixedID(pane, "block") {
		return usagef("--pane must be a valid pane id")
	}
	timeoutMs := startDefaultMs
	if raw := p.Value("timeout"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > startMaxMs {
			return usagef("--timeout must be 1..%d milliseconds", startMaxMs)
		}
		timeoutMs = n
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	kind := p.Value("kind")
	command, ok := cfg.agentCommand(kind)
	if !ok || !validAgentKind(kind) {
		return usagef("--kind %q is not a supported agent kind", cleanText(kind))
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
	if err := c.Call(ctx, "session.set_block_label", map[string]string{"session_id": ref.Session, "block_id": ref.Block, "label": name}, nil); err != nil {
		return err
	}
	w := &agentWaiter{c: c, ref: ref, kind: kind, timeout: time.Duration(timeoutMs) * time.Millisecond}
	if err := w.launch(ctx, command); err != nil {
		return err
	}
	if err := w.waitReady(ctx); err != nil {
		return err
	}
	return emit(io.stdout, map[string]any{"id": "cli:agent:start", "result": map[string]any{"type": "agent_started", "pane_id": ref.Block, "agent": kind}})
}

func validAgentKind(kind string) bool {
	if kind == "" || len(kind) > 32 {
		return false
	}
	for _, r := range kind {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

type agentWaiter struct {
	c          *Client
	ref        blockRef
	kind       string
	timeout    time.Duration
	lastScreen time.Duration
}

func (w *agentWaiter) launch(ctx context.Context, command string) error {
	deadline := time.Now().Add(min(w.timeout, startShellWait))
	for {
		snap, err := w.c.snapshotBlock(ctx, w.ref.Session, w.ref.Block)
		if err != nil {
			return mapBlockError(err)
		}
		if w.isAgent(snap) {
			return nil
		}
		if atShell(snap) {
			break
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return failf("pane_busy", "the pane is not at an interactive shell prompt")
		}
		sleepCtx(ctx, startPoll)
	}
	return mapBlockError(w.c.Terminal(ctx, w.ref.Session, w.ref.Block, "write", map[string]string{"data": "\x15" + command + "\r"}, nil))
}

func mapBlockError(err error) error {
	if isAPICode(err, "not_found") {
		return failf("pane_not_found", "pane not found")
	}
	return err
}

func atShell(s blockSnapshot) bool {
	if s.Child == nil || s.Foreground == nil {
		return false
	}
	if s.Child.PID == s.Foreground.PID {
		return isShell(s.Child.label())
	}
	return isLoginShellOf(s.Foreground, s.Child)
}

func isLoginShellOf(shell, wrapper *processInfo) bool {
	return wrapper.label() == "login" && strings.HasPrefix(shell.Argv0, "-") && isShell(shell.label()) && parentPID(shell.PID) == wrapper.PID
}

func (w *agentWaiter) isAgent(s blockSnapshot) bool {
	return s.Foreground != nil && kindFromProcess(s.Foreground) == w.kind
}

func (w *agentWaiter) waitReady(ctx context.Context) error {
	began := time.Now()
	deadline := began.Add(w.timeout)
	var seenAt time.Time
	seenAgent := false
	last := "not started"
	for {
		snap, err := w.c.snapshotBlock(ctx, w.ref.Session, w.ref.Block)
		if err != nil {
			return mapBlockError(err)
		}
		switch {
		case w.isAgent(snap):
			if !seenAgent {
				seenAgent, seenAt = true, time.Now()
			}
			records := ownedRecords(snap.Foreground, snap.Records)
			status := aggregateStatus(records)
			last = "agent " + status
			switch {
			case status == "blocked":
				return failf("agent_blocked", "%s is waiting on the user%s", w.kind, blockedDetail(records))
			case (status == "idle" || status == "done") && !anyInError(records):
				return nil
			case status == "idle" || status == "done":
				last = "agent error"
			case len(records) == 0:
				if reason := w.silentVerdict(ctx, seenAt); reason != "" {
					return w.silentResult(reason)
				}
			}
		case seenAgent && atShell(snap):
			return failf("agent_exited", "%s exited before it was ready", w.kind)
		case !seenAgent && atShell(snap) && time.Since(began) >= startNotSeenGrace:
			return failf("agent_not_started", "%s never started: the shell is back at its prompt (is %q installed and on PATH?)", w.kind, w.kind)
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return failf("agent_not_ready", "%s was not ready after %d ms (%s)", w.kind, w.timeout.Milliseconds(), last)
		}
		sleepCtx(ctx, startPoll)
	}
}

const (
	silentReady   = "ready"
	screenSettle  = 700 * time.Millisecond
	screenRecheck = 500 * time.Millisecond
)

func (w *agentWaiter) silentVerdict(ctx context.Context, seenAt time.Time) string {
	since := time.Since(seenAt)
	if since < screenSettle {
		return ""
	}
	if since-w.lastScreen >= screenRecheck || w.lastScreen == 0 {
		w.lastScreen = since
		if reason := w.c.blockedScreenReason(ctx, w.ref); reason != "" {
			return reason
		}
	}
	if !hasNativeStatus(w.kind) && since >= startSilentGrace {
		return silentReady
	}
	return ""
}

func (w *agentWaiter) silentResult(reason string) error {
	if reason == silentReady {
		return nil
	}
	return failf("agent_blocked", "%s appears to be waiting on the user (the screen shows %q)", w.kind, reason)
}

func anyInError(records []statusRecord) bool {
	for _, r := range records {
		if r.State == "error" {
			return true
		}
	}
	return false
}

func blockedDetail(records []statusRecord) string {
	for _, r := range records {
		if r.State == "blocked" && r.Msg != "" {
			return ": " + singleLine(r.Msg, agentBlockedDetail)
		}
	}
	return ""
}

func runAgentPrompt(ctx context.Context, args []string, io streams) error {
	if len(args) == 3 && args[1] == "--" {
		args = []string{args[0], args[2]}
	}
	if len(args) != 2 {
		return usagef("usage: agent prompt <pane> <text>")
	}
	pane, text := args[0], args[1]
	if strings.HasPrefix(pane, "-") || !validPrefixedID(pane, "block") {
		return usagef("invalid pane id")
	}
	for _, flag := range []string{"--wait", "--until", "--timeout"} {
		if text == flag || strings.HasPrefix(text, flag+"=") {
			return usagef("option %s is not supported by broker-rex", flag)
		}
	}
	if text == "" || len(text) > promptMaxBytes || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return usagef("the prompt must be 1..%d bytes of valid UTF-8 without NUL", promptMaxBytes)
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
	snap, err := c.snapshotBlock(ctx, ref.Session, ref.Block)
	if err != nil {
		return mapBlockError(err)
	}
	if kindFromProcess(snap.Foreground) == "" {
		return failf("not_an_agent", "the pane does not host an agent; nothing was sent")
	}
	for _, r := range snap.Records {
		if r.State == "blocked" && (r.Owner == nil || snap.Foreground == nil || r.Owner.PID == snap.Foreground.PID) {
			return failf("agent_blocked", "the agent is waiting on the user; nothing was sent%s", blockedDetail([]statusRecord{r}))
		}
	}
	if len(snap.Records) == 0 {
		if reason := c.blockedScreenReason(ctx, ref); reason != "" {
			return failf("agent_blocked", "the agent appears to be waiting on the user (the screen shows %q); nothing was sent", reason)
		}
	}
	paste := map[string]any{"type": "paste", "payload": map[string]string{"text": text}}
	if err := c.blockEvent(ctx, ref, paste); err != nil {
		return mapBlockError(err)
	}
	sleepCtx(ctx, promptPasteSettle)
	if beforeEnter != nil {
		beforeEnter()
	}
	fresh, err := c.snapshotBlock(ctx, ref.Session, ref.Block)
	if err != nil {
		return mapBlockError(err)
	}
	if kindFromProcess(fresh.Foreground) == "" {
		clear := map[string]string{"data": strings.Repeat("\x15", strings.Count(text, "\n")+1)}
		_ = c.Terminal(ctx, ref.Session, ref.Block, "write", clear, nil)
		return failf("not_an_agent", "the agent left before the prompt was submitted; the pasted text was cleared and nothing was run")
	}
	enter := map[string]any{"type": "key", "payload": map[string]any{
		"key": "enter", "mods": "", "consumed_mods": "", "text": "\r", "unshifted_codepoint": 13, "composing": false, "action": "press",
	}}
	if err := c.blockEvent(ctx, ref, enter); err != nil {
		return mapBlockError(err)
	}
	return emit(io.stdout, map[string]any{"id": "cli:agent:prompt", "result": map[string]any{"type": "agent_prompted", "pane_id": ref.Block}})
}

func (c *Client) blockEvent(ctx context.Context, ref blockRef, event map[string]any) error {
	return c.Call(ctx, "block.event", map[string]any{"session_id": ref.Session, "block_id": ref.Block, "event": event}, nil)
}
