package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func fakeMachine(t *testing.T, sshScript string) (ssh, config string) {
	t.Helper()
	dir := t.TempDir()
	ssh = filepath.Join(dir, "ssh")
	config = filepath.Join(dir, "config.json")
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\n"+sshScript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte(`{"machines":{"agent":{"ssh":"agent-local","bin":"/nonexistent/broker-rex"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return ssh, config
}

func useFakeSSH(t *testing.T, ssh, config string) {
	t.Helper()
	t.Setenv("BROKER_REX_CONFIG", config)
	old := sshBin
	sshBin = ssh
	t.Cleanup(func() { sshBin = old })
}

func pidFrom(t *testing.T, path string) int {
	t.Helper()
	var pid int
	waitFor(t, 10*time.Second, path+" to be written", func() bool {
		raw, err := os.ReadFile(path)
		if err != nil || !strings.HasSuffix(string(raw), "\n") {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(raw)))
		return err == nil
	})
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	return pid
}

func TestTheSSHChildDiesWhenItsParentIsKilled(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "ssh.pid")
	ssh, config := fakeMachine(t, "echo $$ > '"+pidFile+"'\nexec sleep 30\n")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "--machine", "agent", "agent", "list")
	cmd.Env = []string{cliEnv + "=1", "BROKER_REX_CONFIG=" + config, "BROKER_REX_TEST_SSH=" + ssh}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	pid := pidFrom(t, pidFile)
	if processGone(pid) {
		t.Fatal("the fake ssh should be running before its parent is killed")
	}
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	<-done
	waitFor(t, 3*time.Second, "the orphaned ssh to die with its parent", func() bool { return processGone(pid) })
}

func TestAFinishedSSHCallLeavesWhatItStartedAlone(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "left.pid")
	ssh, config := fakeMachine(t, "sleep 20 >/dev/null 2>&1 </dev/null &\necho $! > '"+pidFile+"'\necho relayed\n")
	useFakeSSH(t, ssh, config)
	out, errOut, code := runCLI(t, "--machine", "agent", "agent", "list")
	left := pidFrom(t, pidFile)
	if code != 0 || out != "relayed\n" {
		t.Fatalf("exit %d, stdout %q, stderr %s", code, out, errOut)
	}
	time.Sleep(500 * time.Millisecond)
	if processGone(left) {
		t.Fatal("a normal exit killed what ssh left running")
	}
}

func TestAFailedSSHCallStillReportsItsStatus(t *testing.T) {
	ssh, config := fakeMachine(t, "echo 'ssh: connect to host agent-local port 22: Connection refused' >&2\nexit 255\n")
	useFakeSSH(t, ssh, config)
	_, errOut, code := runCLI(t, "--machine", "agent", "agent", "list")
	if code != exitFailure || !strings.Contains(errOut, "status 255") || !strings.Contains(errOut, "Connection refused") {
		t.Fatalf("exit %d: %s", code, errOut)
	}
}
