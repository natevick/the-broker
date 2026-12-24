package gcp

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	rootInstaller   = "../../deploy/install-root-access.sh"
	wrapperFragment = "../../deploy/sudoers.d/broker-sudo"
)

func printedRunnerRule(t *testing.T, system string, extraEnv ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("/bin/bash", rootInstaller, "--print-runner-sudoers", system)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, extraEnv...)
	out, err := cmd.Output()
	return string(out), err
}

func visudoPath(t *testing.T) string {
	t.Helper()
	if found, err := exec.LookPath("visudo"); err == nil {
		return found
	}
	return "/usr/sbin/visudo"
}

func commandsRunAsTheRunner(t *testing.T, goos string) []string {
	t.Helper()
	dir := t.TempDir()
	sudo := filepath.Join(dir, "sudo")
	calls := filepath.Join(dir, "calls")
	if err := os.WriteFile(sudo, []byte("#!/bin/sh\nprintf '%s %s\\n' \"$5\" \"$6\" >> \""+calls+"\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := New(Options{
		RunnerUser: "agentrun",
		Sudo:       sudo,
		GOOS:       goos,
		Getenv:     func(string) string { return "/usr/bin:/bin" },
		Stderr:     io.Discard,
	})
	handoff, err := m.Prepare(profile(), Token{Value: minted})
	if err != nil {
		t.Fatal(err)
	}
	handoff.Remove()
	if _, err := m.Sweep(); err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(log)), "\n")
}

func TestRunnerSudoersRuleAllowsExactlyWhatTheHandoffRunsAsTheRunner(t *testing.T) {
	fragment, err := os.ReadFile(wrapperFragment)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ goos, system, grantee string }{
		{"linux", "Linux", strings.Fields(string(fragment))[0] + " ALL=(agentrun) NOPASSWD:SETENV: "},
		{"darwin", "Darwin", "operator ALL=(agentrun) NOPASSWD:SETENV: "},
	}
	for _, c := range cases {
		t.Run(c.goos, func(t *testing.T) {
			rule, err := printedRunnerRule(t, c.system)
			if err != nil {
				t.Fatal(err)
			}
			fragment := filepath.Join(t.TempDir(), "broker-runner")
			if err := os.WriteFile(fragment, []byte(rule), 0o440); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(visudoPath(t), "-c", "-f", fragment).CombinedOutput(); err != nil {
				t.Fatalf("visudo refused the fragment %q: %v %s", rule, err, out)
			}
			list, found := strings.CutPrefix(strings.TrimSuffix(rule, "\n"), c.grantee)
			if !found || strings.Contains(list, "\n") {
				t.Fatalf("one rule for the operator as the runner, got %q", rule)
			}
			allowed := strings.Split(list, ", ")
			ran := commandsRunAsTheRunner(t, c.goos)
			permits := func(entry, call string) bool {
				if strings.Contains(entry, " ") {
					return entry == call
				}
				return strings.HasPrefix(call, entry+" ")
			}
			for _, call := range ran {
				if !slices.ContainsFunc(allowed, func(entry string) bool { return permits(entry, call) }) {
					t.Errorf("the daemon runs %q as the runner and the rule does not allow it", call)
				}
			}
			for _, entry := range allowed {
				if !slices.ContainsFunc(ran, func(call string) bool { return permits(entry, call) }) {
					t.Errorf("the rule allows %q, which the daemon never runs as the runner", entry)
				}
			}
		})
	}
}

func TestRunnerSudoersRuleRefusesAUserNameThatWouldChangeItsMeaning(t *testing.T) {
	for _, assignment := range []string{"BROKER_RUNNER_USER=root", "BROKER_RUNNER_USER=ALL", "BROKER_USER=ALL", "BROKER_USER=a ALL=(ALL) NOPASSWD: ALL\nb"} {
		if rule, err := printedRunnerRule(t, "Darwin", assignment); err == nil {
			t.Errorf("%q was accepted and printed %q", assignment, rule)
		}
	}
}
