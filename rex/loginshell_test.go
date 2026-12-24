package main

import (
	"strings"
	"testing"
	"time"
)

func createdByTheAdapter(t *testing.T, s *rexServer, label string) createdBlock {
	t.Helper()
	reply, errOut, code := createWorkspace(t, "--cwd", s.home, "--label", label, "--no-focus")
	if code != 0 {
		t.Fatalf("workspace create: exit %d: %s", code, errOut)
	}
	return createdBlock{Session: reply.Result.Root.Session, Block: reply.Result.Root.Pane}
}

func TestAgentStartWorksInAWorkspaceTheAdapterCreated(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	s.writeConfig(t, fakeAgentConfig(s, fake, "idle"))
	b := createdByTheAdapter(t, s, "login-shell")
	out, errOut, code := startAgent(t, b.Block, "20000")
	if code != 0 || !strings.Contains(out, `"agent":"claude"`) {
		t.Fatalf("exit %d: %s %s", code, out, errOut)
	}
}

func TestAgentStartRefusesAnotherShellInsideTheWorkspacesOwn(t *testing.T) {
	for name, line := range map[string]string{
		"nested shell": "PS1=IN''SIDE sh\r",
		"subshell":     "(printf IN''SIDE; read x)\r",
	} {
		t.Run(name, func(t *testing.T) {
			s := startRex(t)
			s.setEnv(t)
			fake := installFakeAgent(t)
			s.writeConfig(t, fakeAgentConfig(s, fake, "idle"))
			b := createdByTheAdapter(t, s, "inner")
			c, ctx := s.client(t)
			typeInto(t, c, ctx, b, line)
			waitFor(t, 10*time.Second, "the inner shell", func() bool { return strings.Contains(screenText(t, c, ctx, b), "INSIDE") })
			_, errOut, code := startAgent(t, b.Block, "20000")
			var reply herdrErrorReply
			decodeJSON(t, errOut, &reply)
			if code != exitFailure || reply.Error.Code != "pane_busy" {
				t.Fatalf("exit %d: %s", code, errOut)
			}
			if got := fake.submitted(t); len(got) != 0 {
				t.Fatalf("nothing should have been typed: %v", got)
			}
		})
	}
}

func TestAnAgentInAWorkspaceTheAdapterCreatedIsListedWithItsFolder(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	s.writeConfig(t, fakeAgentConfig(s, fake, "idle"))
	b := createdByTheAdapter(t, s, "folder")
	if _, errOut, code := startAgent(t, b.Block, "20000"); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if row := agentFor(listAgents(t), b.Block); row == nil || row["cwd"] != s.home {
		t.Fatalf("row %v, want the folder %s", row, s.home)
	}
}
