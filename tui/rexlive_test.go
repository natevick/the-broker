//go:build rexlive

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type statusRow struct {
	Agent  string
	Status string
}

func (r *rexLive) agentRowFor(block string) (statusRow, bool) {
	r.t.Helper()
	var list struct {
		Result struct {
			Agents []struct {
				Agent  string `json:"agent"`
				Status string `json:"agent_status"`
				PaneID string `json:"pane_id"`
			} `json:"agents"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(r.mustAdapter("agent", "list")), &list); err != nil {
		r.t.Fatal(err)
	}
	for _, a := range list.Result.Agents {
		if a.PaneID == block {
			return statusRow{a.Agent, a.Status}, true
		}
	}
	return statusRow{}, false
}

func (r *rexLive) waitAgent(block string, want statusRow, present bool) {
	r.t.Helper()
	var got statusRow
	var ok bool
	waitRex(r.t, "agent row", func() bool {
		got, ok = r.agentRowFor(block)
		return ok == present && (!present || got == want)
	})
}

func TestRexLiveSignalFromTheTUIBecomesAProgramStatusOnItsOwnBlock(t *testing.T) {
	r := startRexLive(t)
	dir := t.TempDir()
	block := r.newShell("approve", dir)
	r.runHelper(block, "signal", dir)
	if !awaitFile(filepath.Join(dir, "blocked-sent")) {
		t.Fatalf("the TUI helper did not start; screen:\n%s", r.capture(block))
	}
	r.waitAgent(block, statusRow{"broker-approve", "blocked"}, true)

	var status struct {
		Records []struct {
			State string `json:"state"`
			App   string `json:"app"`
			Msg   string `json:"msg"`
		} `json:"records"`
	}
	if err := json.Unmarshal([]byte(r.mustRex("block", "call", "-b", block, "program_status")), &status); err != nil || len(status.Records) != 1 {
		t.Fatalf("program status %+v err %v", status, err)
	}
	if rec := status.Records[0]; rec.State != "blocked" || rec.App != "broker-approve" || rec.Msg != "1 pending · natevick/the-broker ⚷gh" {
		t.Fatalf("record %+v", rec)
	}

	touch(dir, "go-idle")
	r.waitAgent(block, statusRow{"broker-approve", "idle"}, true)
	touch(dir, "go-release")
	r.waitAgent(block, statusRow{}, false)
	if !awaitFile(filepath.Join(dir, "released")) {
		t.Fatal("the helper did not finish")
	}
}

// Focus reports restart the typing guard. rex counts a new terminal as focused,
// so the out comes first.
func TestRexLiveFocusEventsReachTheTUI(t *testing.T) {
	r := startRexLive(t)
	dir := t.TempDir()
	block := r.newShell("focus", dir)
	r.runHelper(block, "focus", dir)
	if !awaitFile(filepath.Join(dir, "up")) {
		t.Fatalf("the probe did not start; screen:\n%s", r.capture(block))
	}
	for _, action := range []string{"out", "in"} {
		waitRex(t, "focus "+action, func() bool {
			r.mustRex("api", "call", "-s", sessionByBlock[block], "block.event", `{"block_id":"`+block+`","event":{"type":"focus","payload":{"action":"`+action+`"}}}`)
			time.Sleep(100 * time.Millisecond)
			_, err := os.Stat(filepath.Join(dir, action))
			return err == nil
		})
	}
}

// With no app connected, so a report does not mean the user is here.
func TestRexLiveAFocusReportNeedsNoApp(t *testing.T) {
	r := startRexLive(t)
	dir := t.TempDir()
	block := r.newShell("focus", dir)
	r.runHelper(block, "focus", dir)
	if !awaitFile(filepath.Join(dir, "up")) {
		t.Fatalf("the probe did not start; screen:\n%s", r.capture(block))
	}
	session := sessionByBlock[block]
	r.mustRex("split", "-s", session)
	waitRex(t, "focus out", func() bool { _, err := os.Stat(filepath.Join(dir, "out")); return err == nil })
	r.mustRex("api", "call", "-s", session, "session.focus_block", `{"block_id":"`+block+`"}`)
	waitRex(t, "focus in", func() bool { _, err := os.Stat(filepath.Join(dir, "in")); return err == nil })
}

func TestRexLiveSessionsListShowsAgentPanesWithWorkspaceLabelAndTitle(t *testing.T) {
	r := startRexLive(t)
	r.useAdapterEnv(t)
	r.setAgent("ready", "REXFAKE_TITLE='⠋ fix login'")
	work := t.TempDir()
	agent := r.newAgent("Broker", work)
	r.newShell("plain", work)

	rows, err := herdrSessions{bin: r.adapter}.List()
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows %+v err %v", rows, err)
	}
	row := rows[0]
	if row.Machine != "" || row.Workspace != "Broker" || !strings.HasPrefix(row.WorkspaceID, "session:") || row.PaneID != agent || row.Agent != "claude" || row.Status != "idle" || row.Title != "fix login" {
		t.Fatalf("row %+v", row)
	}
	if got := paneHeadline(row); got != "Broker" {
		t.Fatalf("headline %q", got)
	}
}

func TestRexLiveSessionsListSkipsAnUnreachableMachineFromTheAdapterConfig(t *testing.T) {
	r := startRexLive(t)
	r.useAdapterEnv(t)
	r.newAgent("Local", t.TempDir())
	r.addMachine("ghost", "no-such-host.invalid", "/usr/local/bin/broker-rex")

	machines := parseMachines([]byte(r.mustAdapter("machine", "list", "--json")))
	if !slices.Equal(machines, []string{"ghost"}) {
		t.Fatalf("machines %q", machines)
	}
	start := time.Now()
	rows, err := herdrSessions{bin: r.adapter}.List()
	if err != nil || len(rows) != 1 || rows[0].Machine != "" {
		t.Fatalf("rows %+v err %v", rows, err)
	}
	if took := time.Since(start); took > 9*time.Second {
		t.Fatalf("an unreachable machine stalled the listing for %s", took)
	}
}

func TestRexLiveFocusJumpsToTheAgentsWindowWithoutAnApp(t *testing.T) {
	r := startRexLive(t)
	r.useAdapterEnv(t)
	agent := r.newAgent("Focus", t.TempDir())
	session := sessionByBlock[agent]
	other := strings.TrimSpace(r.mustRex("window", "new", "-s", session))
	inspect := func() string { return r.mustRex("session", "inspect", session, "--json") }
	if !strings.Contains(inspect(), `"active_window_id": "`+other+`"`) {
		t.Fatalf("the second window is not active:\n%s", inspect())
	}

	rows, err := herdrSessions{bin: r.adapter}.List()
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows %+v err %v", rows, err)
	}
	if err := (herdrSessions{bin: r.adapter}).Focus(rows[0]); err != nil {
		t.Fatalf("focus failed with no app connected: %v", err)
	}
	waitRex(t, "the agent's window to become active", func() bool { return !strings.Contains(inspect(), `"active_window_id": "`+other+`"`) })
	if err := (herdrSessions{bin: r.adapter}).Focus(paneSession{PaneID: "block:00000000-0000-0000-0000-000000000000"}); err == nil {
		t.Fatal("focusing a block that does not exist must fail")
	}
}

func TestRexLiveABlockClaimedThroughREXBLOCKLinksToItsSessionRow(t *testing.T) {
	if _, err := os.Stat("../node_modules/.bin/tsx"); err != nil {
		t.Skip("run aube ci in the repo root first: the broker e2e harness needs tsx")
	}
	r := startRexLive(t)
	r.useAdapterEnv(t)
	work := t.TempDir()
	agent := r.newAgent("Claim", work)
	shell := r.newShell("plain", work)
	r.send(shell, "echo CLAIM-$REX_BLOCK\r")
	waitRex(t, "the shell to print its REX_BLOCK", func() bool { return strings.Contains(r.capture(shell), "CLAIM-"+shell) })

	frame := filepath.Join(t.TempDir(), "frame.json")
	cmd := exec.Command("bash", "../test/rex_claim_e2e_test.sh")
	cmd.Env = append(os.Environ(), "REX_E2E_BLOCK="+agent, "REX_E2E_FRAME_OUT="+frame)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the client -> broker -> wire harness failed: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(frame)
	if err != nil {
		t.Fatal(err)
	}
	var ev event
	if err := json.Unmarshal(raw, &ev); err != nil || ev.Session == nil || ev.Session.HerdrPane != agent {
		t.Fatalf("frame %s parsed to %+v err %v", raw, ev.Session, err)
	}
	rows, err := herdrSessions{bin: r.adapter}.List()
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows %+v err %v", rows, err)
	}
	if n := (model{reqs: []event{ev}}).pendingFor(rows[0]); n != 1 {
		t.Fatalf("the pending approval did not link to the session row (pendingFor=%d)", n)
	}
}
