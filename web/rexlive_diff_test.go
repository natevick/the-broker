//go:build rexlive

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const goldenDir = "../rex/testdata/herdr/"

var consumedAgentKeys = []string{"agent", "agent_status", "pane_id", "workspace_id", "terminal_title_stripped", "cwd"}

func golden(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(goldenDir + name)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func assertHerdrReadOnly(t *testing.T, args []string) {
	t.Helper()
	readOnly := slices.Equal(args, []string{"agent", "list"}) || slices.Equal(args, []string{"workspace", "list"}) ||
		slices.Equal(args, []string{"machine", "list", "--json"}) || slices.Equal(args, []string{"--version"}) ||
		len(args) == 4 && args[0] == "pane" && args[1] == "process-info" && args[2] == "--pane" && validHerdrID(args[3])
	if !readOnly {
		t.Fatalf("refusing to run herdr %v: it is not on the read-only allowlist", args)
	}
}

func liveHerdr(t *testing.T, args ...string) []byte {
	t.Helper()
	assertHerdrReadOnly(t, args)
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

func replayHerdr(t *testing.T, replies map[string][]byte) *Herdr {
	t.Helper()
	dir := t.TempDir()
	var script strings.Builder
	script.WriteString("#!/bin/sh\ncase \"$*\" in\n")
	i := 0
	for argv, body := range replies {
		file := filepath.Join(dir, fmt.Sprintf("reply%d", i))
		i++
		if err := os.WriteFile(file, body, 0o600); err != nil {
			t.Fatal(err)
		}
		script.WriteString(fmt.Sprintf("%q) cat %s;;\n", argv, file))
	}
	script.WriteString("*) echo '{\"error\":{\"code\":\"unexpected\",\"message\":\"no replay\"}}' >&2; exit 2;;\nesac\n")
	bin := filepath.Join(dir, "herdr")
	if err := os.WriteFile(bin, []byte(script.String()), 0o700); err != nil {
		t.Fatal(err)
	}
	return newHerdr(bin, nil)
}

func jsonTypes(m map[string]any) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[k] = fmt.Sprintf("%T", v)
	}
	return out
}

func agentRows(t *testing.T, raw []byte) (wrapper map[string]string, rows []map[string]any) {
	t.Helper()
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, raw)
	}
	result, _ := top["result"].(map[string]any)
	wrapper = map[string]string{"id": fmt.Sprintf("%T", top["id"]), "result": fmt.Sprintf("%T", top["result"]), "result.type": fmt.Sprintf("%T", result["type"]), "result.agents": fmt.Sprintf("%T", result["agents"])}
	list, _ := result["agents"].([]any)
	for _, row := range list {
		rows = append(rows, row.(map[string]any))
	}
	return wrapper, rows
}

func checkConsumedKeys(t *testing.T, source string, rows []map[string]any) {
	t.Helper()
	if len(rows) == 0 {
		t.Fatalf("%s: no agent rows to compare", source)
	}
	for _, row := range rows {
		types := jsonTypes(row)
		for _, key := range consumedAgentKeys {
			if types[key] != "string" {
				t.Errorf("%s: row key %q has type %q, the broker reads a string", source, key, types[key])
			}
		}
	}
}

func viewShape(v PaneView) map[string]bool {
	return map[string]bool{"workspace": v.Workspace != "", "pane": v.Pane != "", "agent": v.Agent != "", "state": v.State != "", "title": v.Title != "", "cwd": v.Cwd != ""}
}

func checkViewDomain(t *testing.T, source string, v PaneView) {
	t.Helper()
	if !validHerdrID(v.Pane) || !slices.Contains(herdrStates, v.State) || v.Agent == "" || v.Workspace == "" || (v.Cwd != "" && validCwd(v.Cwd) != nil) {
		t.Errorf("%s: row outside the value domain: %+v", source, v)
	}
}

func TestRexDiffAgentListAndWorkspaceListFeedTheSameBrokerParsersWithTheSameFields(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	work := t.TempDir()
	r.setAgent("ready", "REXFAKE_TITLE='claude · resume'")
	pane := r.newAgent(h, "Broker", work)
	adapterAgents, err := h.output(context.Background(), "", "agent", "list")
	if err != nil {
		t.Fatal(err)
	}
	adapterWorkspaces, err := h.output(context.Background(), "", "workspace", "list")
	if err != nil {
		t.Fatal(err)
	}

	sources := map[string][2][]byte{
		"golden herdr 0.9.5": {golden(t, "agent-list.json"), golden(t, "workspace-list.json")},
		"live local herdr":   {liveHerdr(t, "agent", "list"), liveHerdr(t, "workspace", "list")},
		"broker-rex":         {adapterAgents, adapterWorkspaces},
	}
	var shapes = map[string]map[string]bool{}
	var wrappers = map[string]map[string]string{}
	for name, pair := range sources {
		wrapper, rows := agentRows(t, pair[0])
		checkConsumedKeys(t, name, rows)
		wrappers[name] = wrapper
		views := parsePanes(pair[0], "", parseWorkspaceLabels(pair[1]))
		if len(views) != len(rows) || len(views) == 0 {
			t.Fatalf("%s: parsePanes kept %d of %d rows", name, len(views), len(rows))
		}
		for _, v := range views {
			checkViewDomain(t, name, v)
		}
		shapes[name] = viewShape(views[0])
		if name == "broker-rex" && (views[0].Pane != pane || views[0].Workspace != "Broker" || views[0].Title != "claude · resume" || views[0].Cwd != work) {
			t.Fatalf("broker-rex row %+v", views[0])
		}
	}
	for name := range sources {
		if !slices.Equal(jsonKV(wrappers[name]), jsonKV(wrappers["golden herdr 0.9.5"])) {
			t.Errorf("%s: wrapper types %v differ from herdr's %v", name, wrappers[name], wrappers["golden herdr 0.9.5"])
		}
		if fmt.Sprint(shapes[name]) != fmt.Sprint(shapes["golden herdr 0.9.5"]) {
			t.Errorf("%s: populated fields %v differ from herdr's %v", name, shapes[name], shapes["golden herdr 0.9.5"])
		}
	}

	_, herdrRows := agentRows(t, sources["golden herdr 0.9.5"][0])
	_, rexRows := agentRows(t, adapterAgents)
	herdrKeys, rexKeys := keysOf(herdrRows[0]), keysOf(rexRows[0])
	t.Logf("keys only herdr emits (the broker does not read them): %v", subtract(herdrKeys, rexKeys))
	t.Logf("keys only broker-rex emits: %v", subtract(rexKeys, herdrKeys))
	for _, key := range subtract(herdrKeys, rexKeys) {
		if slices.Contains(consumedAgentKeys, key) {
			t.Errorf("herdr row key %q is read by the broker but missing from broker-rex rows", key)
		}
	}
}

func TestRexDiffWorkspaceListKeysAndTypesMatchHerdr(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	r.newShell(h, "Broker", t.TempDir())
	rex, err := h.output(context.Background(), "", "workspace", "list")
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string][]byte{"golden": golden(t, "workspace-list.json"), "live herdr": liveHerdr(t, "workspace", "list"), "broker-rex": rex} {
		var top struct {
			Result struct {
				Workspaces []map[string]any `json:"workspaces"`
			} `json:"result"`
		}
		if err := json.Unmarshal(raw, &top); err != nil || len(top.Result.Workspaces) == 0 {
			t.Fatalf("%s: %v %s", name, err, raw)
		}
		for _, w := range top.Result.Workspaces {
			if jsonTypes(w)["workspace_id"] != "string" || jsonTypes(w)["label"] != "string" {
				t.Errorf("%s: workspace row %v", name, w)
			}
		}
		labels := parseWorkspaceLabels(raw)
		if len(labels) != len(top.Result.Workspaces) {
			t.Errorf("%s: parseWorkspaceLabels kept %d of %d", name, len(labels), len(top.Result.Workspaces))
		}
	}
}

func TestRexDiffCreatedPaneParsesToTheSameFieldsAsHerdrsReply(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	work := t.TempDir()
	out, _, err := h.exec(context.Background(), herdrCreateTimeout, "", "workspace", "create", "--cwd", work, "--label", "diff", "--no-focus")
	if err != nil {
		t.Fatal(err)
	}
	herdrPane, herdrCwd, herdrOK := parseCreatedPane([]byte(fakeCreated("/srv/app")))
	rexPane, rexCwd, rexOK := parseCreatedPane(out)
	if !herdrOK || !rexOK || !validHerdrID(herdrPane) || !validHerdrID(rexPane) || herdrCwd != "/srv/app" || rexCwd != work {
		t.Fatalf("herdr (%q %q %v) rex (%q %q %v)", herdrPane, herdrCwd, herdrOK, rexPane, rexCwd, rexOK)
	}
}

func TestRexDiffProcessInfoParsesToTheSameNamesAsHerdr(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	pane := r.newAgent(h, "procinfo", t.TempDir())
	rexNames, err := h.ForegroundNames(context.Background(), "", pane)
	if err != nil {
		t.Fatal(err)
	}

	livePane := ""
	if _, rows := agentRows(t, liveHerdr(t, "agent", "list")); len(rows) > 0 {
		livePane, _ = rows[0]["pane_id"].(string)
	}
	replies := map[string][]byte{"pane process-info --pane wA:p3": golden(t, "process-info.json")}
	if livePane != "" {
		replies["pane process-info --pane "+livePane] = liveHerdr(t, "pane", "process-info", "--pane", livePane)
	}
	for argv, raw := range replies {
		pane := strings.TrimPrefix(argv, "pane process-info --pane ")
		names, err := replayHerdr(t, map[string][]byte{argv: raw}).ForegroundNames(context.Background(), "", pane)
		if err != nil || len(names) == 0 || slices.Contains(names, "") {
			t.Fatalf("herdr %s: names %q err %v", pane, names, err)
		}
		if onlyClaude(names) != onlyClaude(rexNames) {
			t.Errorf("the wheel gate disagrees: herdr %q (%v) vs broker-rex %q (%v)", names, onlyClaude(names), rexNames, onlyClaude(rexNames))
		}
	}
}

func TestRexDiffErrorsHaveHerdrsShapeAndExitNonZero(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	_, stderr, err := h.exec(context.Background(), herdrListTimeout, "", "agent", "prompt", "block:00000000-0000-0000-0000-000000000000", "hi")
	rex, ok := parseHerdrError(stderr)
	if err == nil || !ok || rex.Error.Code == "" || rex.Error.Message == "" {
		t.Fatalf("broker-rex error: %v %q", err, stderr)
	}
	herdrOut := liveHerdrError(t)
	if reply, ok := parseHerdrError(herdrOut); !ok || reply.Error.Code == "" || reply.Error.Message == "" {
		t.Fatalf("herdr error %q is not in the shape the broker parses", herdrOut)
	}
}

func liveHerdrError(t *testing.T) []byte {
	t.Helper()
	liveHerdr(t, "--version")
	args := []string{"pane", "process-info", "--pane", "w999:p999"}
	assertHerdrReadOnly(t, args)
	bin, err := exec.LookPath("herdr")
	if err != nil {
		t.Skip("no herdr on PATH")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err == nil {
		t.Skip("the live herdr answered for a pane that cannot exist")
	}
	return []byte(stderr.String())
}

func keysOf(m map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func jsonKV(m map[string]string) []string {
	var out []string
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	slices.Sort(out)
	return out
}

func subtract(a, b []string) []string {
	var out []string
	for _, k := range a {
		if !slices.Contains(b, k) {
			out = append(out, k)
		}
	}
	return out
}
