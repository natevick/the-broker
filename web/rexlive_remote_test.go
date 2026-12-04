//go:build rexlive

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func fakeSSH(t *testing.T, r *rexLive) (bin, log string) {
	t.Helper()
	bin, log = filepath.Join(r.dir, "ssh"), filepath.Join(r.dir, "ssh.log")
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\" >> '" + log + "'; done\n" +
		"while [ \"$1\" != \"--\" ]; do shift; done\nshift\nPATH='" + r.tools + ":'\"$PATH\" exec sh -c \"$*\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(r.adapter, filepath.Join(r.tools, "broker-rex")); err != nil && !os.IsExist(err) {
		t.Fatal(err)
	}
	return bin, log
}

func TestRexLiveRemoteAttachRunsBrokerRexByNameOverSSHWithTheFixedArgv(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr("agent").WithAttachSSH(map[string]string{"agent": "agent-local"}).WithMux(muxRex, "broker-rex")
	var logPath string
	h.sshBin, logPath = fakeSSH(t, r)
	shell := r.newShell(h, "remote", t.TempDir())

	cmd, err := h.AttachCmd("agent", shell)
	if err != nil {
		t.Fatal(err)
	}
	a := attachCmd(t, cmd, 100, 30)
	a.wait("$ ")
	a.write("echo REMOTE-$((6*7))\r")
	a.wait("REMOTE-42")

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(raw)), "\n")
	want := []string{"-tt", "-o", "BatchMode=yes", "-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "ClearAllForwardings=yes", "-o", "PermitLocalCommand=no",
		"agent-local", "--", "env", "COLORTERM=truecolor", "broker-rex", "agent", "attach", shell, "--takeover"}
	if !slices.Equal(got, want) {
		t.Fatalf("ssh argv\n got %q\nwant %q", got, want)
	}
}

func TestRexLiveAgentsLiveRexListsThroughTheBrokerParsersOverSSH(t *testing.T) {
	if os.Getenv("BROKER_REXLIVE_NO_REMOTE") != "" {
		t.Skip("BROKER_REXLIVE_NO_REMOTE is set")
	}
	if _, err := os.Stat("/usr/bin/ssh"); err != nil {
		t.Skip("no ssh client")
	}
	r := startRexLive(t)
	dir, err := os.MkdirTemp("/tmp", "brlagent")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(dir, "broker-rex")
	raw, err := os.ReadFile(r.adapter)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(remote, raw, 0o755); err != nil {
		t.Fatal(err)
	}
	ssh := func(args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		argv := append([]string{"-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "-o", "ForwardAgent=no", "-o", "ClearAllForwardings=yes", "agent-local", "--", remote}, args...)
		return exec.CommandContext(ctx, "/usr/bin/ssh", argv...).Output()
	}
	version, err := ssh("--version")
	if err != nil {
		t.Skipf("ssh agent-local is not usable here: %v", err)
	}
	if !strings.HasPrefix(string(version), "broker-rex ") {
		t.Skipf("agent's rex server does not answer the adapter: %q", version)
	}
	agents, err := ssh("agent", "list")
	if err != nil {
		t.Fatalf("agent list on agent's rex: %v", err)
	}
	workspaces, err := ssh("workspace", "list")
	if err != nil {
		t.Fatalf("workspace list on agent's rex: %v", err)
	}
	panes := parsePanes(agents, "agent", parseWorkspaceLabels(workspaces))
	t.Logf("agent's live rex: %d agent panes, %d workspaces", len(panes), len(parseWorkspaceLabels(workspaces)))
	for _, p := range panes {
		if !validHerdrID(p.Pane) || !slices.Contains(herdrStates, p.State) || p.Machine != "agent" || p.Agent == "" {
			t.Fatalf("a live row broke the broker's invariants: %+v", p)
		}
	}
}
