package main

import (
	"slices"
	"testing"
	"time"
)

type processInfoReply struct {
	ID     string `json:"id"`
	Result struct {
		Type string `json:"type"`
		Info struct {
			Processes []struct {
				Name string `json:"name"`
				PID  int    `json:"pid"`
			} `json:"foreground_processes"`
			Pane  string `json:"pane_id"`
			Shell int    `json:"shell_pid"`
		} `json:"process_info"`
	} `json:"result"`
}

func foregroundNames(t *testing.T, pane string) []string {
	t.Helper()
	out, errOut, code := runCLI(t, "pane", "process-info", "--pane", pane)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	var reply processInfoReply
	decodeJSON(t, out, &reply)
	var names []string
	for _, p := range reply.Result.Info.Processes {
		names = append(names, p.Name)
	}
	return names
}

func TestProcessInfoNamesTheAgentClaudeNotItsVersionedBinary(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	b := s.newBlock(t, "pi", "")
	startFakeAgentIn(t, s, fake, b, "idle")
	waitFor(t, 15*time.Second, "claude in the foreground", func() bool {
		return slices.Equal(foregroundNames(t, b.Block), []string{"claude"})
	})
	out, _, _ := runCLI(t, "pane", "process-info", "--pane", b.Block)
	var reply processInfoReply
	decodeJSON(t, out, &reply)
	if reply.ID != "cli:pane:process_info" || reply.Result.Type != "pane_process_info" || reply.Result.Info.Pane != b.Block || reply.Result.Info.Shell == 0 {
		t.Fatalf("unexpected reply %s", out)
	}
}

func TestProcessInfoNamesAShell(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	b := s.newBlock(t, "pi-shell", "")
	waitFor(t, 10*time.Second, "sh in the foreground", func() bool {
		return slices.Equal(foregroundNames(t, b.Block), []string{"sh"})
	})
}

func TestProcessInfoErrors(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	b := s.newBlock(t, "pi-err", "")
	missing := b.Block[:len(b.Block)-1] + "0"
	if missing == b.Block {
		missing = b.Block[:len(b.Block)-1] + "1"
	}
	_, errOut, code := runCLI(t, "pane", "process-info", "--pane", missing)
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code != exitFailure || reply.Error.Code != "pane_not_found" {
		t.Fatalf("missing pane: exit %d %s", code, errOut)
	}
	for _, bad := range []string{"-x", "block:../etc", "wA:p3", "block:" + string(make([]byte, 80))} {
		_, errOut, code = runCLI(t, "pane", "process-info", "--pane", bad)
		decodeJSON(t, errOut, &reply)
		if code != exitFailure || reply.Error.Code != "invalid_pane" {
			t.Errorf("%q: exit %d %s", bad, code, errOut)
		}
	}
	if _, _, code = runCLI(t, "pane", "process-info"); code != exitUsage {
		t.Errorf("missing --pane: exit %d", code)
	}
}
