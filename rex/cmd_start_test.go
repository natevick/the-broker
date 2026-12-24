package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type createReply struct {
	ID     string `json:"id"`
	Result struct {
		Type string `json:"type"`
		Root struct {
			Pane    string `json:"pane_id"`
			Cwd     string `json:"cwd"`
			Session string `json:"workspace_id"`
		} `json:"root_pane"`
	} `json:"result"`
}

func createWorkspace(t *testing.T, args ...string) (createReply, string, int) {
	t.Helper()
	out, errOut, code := runCLI(t, append([]string{"workspace", "create"}, args...)...)
	var reply createReply
	if code == 0 {
		decodeJSON(t, out, &reply)
	}
	return reply, errOut, code
}

func TestWorkspaceCreateReportsTheShellsRealCwd(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	s.writeConfig(t, map[string]any{"shell": "/bin/sh"})
	dir := t.TempDir()
	reply, errOut, code := createWorkspace(t, "--cwd", dir, "--label", "My Project", "--no-focus")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if reply.ID != "cli:workspace:create" || reply.Result.Root.Cwd != dir || !validPrefixedID(reply.Result.Root.Pane, "block") {
		t.Fatalf("unexpected reply %+v", reply)
	}
	out, _, _ := runCLI(t, "workspace", "list")
	if !strings.Contains(out, `"label":"My Project"`) {
		t.Fatalf("label missing: %s", out)
	}
}

func TestWorkspaceCreateReportsTheFallbackWhenTheDirectoryIsMissing(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	s.writeConfig(t, map[string]any{"shell": "/bin/sh"})
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	reply, errOut, code := createWorkspace(t, "--cwd", missing, "--label", "x", "--no-focus")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if reply.Result.Root.Cwd == missing || reply.Result.Root.Cwd != s.home {
		t.Fatalf("cwd %q must be the real fallback %q, not the requested path", reply.Result.Root.Cwd, s.home)
	}
}

func TestWorkspaceCreateKeepsTheRequestedPathWhenItIsASymlink(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	s.writeConfig(t, map[string]any{"shell": "/bin/sh"})
	base := t.TempDir()
	real := filepath.Join(base, "real")
	link := filepath.Join(base, "link")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	reply, errOut, code := createWorkspace(t, "--cwd", link, "--label", "sym", "--no-focus")
	if code != 0 || reply.Result.Root.Cwd != link {
		t.Fatalf("exit %d cwd %q (%s)", code, reply.Result.Root.Cwd, errOut)
	}
}

func TestWorkspaceCreateRejectsBadInput(t *testing.T) {
	for _, args := range [][]string{
		{"workspace", "create", "--cwd", "relative/path"},
		{"workspace", "create", "--cwd", "/tmp/x\ny"},
		{"workspace", "create", "--focus", "--no-focus"},
		{"workspace", "create", "--env", "A=b"},
	} {
		if _, _, code := runCLI(t, args...); code != exitUsage {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

func TestWorkspaceCreateFocusFlagsControlWhetherTheAppIsAsked(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	s.writeConfig(t, map[string]any{"shell": "/bin/sh"})
	app := s.startFakeApp(t, false)
	if _, errOut, code := createWorkspace(t, "--cwd", s.home, "--label", "quiet", "--no-focus"); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if got := app.performed(); len(got) != 0 {
		t.Fatalf("--no-focus must not steal the app's focus, got %v", got)
	}
	reply, errOut, code := createWorkspace(t, "--cwd", s.home, "--label", "loud", "--focus")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	got := app.performed()
	if len(got) != 1 || got[0].Action != "session.select" || got[0].BlockID != reply.Result.Root.Pane {
		t.Fatalf("expected one session.select for the new block, got %v", got)
	}
}

func TestAgentFocusSelectsTheSessionInAppsAndToleratesRefusal(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	b := s.newBlock(t, "focus-me", "")
	other := s.newBlock(t, "other", "")
	app := s.startFakeApp(t, false)
	out, errOut, code := runCLI(t, "agent", "focus", b.Block)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, b.Block) {
		t.Fatalf("reply %s", out)
	}
	got := app.performed()
	if len(got) != 1 || got[0].SessionID != b.Session || got[0].WindowID != b.Window {
		t.Fatalf("app asked %v, want session %s window %s", got, b.Session, b.Window)
	}
	_ = other
}

func TestAgentFocusAsksOnlyThePlatformItIsGiven(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	b := s.newBlock(t, "focus-mac", "")
	mac, phone := s.startFakeApp(t, false), s.startFakeAppOn(t, "ios", false)
	out, errOut, code := runCLI(t, "agent", "focus", b.Block, "--platform", "macos")
	if code != 0 || strings.Count(out, "client:") != 1 {
		t.Fatalf("exit %d: %s%s", code, out, errOut)
	}
	if len(mac.performed()) != 1 || len(phone.performed()) != 0 {
		t.Fatalf("mac %v phone %v", mac.performed(), phone.performed())
	}
	if _, errOut, code := runCLI(t, "agent", "focus", b.Block); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if len(mac.performed()) != 2 || len(phone.performed()) != 1 {
		t.Fatalf("with no platform every app is asked: mac %v phone %v", mac.performed(), phone.performed())
	}
}

func TestAgentFocusIgnoresAnAppThatRefuses(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	b := s.newBlock(t, "focus-refused", "")
	app := s.startFakeApp(t, true)
	if _, errOut, code := runCLI(t, "agent", "focus", b.Block); code != 0 {
		t.Fatalf("a refusal must not be an error: exit %d: %s", code, errOut)
	}
	if len(app.performed()) != 1 {
		t.Fatalf("the app was never asked: %v", app.performed())
	}
}

func TestAgentFocusWorksWithoutAnyApp(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	b := s.newBlock(t, "focus-solo", "")
	if _, errOut, code := runCLI(t, "agent", "focus", b.Block); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
}

func TestAgentBackAsksOnlyTheAppsThatSwitched(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	b := s.newBlock(t, "approver", "")
	switched, refused := s.startFakeApp(t, false), s.startFakeApp(t, true)
	out, errOut, code := runCLI(t, "agent", "focus", b.Block)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	var shown struct {
		Result struct {
			Apps []string `json:"apps"`
		} `json:"result"`
	}
	decodeJSON(t, out, &shown)
	if len(shown.Result.Apps) != 1 {
		t.Fatalf("apps %v", shown.Result.Apps)
	}
	if _, errOut, code := runCLI(t, "agent", "back", "--client", shown.Result.Apps[0]); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if got := switched.performed(); len(got) != 2 || got[1].Action != "client.navigate.back" {
		t.Fatalf("app asked %v", got)
	}
	if got := refused.performed(); len(got) != 1 {
		t.Fatalf("an app that never switched was sent back: %v", got)
	}
}

func TestAgentBackRefusesUnknownAppsAndBadIDs(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	app := s.startFakeApp(t, false)
	for _, args := range [][]string{{}, {"--client", "block:x"}, {"--client", "-x"}, {"extra"}} {
		if _, _, code := runCLI(t, append([]string{"agent", "back"}, args...)...); code != exitUsage {
			t.Errorf("%v: exit %d", args, code)
		}
	}
	if _, errOut, code := runCLI(t, "agent", "back", "--client", "client:01a22d96-6ef8-782b-bb35-cf08bc531371"); code != exitFailure || !strings.Contains(errOut, `"code":"no_app"`) {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if got := app.performed(); len(got) != 0 {
		t.Fatalf("asked %v", got)
	}
}

func TestAgentFocusMissingPane(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	_, errOut, code := runCLI(t, "agent", "focus", "block:01a1e2bb-ee7b-7a07-ad4f-7c214fa9060b")
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code != exitFailure || reply.Error.Code != "pane_not_found" {
		t.Fatalf("exit %d: %s", code, errOut)
	}
}

func fakeAgentConfig(s *rexServer, fake fakeAgentInstall, mode string, extra ...string) map[string]any {
	return map[string]any{"shell": "/bin/sh", "agent_commands": map[string]string{"claude": fake.command(mode, extra...)}}
}

func startAgent(t *testing.T, pane string, timeoutMs string) (stdout, stderr string, code int) {
	t.Helper()
	return runCLI(t, "agent", "start", "my-agent", "--kind", "claude", "--pane", pane, "--timeout", timeoutMs)
}

func TestAgentStartWaitsForReadinessAndLabelsTheBlock(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	s.writeConfig(t, fakeAgentConfig(s, fake, "slow", fakeAgentDelay+"=1500"))
	b := s.newBlock(t, "start-ok", "")
	began := time.Now()
	out, errOut, code := startAgent(t, b.Block, "20000")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if elapsed := time.Since(began); elapsed < 1500*time.Millisecond {
		t.Fatalf("returned after %v, before the agent reported idle", elapsed)
	}
	if !strings.Contains(out, `"agent":"claude"`) {
		t.Fatalf("reply %s", out)
	}
	row := agentFor(listAgents(t), b.Block)
	if row == nil || row["agent_status"] != "idle" {
		t.Fatalf("agent not idle after start: %v", row)
	}
	c, ctx := s.client(t)
	var list struct {
		Blocks []struct {
			ID    string `json:"block_id"`
			Label string `json:"label"`
		} `json:"blocks"`
	}
	if err := c.Call(ctx, "session.list_blocks", map[string]string{"session_id": b.Session}, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Blocks) != 1 || list.Blocks[0].Label != "my-agent" {
		t.Fatalf("block not labelled: %+v", list.Blocks)
	}
}

func TestAgentStartReportsAgentBlockedWithoutWaitingForTheTimeout(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	s.writeConfig(t, fakeAgentConfig(s, fake, "blocked"))
	b := s.newBlock(t, "start-blocked", "")
	began := time.Now()
	_, errOut, code := startAgent(t, b.Block, "30000")
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code != exitFailure || reply.Error.Code != "agent_blocked" {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if !strings.Contains(reply.Error.Message, "Do you trust the files") {
		t.Fatalf("message %q", reply.Error.Message)
	}
	if time.Since(began) > 15*time.Second {
		t.Fatal("blocked was only noticed at the timeout")
	}
}

func TestAgentStartReportsAgentNotReadyOnTimeout(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	s.writeConfig(t, fakeAgentConfig(s, fake, "slow", fakeAgentDelay+"=20000"))
	b := s.newBlock(t, "start-slow", "")
	_, errOut, code := startAgent(t, b.Block, "1500")
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code != exitFailure || reply.Error.Code != "agent_not_ready" {
		t.Fatalf("exit %d: %s", code, errOut)
	}
}

func TestAgentStartReportsAnAgentThatExitsEarly(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	s.writeConfig(t, fakeAgentConfig(s, fake, "crash"))
	b := s.newBlock(t, "start-crash", "")
	_, errOut, code := startAgent(t, b.Block, "4000")
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code != exitFailure || !slices.Contains([]string{"agent_exited", "agent_not_started"}, reply.Error.Code) {
		t.Fatalf("exit %d: %s", code, errOut)
	}
}

func TestAgentStartAcceptsASilentAgentWithoutNativeStatusAfterAGracePeriod(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	s.writeConfig(t, map[string]any{"shell": "/bin/sh", "agent_commands": map[string]string{"codex": fake.commandFor("codex", "silent")}})
	b := s.newBlock(t, "start-silent", "")
	_, errOut, code := runCLI(t, "agent", "start", "my-agent", "--kind", "codex", "--pane", b.Block, "--timeout", "20000")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
}

func TestAgentStartDoesNotTreatASilentClaudeAsReady(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	s.writeConfig(t, fakeAgentConfig(s, fake, "silent"))
	b := s.newBlock(t, "start-silent-claude", "")
	_, errOut, code := startAgent(t, b.Block, "5000")
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code != exitFailure || reply.Error.Code != "agent_not_ready" {
		t.Fatalf("exit %d: %s", code, errOut)
	}
}

func TestAgentStartReportsABlockingDialogThatEmitsNoStatus(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	for _, kind := range []string{"claude", "codex"} {
		s.writeConfig(t, map[string]any{"shell": "/bin/sh", "agent_commands": map[string]string{kind: fake.commandFor(kind, "trust")}})
		b := s.newBlock(t, "start-trust-"+kind, "")
		_, errOut, code := runCLI(t, "agent", "start", "my-agent", "--kind", kind, "--pane", b.Block, "--timeout", "20000")
		var reply herdrErrorReply
		decodeJSON(t, errOut, &reply)
		if code != exitFailure || reply.Error.Code != "agent_blocked" {
			t.Fatalf("%s: exit %d: %s", kind, code, errOut)
		}
	}
}

func TestAgentPromptRefusesARecordlessAgentShowingADialog(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	s.writeConfig(t, fakeAgentConfig(s, fake, "trust"))
	b := s.newBlock(t, "prompt-trust", "")
	_, _, _ = startAgent(t, b.Block, "3000")
	_, errOut, code := runCLI(t, "agent", "prompt", b.Block, "hello")
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code != exitFailure || reply.Error.Code != "agent_blocked" {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if got := fake.submitted(t); len(got) != 0 {
		t.Fatalf("nothing should have been typed: %v", got)
	}
}

func TestAgentStartDoesNotTreatAnErrorStateAsReady(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	s.writeConfig(t, fakeAgentConfig(s, fake, "error"))
	b := s.newBlock(t, "start-error", "")
	_, errOut, code := startAgent(t, b.Block, "2500")
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code != exitFailure || reply.Error.Code != "agent_not_ready" || !strings.Contains(reply.Error.Message, "error") {
		t.Fatalf("exit %d: %s", code, errOut)
	}
}

func TestAgentStartReportsAMissingAgentBinaryAsNotStartedNotAsWaiting(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	s.writeConfig(t, map[string]any{"shell": "/bin/sh", "agent_commands": map[string]string{"claude": "/nonexistent/bin/claude"}})
	b := s.newBlock(t, "start-missing", "")
	began := time.Now()
	_, errOut, code := startAgent(t, b.Block, "30000")
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code != exitFailure || reply.Error.Code != "agent_not_started" || waitingCode(reply.Error.Code) {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if time.Since(began) > 10*time.Second {
		t.Fatalf("the missing binary was only noticed after %v", time.Since(began))
	}
}

func waitingCode(code string) bool { return code == "agent_not_ready" || code == "agent_blocked" }

func TestAgentPromptRefusesAPaneThatHostsNoAgentAndSendsNothing(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	b := s.newBlock(t, "prompt-plain", "")
	c, ctx := s.client(t)
	_, errOut, code := runCLI(t, "agent", "prompt", b.Block, "echo PROMPTED_$((1+1))")
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code != exitFailure || reply.Error.Code != "not_an_agent" {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	time.Sleep(500 * time.Millisecond)
	if screen := screenText(t, c, ctx, b); strings.Contains(screen, "PROMPTED_2") || strings.Contains(screen, "echo PROMPTED") {
		t.Fatalf("the shell received the prompt:\n%s", screen)
	}
}

func TestAgentPromptDoesNotPressEnterWhenTheAgentLeavesAfterThePaste(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	b := s.newBlockWithShell(t, "prompt-leaves", "", "/bin/bash")
	marker := filepath.Join(t.TempDir(), "ran")
	exitFile := filepath.Join(t.TempDir(), "exit")
	c, ctx := s.client(t)
	waitScreen(t, c, ctx, b, "$")
	typeInto(t, c, ctx, b, fake.command("deaf", "BROKER_REX_FAKE_EXIT_FILE="+exitFile)+"\r")
	waitFor(t, 15*time.Second, "the agent to be listed", func() bool { return agentFor(listAgents(t), b.Block) != nil })
	beforeEnter = func() {
		if err := os.WriteFile(exitFile, nil, 0o600); err != nil {
			t.Error(err)
		}
		waitFor(t, 10*time.Second, "the agent to exit", func() bool { return agentFor(listAgents(t), b.Block) == nil })
		time.Sleep(300 * time.Millisecond)
	}
	t.Cleanup(func() { beforeEnter = nil })
	_, errOut, code := runCLI(t, "agent", "prompt", b.Block, "touch "+marker)
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code != exitFailure || reply.Error.Code != "not_an_agent" {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the shell ran the prompt: Enter was pressed after the agent had left")
	}
	typeInto(t, c, ctx, b, "echo LINE_$((1+1))\r")
	waitScreen(t, c, ctx, b, "LINE_2")
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("text pasted for the agent was left in the shell's line and ran with the next command")
	}
}

func TestAgentPromptNeverTypesIntoTheApprovalTUI(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	b := s.newBlock(t, "prompt-approve", "")
	c, ctx := s.client(t)
	typeInto(t, c, ctx, b, fake.commandFor("broker-approve", "approve", "XDG_RUNTIME_DIR="+s.dir)+"\r")
	waitFor(t, 15*time.Second, "the approval tui to show as blocked", func() bool { return agentState(t, b.Block) == "broker-approve:blocked" })
	_, errOut, code := runCLI(t, "agent", "prompt", b.Block, "y")
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code != exitFailure || reply.Error.Code != "not_an_agent" {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	time.Sleep(500 * time.Millisecond)
	if got := agentState(t, b.Block); got != "broker-approve:blocked" {
		t.Fatalf("the approval tui received input: %s", got)
	}
}

func TestAgentPromptRefusesAPaneWhoseAgentExitedAfterStart(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	b, fake := startedAgent(t, s, "idle")
	c, ctx := s.client(t)
	typeInto(t, c, ctx, b, "/exit\r")
	waitFor(t, 10*time.Second, "the agent to exit", func() bool { return !slices.Equal(foregroundNames(t, b.Block), []string{"claude"}) })
	_, errOut, code := runCLI(t, "agent", "prompt", b.Block, "echo LATE_$((1+1))")
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code != exitFailure || reply.Error.Code != "not_an_agent" {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	time.Sleep(500 * time.Millisecond)
	if screen := screenText(t, c, ctx, b); strings.Contains(screen, "LATE_2") {
		t.Fatalf("the shell ran the prompt:\n%s", screen)
	}
	if got := fake.submitted(t); len(got) != 1 || got[0] != "/exit" {
		t.Fatalf("only the exit should have reached the agent: %v", got)
	}
}

func TestAgentStartRefusesABusyPane(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	s.writeConfig(t, fakeAgentConfig(s, fake, "idle"))
	b := s.newBlock(t, "start-busy", "")
	c, ctx := s.client(t)
	typeInto(t, c, ctx, b, "sleep 30\r")
	waitFor(t, 10*time.Second, "sleep in the foreground", func() bool {
		return slices.Equal(foregroundNames(t, b.Block), []string{"sleep"})
	})
	_, errOut, code := startAgent(t, b.Block, "20000")
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code != exitFailure || reply.Error.Code != "pane_busy" {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if got := fake.submitted(t); len(got) != 0 {
		t.Fatalf("nothing should have been typed: %v", got)
	}
}

func TestAgentStartRejectsBadInput(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	pane := "block:01a1e2bb-ee7b-7a07-ad4f-7c214fa9060b"
	for _, args := range [][]string{
		{"agent", "start", "n", "--kind", "claude", "--pane", "-x"},
		{"agent", "start", "n", "--kind", "claude;rm", "--pane", pane},
		{"agent", "start", "n", "--kind", "not-an-agent", "--pane", pane},
		{"agent", "start", "-n", "--kind", "claude", "--pane", pane},
		{"agent", "start", "n", "--kind", "claude", "--pane", pane, "--timeout", "0"},
		{"agent", "start", "n", "--kind", "claude", "--pane", pane, "--timeout", "999999"},
		{"agent", "start", "--kind", "claude", "--pane", pane},
	} {
		if _, _, code := runCLI(t, args...); code != exitUsage {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

func TestAgentCommandsRejectNewlines(t *testing.T) {
	cfg := &config{AgentCommands: map[string]string{"claude": "claude\nrm -rf ~"}}
	if _, ok := cfg.agentCommand("claude"); ok {
		t.Fatal("a multi-line agent command must be refused")
	}
	if cmd, ok := (&config{}).agentCommand("claude"); !ok || cmd != "claude" {
		t.Fatalf("default command %q %v", cmd, ok)
	}
	if _, ok := (&config{}).agentCommand("rm"); ok {
		t.Fatal("unknown kinds need an explicit config entry")
	}
}

func startedAgent(t *testing.T, s *rexServer, mode string) (createdBlock, fakeAgentInstall) {
	t.Helper()
	fake := installFakeAgent(t)
	s.writeConfig(t, fakeAgentConfig(s, fake, mode))
	b := s.newBlock(t, "prompt-"+mode, "")
	if _, errOut, code := startAgent(t, b.Block, "20000"); code != 0 {
		t.Fatalf("start failed: exit %d: %s", code, errOut)
	}
	return b, fake
}

func TestAgentPromptDeliversMultiLineTextExactlyThenSubmits(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	b, fake := startedAgent(t, s, "idle")
	text := "first line\nsecond \"quoted\" $HOME `x`\n\nünïcode 日本語 ✓\n  indented\ttab"
	out, errOut, code := runCLI(t, "agent", "prompt", b.Block, text)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, b.Block) {
		t.Fatalf("reply %s", out)
	}
	waitFor(t, 10*time.Second, "the agent to receive the prompt", func() bool { return len(fake.submitted(t)) == 1 })
	got := fake.submitted(t)[0]
	if got != "\x1b[200~"+text+"\x1b[201~" {
		t.Fatalf("agent received %q", got)
	}
}

func TestAgentPromptDoesNotSplitOnADashLeadingText(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	b, fake := startedAgent(t, s, "idle")
	if _, errOut, code := runCLI(t, "agent", "prompt", b.Block, "-- fix the build"); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	waitFor(t, 10*time.Second, "the agent to receive the prompt", func() bool { return len(fake.submitted(t)) == 1 })
	if got := fake.submitted(t)[0]; !strings.Contains(got, "-- fix the build") {
		t.Fatalf("agent received %q", got)
	}
}

func TestAgentPromptRefusesABlockedAgentAndSendsNothing(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	s.writeConfig(t, fakeAgentConfig(s, fake, "blocked"))
	b := s.newBlock(t, "prompt-blocked", "")
	if _, _, code := startAgent(t, b.Block, "20000"); code == 0 {
		t.Fatal("start should report the blocked agent")
	}
	_, errOut, code := runCLI(t, "agent", "prompt", b.Block, "hello")
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code != exitFailure || reply.Error.Code != "agent_blocked" {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	time.Sleep(300 * time.Millisecond)
	if got := fake.submitted(t); len(got) != 0 {
		t.Fatalf("nothing may be sent to a blocked agent: %v", got)
	}
}

func TestAgentPromptRejectsBadInput(t *testing.T) {
	pane := "block:01a1e2bb-ee7b-7a07-ad4f-7c214fa9060b"
	for _, args := range [][]string{
		{"agent", "prompt", "-x", "hi"},
		{"agent", "prompt", pane},
		{"agent", "prompt", pane, ""},
		{"agent", "prompt", pane, "--wait"},
		{"agent", "prompt", pane, "a", "b"},
		{"agent", "prompt", pane, "bad\xff"},
		{"agent", "prompt", "wA:p3", "hi"},
	} {
		if _, _, code := runCLI(t, args...); code != exitUsage {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}
