package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func goldenKeys(t *testing.T, name string, path ...string) []string {
	t.Helper()
	raw, err := os.ReadFile("testdata/herdr/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var node any
	if err := json.Unmarshal(raw, &node); err != nil {
		t.Fatal(err)
	}
	for _, p := range path {
		switch v := node.(type) {
		case map[string]any:
			node = v[p]
		case []any:
			node = v[0]
		}
	}
	if arr, ok := node.([]any); ok {
		node = arr[0]
	}
	var keys []string
	for k := range node.(map[string]any) {
		keys = append(keys, k)
	}
	return keys
}

type listedAgent map[string]any

func listAgents(t *testing.T) []listedAgent {
	t.Helper()
	out, errOut, code := runCLI(t, "agent", "list")
	if code != 0 {
		t.Fatalf("agent list exit %d: %s", code, errOut)
	}
	var reply struct {
		ID     string `json:"id"`
		Result struct {
			Type   string        `json:"type"`
			Agents []listedAgent `json:"agents"`
		} `json:"result"`
	}
	decodeJSON(t, out, &reply)
	if reply.ID != "cli:agent:list" || reply.Result.Type != "agent_list" || reply.Result.Agents == nil {
		t.Fatalf("bad wrapper: %s", out)
	}
	return reply.Result.Agents
}

func agentFor(agents []listedAgent, pane string) listedAgent {
	for _, a := range agents {
		if a["pane_id"] == pane {
			return a
		}
	}
	return nil
}

func TestAgentListEmptyIsAnEmptyArray(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	out, _, code := runCLI(t, "agent", "list")
	if code != 0 || !strings.Contains(out, `"agents":[]`) {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestAgentListReportsAgentStatusAndShape(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	cwd := t.TempDir()
	agent := s.newBlock(t, "agent-ws", cwd)
	plain := s.newBlock(t, "plain-ws", "")
	startFakeAgentIn(t, s, fake, agent, "idle")

	var row listedAgent
	waitFor(t, 15*time.Second, "the agent to show up as idle", func() bool {
		row = agentFor(listAgents(t), agent.Block)
		return row != nil && row["agent_status"] == "idle"
	})
	if row["agent"] != "claude" || row["workspace_id"] != agent.Session || row["tab_id"] != agent.Window {
		t.Fatalf("unexpected row %v", row)
	}
	if row["cwd"] != cwd || row["foreground_cwd"] != cwd {
		t.Fatalf("cwd %v foreground_cwd %v, want %s", row["cwd"], row["foreground_cwd"], cwd)
	}
	if agentFor(listAgents(t), plain.Block) != nil {
		t.Fatal("a plain shell must not be listed as an agent")
	}
	golden := goldenKeys(t, "agent-list.json", "result", "agents")
	for key := range row {
		if !slices.Contains(golden, key) {
			t.Errorf("key %q is not in herdr's agent row", key)
		}
	}
	for _, key := range []string{"agent", "agent_status", "pane_id", "workspace_id", "terminal_title_stripped", "cwd", "tab_id", "terminal_title", "foreground_cwd", "focused"} {
		if _, ok := row[key]; !ok {
			t.Errorf("missing key %q", key)
		}
	}
}

func TestAgentListTracksWorkingAndBlocked(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	b := s.newBlock(t, "blocked-ws", "")
	startFakeAgentIn(t, s, fake, b, "blocked")
	waitFor(t, 15*time.Second, "blocked status", func() bool {
		row := agentFor(listAgents(t), b.Block)
		return row != nil && row["agent_status"] == "blocked"
	})
	c, ctx := s.client(t)
	typeInto(t, c, ctx, b, "\r")
	waitFor(t, 15*time.Second, "idle after unblocking", func() bool {
		row := agentFor(listAgents(t), b.Block)
		return row != nil && row["agent_status"] == "idle"
	})
}

func TestAgentListDetectsAgentByProcessWhenItReportsNoStatus(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	b := s.newBlock(t, "silent-ws", "")
	startFakeAgentIn(t, s, fake, b, "silent")
	waitFor(t, 15*time.Second, "silent agent detected by its process", func() bool {
		row := agentFor(listAgents(t), b.Block)
		return row != nil && row["agent"] == "claude" && row["agent_status"] == "unknown"
	})
}

func TestAPlainShellPrintingAStatusRecordIsNotListedAsAnAgent(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	b := s.newBlock(t, "spoof-ws", "")
	c, ctx := s.client(t)
	typeInto(t, c, ctx, b, "printf '\\033]7501;state=done:app=claude-code\\033\\\\'; echo SPOOFED_$((1+1))\r")
	waitScreen(t, c, ctx, b, "SPOOFED_2")
	var status struct {
		Records []statusRecord `json:"records"`
	}
	if err := c.Terminal(ctx, b.Session, b.Block, "program_status", nil, &status); err != nil || len(status.Records) != 1 {
		t.Fatalf("the spoofed record must exist for the test to mean anything: %v %+v", err, status)
	}
	if got := agentState(t, b.Block); got != "absent" {
		t.Fatalf("a printed status record must not list the pane, got %s", got)
	}
}

func TestAnExitedAgentLeavingItsRecordBehindIsNotListedAtTheShellPrompt(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	b := s.newBlock(t, "stale-ws", "")
	c, ctx := s.client(t)
	typeInto(t, c, ctx, b, fake.command("leave-record")+"; echo AGENT_GONE_$((1+1))\r")
	waitScreen(t, c, ctx, b, "AGENT_GONE_2")
	var status struct {
		Records []statusRecord `json:"records"`
	}
	if err := c.Terminal(ctx, b.Session, b.Block, "program_status", nil, &status); err != nil || len(status.Records) != 1 {
		t.Fatalf("the stale record must exist for the test to mean anything: %v %+v", err, status)
	}
	if got := agentState(t, b.Block); got != "absent" {
		t.Fatalf("a stale record at a shell prompt must not list the pane, got %s", got)
	}
}

func TestWorkspaceListShape(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	a := s.newBlock(t, "alpha", "")
	b := s.newBlock(t, "beta", "")
	out, errOut, code := runCLI(t, "workspace", "list")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	var reply struct {
		Result struct {
			Type       string `json:"type"`
			Workspaces []struct {
				ID    string `json:"workspace_id"`
				Label string `json:"label"`
			} `json:"workspaces"`
		} `json:"result"`
	}
	decodeJSON(t, out, &reply)
	got := map[string]string{}
	for _, w := range reply.Result.Workspaces {
		got[w.ID] = w.Label
	}
	if got[a.Session] != "alpha" || got[b.Session] != "beta" || reply.Result.Type != "workspace_list" {
		t.Fatalf("unexpected workspaces: %s", out)
	}
}

func TestMachineListMatchesHerdrShape(t *testing.T) {
	dir := t.TempDir()
	cfg := dir + "/config.json"
	if err := os.WriteFile(cfg, []byte(`{"machines":{"agent":{"ssh":"agent-local","bin":"/usr/local/bin/broker-rex"},"bad name":{"ssh":"x","bin":"/b"},"-evil":{"ssh":"x","bin":"/b"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BROKER_REX_CONFIG", cfg)
	out, errOut, code := runCLI(t, "machine", "list", "--json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	var machines []map[string]any
	decodeJSON(t, out, &machines)
	if len(machines) != 1 || machines[0]["label"] != "agent" || machines[0]["enabled"] != true {
		t.Fatalf("unexpected machines: %s", out)
	}
	golden := goldenKeys(t, "machine-list.json")
	for key := range machines[0] {
		if !slices.Contains(golden, key) {
			t.Errorf("key %q is not in herdr's machine row", key)
		}
	}
}

func TestMachineListIsEmptyWithoutConfig(t *testing.T) {
	t.Setenv("BROKER_REX_CONFIG", t.TempDir()+"/absent.json")
	out, _, code := runCLI(t, "machine", "list", "--json")
	if code != 0 || strings.TrimSpace(out) != "[]" {
		t.Fatalf("exit %d: %q", code, out)
	}
}

func TestConfigRejectsWritableFiles(t *testing.T) {
	cfg := t.TempDir() + "/config.json"
	if err := os.WriteFile(cfg, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cfg, 0o666); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BROKER_REX_CONFIG", cfg)
	_, errOut, code := runCLI(t, "machine", "list", "--json")
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code == 0 || reply.Error.Code != "config_unsafe" {
		t.Fatalf("exit %d: %s", code, errOut)
	}
}

const (
	fakeSession = "session:01a1e2bb-ee7b-7774-a878-abe61cf8c836"
	fakeWindow  = "window:01a1e2bb-ee7b-7774-a878-abe61cf8c837"
)

func fakeBlockID(n int) string { return fmt.Sprintf("block:01a1e2bb-ee7b-7774-a878-abe61cf8c8%02d", n) }

func fakeListServer(t *testing.T, blocks int, fail func(method string, block string) (*apiError, bool)) *fakeControl {
	t.Helper()
	return startFakeControl(t, func(method string, payload json.RawMessage) (any, *apiError, bool) {
		var req struct {
			BlockID string `json:"block_id"`
		}
		_ = json.Unmarshal(payload, &req)
		if apiErr, hang := fail(method, req.BlockID); apiErr != nil || hang {
			return nil, apiErr, hang
		}
		switch method {
		case "session.attach_all":
			return map[string]any{"sessions": []map[string]string{{"session_id": fakeSession, "label": "fake"}}}, nil, false
		case "session.view":
			var list []map[string]string
			for i := 0; i < blocks; i++ {
				list = append(list, map[string]string{"block_id": fakeBlockID(i), "creator_name": terminalCreator, "flavor": terminalFlavor})
			}
			return map[string]any{"active_window_id": fakeWindow, "windows": []any{map[string]any{"window_id": fakeWindow, "layers": []any{map[string]any{"blocks": list}}}}}, nil, false
		case terminalPrefix + "process":
			return map[string]any{"foreground": map[string]any{"pid": 5, "name": "claude", "argv0": "claude"}}, nil, false
		case terminalPrefix + "program_status":
			return map[string]any{"records": []any{}}, nil, false
		case terminalPrefix + "title":
			return map[string]any{"title": "t"}, nil, false
		}
		return map[string]any{}, nil, false
	})
}

func listAgainst(t *testing.T, fake *fakeControl) (stdout, stderr string, code int, elapsed time.Duration) {
	t.Helper()
	t.Setenv("BROKER_REX_SOCKET", fake.sock)
	began := time.Now()
	stdout, stderr, code = runCLI(t, "agent", "list")
	return stdout, stderr, code, time.Since(began)
}

func TestAgentListFailsInsteadOfReturningAPartialListWhenAnythingFails(t *testing.T) {
	broken := apiErrorFor("internal", "boom")
	cases := map[string]func(method, block string) (*apiError, bool){
		"a session view fails": func(m, _ string) (*apiError, bool) { return pick(m == "session.view", broken), false },
		"one block's process fails": func(m, b string) (*apiError, bool) {
			return pick(m == terminalPrefix+"process" && b == fakeBlockID(1), broken), false
		},
		"one block's status fails": func(m, b string) (*apiError, bool) {
			return pick(m == terminalPrefix+"program_status" && b == fakeBlockID(2), broken), false
		},
	}
	for name, fail := range cases {
		t.Run(name, func(t *testing.T) {
			out, errOut, code, _ := listAgainst(t, fakeListServer(t, 3, fail))
			if code == 0 || out != "" {
				t.Fatalf("exit %d with stdout %q: a partial list must not be printed", code, out)
			}
			var reply herdrErrorReply
			decodeJSON(t, errOut, &reply)
			if reply.Error.Code == "" {
				t.Fatalf("no error JSON: %s", errOut)
			}
		})
	}
}

func TestAgentListFailsWhenTheBudgetRunsOut(t *testing.T) {
	fake := fakeListServer(t, 2, func(m, b string) (*apiError, bool) { return nil, m == terminalPrefix+"process" && b == fakeBlockID(1) })
	out, errOut, code, elapsed := listAgainst(t, fake)
	if code == 0 || out != "" {
		t.Fatalf("exit %d with stdout %q after %v", code, out, elapsed)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("the list took %v; the TUI gives up after 3s", elapsed)
	}
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if reply.Error.Code != "list_timeout" {
		t.Fatalf("code %q: %s", reply.Error.Code, errOut)
	}
}

func TestAgentListIgnoresABlockThatVanishedMidListing(t *testing.T) {
	gone := apiErrorFor("not_found", "block not found")
	out, errOut, code, _ := listAgainst(t, fakeListServer(t, 3, func(m, b string) (*apiError, bool) {
		return pick(m == terminalPrefix+"process" && b == fakeBlockID(1), gone), false
	}))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	var reply struct {
		Result struct {
			Agents []struct {
				PaneID string `json:"pane_id"`
			} `json:"agents"`
		} `json:"result"`
	}
	decodeJSON(t, out, &reply)
	var got []string
	for _, a := range reply.Result.Agents {
		got = append(got, a.PaneID)
	}
	if !slices.Equal(got, []string{fakeBlockID(0), fakeBlockID(2)}) {
		t.Fatalf("listed %v", got)
	}
}

func apiErrorFor(code, message string) *apiError { return &apiError{Code: code, Message: message} }

func pick(cond bool, e *apiError) *apiError {
	if cond {
		return e
	}
	return nil
}
