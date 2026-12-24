package main

import (
	"bytes"
	"encoding/base64"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
)

type ttyRun struct {
	stdout string
	tty    string
	code   int
}

func runWithTTY(t *testing.T, env []string, args ...string) ttyRun {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	cmd := exec.Command(exe, args...)
	var out bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, &out, &out
	cmd.Env = append([]string{cliEnv + "=1"}, env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	slave.Close()
	var tty bytes.Buffer
	drained := make(chan struct{})
	go func() { _, _ = io.Copy(&tty, master); close(drained) }()
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("command hung")
	}
	select {
	case <-drained:
	case <-time.After(5 * time.Second):
		t.Fatal("the terminal was not closed")
	}
	return ttyRun{stdout: out.String(), tty: tty.String(), code: cmd.ProcessState.ExitCode()}
}

func reportEnv(t *testing.T, block string) []string {
	t.Helper()
	return []string{"REX_BLOCK=" + block, "XDG_RUNTIME_DIR=" + t.TempDir(), "BROKER_REX_SOCKET=/nonexistent/s.sock", "BROKER_REX_CONFIG=/nonexistent/c.json"}
}

const someBlock = "block:01a1e2bb-ee7b-7a07-ad4f-7c214fa9060b"

func reportArgs(pane string, extra ...string) []string {
	return append([]string{"pane", "report-agent", pane, "--seq", "1", "--source", "the-broker-approve", "--agent", "broker-approve"}, extra...)
}

func TestReportAgentBlockedWritesOneOSC7501SequenceToTheTTY(t *testing.T) {
	r := runWithTTY(t, reportEnv(t, someBlock), reportArgs(someBlock, "--state", "blocked", "--message", "2 pending · repo ⚷prof")...)
	want := "\x1b]7501;state=blocked:kind=permission:app=broker-approve:msg=" + base64.StdEncoding.EncodeToString([]byte("2 pending · repo ⚷prof")) + "\x1b\\"
	if r.code != 0 || r.tty != want {
		t.Fatalf("exit %d\ntty  %q\nwant %q\nstdout %s", r.code, r.tty, want, r.stdout)
	}
}

func TestReportAgentIdleAndReleaseWriteTheirSequences(t *testing.T) {
	env := reportEnv(t, someBlock)
	if r := runWithTTY(t, env, reportArgs(someBlock, "--state", "idle")...); r.tty != "\x1b]7501;state=idle:app=broker-approve\x1b\\" || r.code != 0 {
		t.Fatalf("idle: %q exit %d", r.tty, r.code)
	}
	release := []string{"pane", "release-agent", someBlock, "--seq", "2", "--source", "the-broker-approve", "--agent", "broker-approve"}
	if r := runWithTTY(t, env, release...); r.tty != "\x1b]7501;state=clear\x1b\\" || r.code != 0 {
		t.Fatalf("release: %q exit %d", r.tty, r.code)
	}
}

func TestReportAgentNeverAppliesAnOlderSequenceNumber(t *testing.T) {
	env := reportEnv(t, someBlock)
	send := func(seq, state string) ttyRun {
		args := []string{"pane", "report-agent", someBlock, "--seq", seq, "--source", "the-broker-approve", "--agent", "broker-approve", "--state", state}
		return runWithTTY(t, env, args...)
	}
	if r := send("10", "blocked"); !strings.Contains(r.tty, "state=blocked") {
		t.Fatalf("seq 10: %q", r.tty)
	}
	stale := send("9", "idle")
	if stale.code != 0 || stale.tty != "" || !strings.Contains(stale.stdout, `"applied":false`) {
		t.Fatalf("a stale report must be ignored without error: exit %d tty %q out %s", stale.code, stale.tty, stale.stdout)
	}
	if r := send("11", "idle"); !strings.Contains(r.tty, "state=idle") {
		t.Fatalf("seq 11: %q", r.tty)
	}
}

func TestReportAgentWithoutAPrivateRuntimeDirSkipsSequenceOrderingAndNeverUsesTmp(t *testing.T) {
	tmp := t.TempDir()
	env := []string{"REX_BLOCK=" + someBlock, "TMPDIR=" + tmp, "BROKER_REX_SOCKET=/nonexistent/s.sock", "BROKER_REX_CONFIG=/nonexistent/c.json"}
	send := func(seq string) ttyRun {
		args := []string{"pane", "report-agent", someBlock, "--seq", seq, "--source", "the-broker-approve", "--agent", "broker-approve", "--state", "idle"}
		return runWithTTY(t, env, args...)
	}
	for _, seq := range []string{"10", "9"} {
		if r := send(seq); r.code != 0 || r.tty != "\x1b]7501;state=idle:app=broker-approve\x1b\\" || !strings.Contains(r.stdout, `"applied":true`) {
			t.Fatalf("seq %s: exit %d tty %q out %s", seq, r.code, r.tty, r.stdout)
		}
	}
	if entries, _ := os.ReadDir(tmp); len(entries) != 0 {
		t.Fatalf("the adapter wrote state under TMPDIR: %v", entries)
	}
}

func TestReportAgentRefusesAPaneThatIsNotTheCallers(t *testing.T) {
	r := runWithTTY(t, reportEnv(t, someBlock), reportArgs("block:01a1e2bb-ee7b-7a07-ad4f-000000000000", "--state", "idle")...)
	if r.code != exitFailure || r.tty != "" || !strings.Contains(r.stdout, `"code":"not_own_pane"`) {
		t.Fatalf("exit %d tty %q out %s", r.code, r.tty, r.stdout)
	}
	r = runWithTTY(t, []string{"XDG_RUNTIME_DIR=" + t.TempDir()}, reportArgs(someBlock, "--state", "idle")...)
	if r.code != exitFailure || r.tty != "" {
		t.Fatalf("without REX_BLOCK: exit %d tty %q", r.code, r.tty)
	}
}

func TestReportAgentFailsCleanlyWithoutAControllingTerminal(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, reportArgs(someBlock, "--state", "idle")...)
	cmd.Env = append([]string{cliEnv + "=1"}, reportEnv(t, someBlock)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	if cmd.ProcessState.ExitCode() != exitFailure || !strings.Contains(out.String(), `"code":"no_tty"`) {
		t.Fatalf("exit %d err %v: %s", cmd.ProcessState.ExitCode(), err, out.String())
	}
}

func TestReportAgentSanitisesTheMessage(t *testing.T) {
	long := strings.Repeat("é", 2000)
	r := runWithTTY(t, reportEnv(t, someBlock), reportArgs(someBlock, "--state", "blocked", "--message", "a\x1b]0;evil\x07b\nc"+long)...)
	i := strings.Index(r.tty, "msg=")
	if r.code != 0 || i < 0 {
		t.Fatalf("exit %d tty %q", r.code, r.tty)
	}
	enc := strings.TrimSuffix(r.tty[i+4:], "\x1b\\")
	dec, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(string(dec), "\x1b\x07\n") || len(dec) > maxStatusMsg || !strings.HasPrefix(string(dec), "a ]0;evil b c") {
		t.Fatalf("message %q", dec)
	}
	if len(r.tty) > 4096 {
		t.Fatalf("sequence exceeds rex's 4096 byte limit: %d", len(r.tty))
	}
}

func TestReportAgentRejectsBadArguments(t *testing.T) {
	env := reportEnv(t, someBlock)
	cases := [][]string{
		{"pane", "report-agent", "-x", "--seq", "1", "--source", "s", "--agent", "a", "--state", "idle"},
		{"pane", "report-agent", someBlock, "--seq", "1", "--source", "s", "--agent", "bad;app", "--state", "idle"},
		{"pane", "report-agent", someBlock, "--seq", "1", "--source", "", "--agent", "a", "--state", "idle"},
		{"pane", "report-agent", someBlock, "--seq", "x", "--source", "s", "--agent", "a", "--state", "idle"},
		{"pane", "report-agent", someBlock, "--seq", "1", "--source", "s", "--agent", "a", "--state", "melting"},
		{"pane", "report-agent", someBlock, "--seq", "1", "--source", "s", "--agent", "a"},
		{"pane", "report-agent", someBlock, "--seq", "1", "--source", "s", "--agent", "a", "--state", "idle", "--agent-session-id", "x"},
	}
	for _, args := range cases {
		if r := runWithTTY(t, env, args...); r.code != exitUsage || r.tty != "" {
			t.Errorf("%v: exit %d tty %q", args, r.code, r.tty)
		}
	}
}

func agentState(t *testing.T, block string) string {
	t.Helper()
	row := agentFor(listAgents(t), block)
	if row == nil {
		return "absent"
	}
	return row["agent"].(string) + ":" + row["agent_status"].(string)
}

func TestTheApprovalTUIReportsBlockedAndIdleThroughTheAdapterWhileItRuns(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	b := s.newBlock(t, "approve", "")
	c, ctx := s.client(t)
	typeInto(t, c, ctx, b, fake.commandFor("broker-approve", "approve", "XDG_RUNTIME_DIR="+s.dir)+"\r")
	waitFor(t, 15*time.Second, "blocked", func() bool { return agentState(t, b.Block) == "broker-approve:blocked" })
	typeInto(t, c, ctx, b, "\r")
	waitFor(t, 15*time.Second, "idle", func() bool { return agentState(t, b.Block) == "broker-approve:idle" })
	typeInto(t, c, ctx, b, "\r")
	waitFor(t, 15*time.Second, "gone once the approval tui exits", func() bool { return agentState(t, b.Block) == "absent" })
}

func TestAReportAgentFromAShellDoesNotMakeThePaneAnAgent(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	exe, _ := os.Executable()
	b := s.newBlock(t, "shell-report", "")
	c, ctx := s.client(t)
	typeInto(t, c, ctx, b, strings.Join([]string{cliEnv + "=1", "XDG_RUNTIME_DIR=" + s.dir, exe, "pane report-agent $REX_BLOCK --seq 1 --source the-broker-approve --agent broker-approve --state blocked --message hello"}, " ")+"\r")
	waitScreen(t, c, ctx, b, "applied")
	if got := agentState(t, b.Block); got != "absent" {
		t.Fatalf("a record written from a shell must not list the pane, got %s", got)
	}
}
