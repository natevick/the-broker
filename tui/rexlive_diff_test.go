//go:build rexlive

package main

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"
)

var sessionStates = []string{"idle", "working", "blocked", "done", "unknown"}

func goldenFile(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile("../rex/testdata/herdr/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func liveHerdrOutput(t *testing.T, args ...string) []byte {
	t.Helper()
	allowed := [][]string{{"agent", "list"}, {"workspace", "list"}, {"machine", "list", "--json"}}
	if !slices.ContainsFunc(allowed, func(a []string) bool { return slices.Equal(a, args) }) {
		t.Fatalf("refusing to run herdr %v on the live herdr: not on the read-only allowlist", args)
	}
	bin, err := exec.LookPath("herdr")
	if err != nil {
		t.Skip("no herdr on PATH")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, args...).Output()
	if err != nil {
		t.Skipf("the live herdr does not answer %v: %v", args, err)
	}
	return out
}

func sessionShape(p paneSession) []bool {
	return []bool{p.Workspace != "", p.WorkspaceID != "", p.PaneID != "", p.Agent != "", p.Status != "", p.Title != ""}
}

func TestRexDiffTUIParsersReadAdapterOutputLikeHerdrOutput(t *testing.T) {
	r := startRexLive(t)
	r.setAgent("ready", "REXFAKE_TITLE='claude · resume'")
	r.newAgent("Broker", t.TempDir())

	sources := map[string][2][]byte{
		"golden herdr 0.9.5": {goldenFile(t, "agent-list.json"), goldenFile(t, "workspace-list.json")},
		"live local herdr":   {liveHerdrOutput(t, "agent", "list"), liveHerdrOutput(t, "workspace", "list")},
		"broker-rex":         {[]byte(r.mustAdapter("agent", "list")), []byte(r.mustAdapter("workspace", "list"))},
	}
	var reference []bool
	for _, name := range []string{"golden herdr 0.9.5", "live local herdr", "broker-rex"} {
		pair := sources[name]
		rows := parseAgents(pair[0], "", parseWorkspaces(pair[1]))
		if len(rows) == 0 {
			t.Fatalf("%s: parseAgents kept no rows", name)
		}
		for _, row := range rows {
			if badHerdrToken(row.PaneID) || !slices.Contains(sessionStates, row.Status) || row.Agent == "" || row.Workspace == "" || row.WorkspaceID == "" {
				t.Errorf("%s: row outside the value domain: %+v", name, row)
			}
		}
		if reference == nil {
			reference = sessionShape(rows[0])
		}
		if got := sessionShape(rows[0]); !slices.Equal(got, reference) {
			t.Errorf("%s: populated fields %v differ from herdr's %v", name, got, reference)
		}
		if len(parseWorkspaces(pair[1])) == 0 {
			t.Errorf("%s: parseWorkspaces found no labels", name)
		}
	}
}

func TestRexDiffMachineListParsesToTheSameLabelsAsHerdr(t *testing.T) {
	r := startRexLive(t)
	r.addMachine("agent", "agent-local", "/usr/local/bin/broker-rex")
	herdrLabels := parseMachines(goldenFile(t, "machine-list.json"))
	rexLabels := parseMachines([]byte(r.mustAdapter("machine", "list", "--json")))
	if !slices.Equal(herdrLabels, []string{"agent"}) || !slices.Equal(rexLabels, herdrLabels) {
		t.Fatalf("herdr %q, broker-rex %q", herdrLabels, rexLabels)
	}
	if live := parseMachines(liveHerdrOutput(t, "machine", "list", "--json")); len(live) > 0 && badHerdrToken(live[0]) {
		t.Fatalf("live herdr machine label %q", live[0])
	}
}
