package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const sampleAgents = `{"id":"cli:agent:list","result":{"agents":[
 {"agent":"claude","agent_status":"working","pane_id":"w1:p1","workspace_id":"w1","terminal_title_stripped":"Fix the build"},
 {"agent":"grok","agent_status":"blocked","pane_id":"w1:p2","workspace_id":"w2","terminal_title_stripped":"Needs input"}
],"type":"agent_list"}}`

const sampleWorkspaces = `{"result":{"workspaces":[{"workspace_id":"w1","label":"~"},{"workspace_id":"w2","label":"approvals"}]}}`

func TestHerdrValidIDsAreStrict(t *testing.T) {
	for _, ok := range []string{"w1:p1", "w12:p3", "agent", "a.b_c-d", strings.Repeat("a", 64)} {
		if !validHerdrID(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "-w1", "--machine", "w1 p1", "w1:p1\n", "w1:p1;rm", "$(x)", "a/b", "é", "w1\x00", strings.Repeat("a", 65), "\x1b[31m"} {
		if validHerdrID(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestAttachArgvIsFixedAndRunsWithoutAShell(t *testing.T) {
	h := newHerdr("/opt/herdr/bin/herdr", []string{"agent"})
	local, err := h.AttachCmd("", "w1:p1")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(local.Args, []string{"/opt/herdr/bin/herdr", "agent", "attach", "w1:p1", "--takeover"}) || local.Path != "/opt/herdr/bin/herdr" {
		t.Fatalf("local argv %q path %q", local.Args, local.Path)
	}
	if _, err := h.AttachCmd("agent", "w2:p9"); err == nil {
		t.Fatal("a remote attach without an ssh target must be refused (herdr cannot attach over --machine)")
	}
	h.WithAttachSSH(map[string]string{"agent": "agent-local", "other": "x", "mac": "-oProxyCommand=sh"})
	remote, err := h.AttachCmd("agent", "w2:p9")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/usr/bin/ssh", "-tt", "-o", "BatchMode=yes", "-o", "ForwardAgent=no", "-o", "ForwardX11=no",
		"-o", "ClearAllForwardings=yes", "-o", "PermitLocalCommand=no", "agent-local", "--", "env", "COLORTERM=truecolor", "herdr", "agent", "attach", "w2:p9", "--takeover"}
	if !slices.Equal(remote.Args, want) || remote.Path != "/usr/bin/ssh" {
		t.Fatalf("remote argv %q path %q", remote.Args, remote.Path)
	}
	if _, ok := h.attachSSH["other"]; ok {
		t.Fatal("an attach target for an unconfigured machine was kept")
	}
	for _, cmd := range []string{local.Path, remote.Path} {
		if slices.Contains([]string{"sh", "bash", "zsh", "dash", "fish", "ksh"}, filepath.Base(cmd)) {
			t.Fatalf("a shell is the command: %s", cmd)
		}
	}
}

func TestAttachRefusesIdsAndMachinesThatDoNotComeFromTheConfigOrAreNotIDs(t *testing.T) {
	h := newHerdr("herdr", []string{"agent"})
	cases := []struct{ machine, pane string }{
		{"", ""}, {"", "-w1"}, {"", "--help"}, {"", "w1:p1; rm -rf /"}, {"", "w1:p1\n--takeover"}, {"", "$(id)"}, {"", "`id`"},
		{"evil", "w1:p1"}, {"AGENT", "w1:p1"}, {"agent ", "w1:p1"}, {"--machine", "w1:p1"}, {"agent,evil", "w1:p1"},
	}
	for _, c := range cases {
		if cmd, err := h.AttachCmd(c.machine, c.pane); err == nil {
			t.Errorf("machine %q pane %q produced %q", c.machine, c.pane, cmd.Args)
		}
	}
}

func TestHerdrRunsEachCallWithItsExactArgvAndNothingElse(t *testing.T) {
	dir := newFakeHerdrDir(t)
	dir.write("agents.json", sampleAgents)
	dir.write("workspaces.json", sampleWorkspaces)
	h := dir.herdr("agent")
	if _, err := h.List(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := h.List(t.Context(), "agent"); err != nil {
		t.Fatal(err)
	}
	var got [][]string
	for _, c := range dir.calls() {
		got = append(got, c.Args)
	}
	want := [][]string{{"agent", "list"}, {"workspace", "list"}, {"--machine", "agent", "agent", "list"}, {"--machine", "agent", "workspace", "list"}}
	if len(got) != len(want) {
		t.Fatalf("calls %q", got)
	}
	for i := range want {
		if !slices.Equal(got[i], want[i]) {
			t.Fatalf("call %d is %q, want %q", i, got[i], want[i])
		}
	}
}

func TestHerdrNeverRunsForAMachineThatIsNotConfigured(t *testing.T) {
	dir := newFakeHerdrDir(t)
	h := dir.herdr("agent")
	for _, machine := range []string{"evil", "-x", "agent;id", "AGENT"} {
		if _, err := h.List(t.Context(), machine); err == nil {
			t.Errorf("listed %q", machine)
		}
	}
	if len(dir.calls()) != 0 {
		t.Fatalf("herdr ran: %v", dir.calls())
	}
}

func TestHerdrChildSeesOnlyAnAllowlistedEnvironment(t *testing.T) {
	t.Setenv("BROKER_WEB_OWNER", "secret-owner")
	t.Setenv("TS_AUTHKEY", "tskey-secret")
	t.Setenv("BROKER_APPROVE_SOCKET", "/run/x")
	t.Setenv("COLORTERM", "24bit")
	t.Setenv("HERDR_SOCKET_PATH", "/tmp/herdr.sock")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/agent.sock")
	for _, name := range []string{"TS_AUTH_KEY", "BROKER_WEB_STATE", "OP_SERVICE_ACCOUNT_TOKEN", "GH_TOKEN", "AWS_SECRET_ACCESS_KEY", "ANTHROPIC_API_KEY"} {
		t.Setenv(name, "secret-"+name)
	}
	dir := newFakeHerdrDir(t)
	h := dir.herdr()
	if _, err := h.List(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	env := dir.calls()[0].Env
	for _, leaked := range []string{"BROKER_WEB_OWNER", "TS_AUTHKEY", "TS_AUTH_KEY", "BROKER_WEB_STATE", "OP_SERVICE_ACCOUNT_TOKEN", "GH_TOKEN", "AWS_SECRET_ACCESS_KEY", "ANTHROPIC_API_KEY", "BROKER_APPROVE_SOCKET", "SSH_AUTH_SOCK"} {
		if slices.Contains(env, leaked) {
			t.Errorf("the child inherited %s", leaked)
		}
	}
	for _, kept := range []string{"TERM", "COLORTERM", "HOME", "PATH", "HERDR_SOCKET_PATH"} {
		if !slices.Contains(env, kept) {
			t.Errorf("the child lost %s", kept)
		}
	}
	child := newHerdr("herdr", nil).env()
	if !slices.Contains(child, "TERM=xterm-256color") || !slices.Contains(child, "COLORTERM=truecolor") {
		t.Fatalf("TERM and COLORTERM %q", child)
	}
	if slices.Contains(child, "COLORTERM=24bit") {
		t.Fatalf("the inherited COLORTERM leaked: %q", child)
	}
}

func TestHerdrListFailuresAreGenericAndBounded(t *testing.T) {
	dir := newFakeHerdrDir(t)
	h := dir.herdr("agent")
	dir.setEnv(h, "BW_FAKE_FAIL=agent")
	_, err := h.List(t.Context(), "agent")
	if err == nil || strings.Contains(err.Error(), "secret") || !strings.Contains(err.Error(), "status 3") {
		t.Fatalf("error %v", err)
	}
	hang := dir.herdr()
	dir.setEnv(hang, "BW_FAKE_HANG=1")
	hang.timeout = 150 * time.Millisecond
	start := time.Now()
	if _, err := hang.List(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "in time") || time.Since(start) > 3*time.Second {
		t.Fatalf("hang: %v after %s", err, time.Since(start))
	}
	flood := dir.herdr()
	dir.setEnv(flood, "BW_FAKE_FLOOD=1")
	if _, err := flood.output(t.Context(), "", "x"); err == nil {
		t.Fatal("a 2 MiB answer was accepted")
	}
	missing := newHerdr(filepath.Join(dir.dir, "no-such-herdr"), nil)
	if _, err := missing.List(t.Context(), ""); err == nil {
		t.Fatal("a missing binary listed panes")
	}
}

func TestParsePanesSanitizesAndKeepsOnlyValidIDs(t *testing.T) {
	raw := `{"result":{"agents":[
	 {"agent":"cla\u001b[31mude","agent_status":"blocked","pane_id":"w1:p1","workspace_id":"w1","terminal_title_stripped":"<img src=x onerror=alert(1)>\u202e evil\u0007"},
	 {"agent":"x","agent_status":"exploding","pane_id":"w1:p2","workspace_id":"-w9","terminal_title_stripped":"t"},
	 {"agent":"x","agent_status":"idle","pane_id":"--help","workspace_id":"w1"},
	 {"agent":"x","agent_status":"idle","pane_id":"w1:p3\nx","workspace_id":"w1"},
	 {"agent":"x","agent_status":"idle","pane_id":"","workspace_id":"w1"}
	]}}`
	got := parsePanes([]byte(raw), "agent", map[string]string{"w1": "lab\u001b]0;x\u0007el"})
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	first := got[0]
	if first.Machine != "agent" || first.Pane != "w1:p1" || first.State != "blocked" || first.Workspace != "lab]0;xel" || first.Agent != "cla[31mude" {
		t.Fatalf("%+v", first)
	}
	if strings.ContainsAny(first.Title, "\x1b\x07\u202e") || !strings.Contains(first.Title, "<img") {
		t.Fatalf("title %q must be control-free text and left as text", first.Title)
	}
	if got[1].State != "unknown" || got[1].Workspace != "" {
		t.Fatalf("%+v", got[1])
	}
	if parsePanes([]byte("not json"), "", nil) != nil {
		t.Fatal("garbage parsed")
	}
	if got := parsePanes([]byte(`{"agents":[{"agent":"a","agent_status":"idle","pane_id":"w3:p1"}]}`), "", nil); len(got) != 1 {
		t.Fatalf("top-level agents shape: %+v", got)
	}
}

func TestHerdrListJoinsWorkspaceLabelsFromTheSecondCall(t *testing.T) {
	dir := newFakeHerdrDir(t)
	dir.write("agents.json", sampleAgents)
	dir.write("workspaces.json", sampleWorkspaces)
	got, err := dir.herdr().List(t.Context(), "")
	if err != nil || len(got) != 2 {
		t.Fatalf("%v %+v", err, got)
	}
	if got[0].Workspace != "~" || got[1].Workspace != "approvals" || got[1].State != "blocked" || got[0].Title != "Fix the build" {
		t.Fatalf("%+v", got)
	}
}

func TestConfigReadsHerdrSettingsAndRefusesBadOnes(t *testing.T) {
	env := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	c, err := loadConfig(env(map[string]string{"BROKER_WEB_HERDR_MACHINES": " agent, agent ,,mac.local ", "BROKER_WEB_HERDR_BIN": "/opt/herdr"}), "/home/x")
	if err != nil || !slices.Equal(c.HerdrMachines, []string{"agent", "mac.local"}) || c.HerdrBin != "/opt/herdr" {
		t.Fatalf("%+v %v", c, err)
	}
	c, err = loadConfig(env(nil), "/home/x")
	if err != nil || len(c.HerdrMachines) != 0 || c.HerdrBin != "herdr" || c.terminalAuditPath() != "/home/x/.local/state/broker-web/terminal-audit.jsonl" {
		t.Fatalf("%+v %v", c, err)
	}
	for _, bad := range []string{"-agent", "no rm", "a;b", "agent\nevil", strings.Repeat("a", 65), "$(id)"} {
		if _, err := loadConfig(env(map[string]string{"BROKER_WEB_HERDR_MACHINES": "agent," + bad}), "/home/x"); err == nil {
			t.Errorf("machine label %q accepted", bad)
		}
	}
	if _, err := loadConfig(env(map[string]string{"BROKER_WEB_HERDR_BIN": "herdr"}), "/home/x"); err == nil {
		t.Error("a relative herdr path was accepted")
	}
}

func TestOnlyHerdrGoAndTheChatAndUploadRunnersStartProcessesAndNothingUsesAShell(t *testing.T) {
	spawn := regexp.MustCompile(`exec\.Command|exec\.CommandContext|os\.StartProcess|syscall\.Exec|syscall\.ForkExec`)
	shell := regexp.MustCompile(`"(/bin/)?(ba|z|da|k)?sh"|"-c"|/bin/sh|bash`)
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range sources {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		raw, _ := os.ReadFile(f)
		src := string(raw)
		if spawn.MatchString(src) && f != "herdr.go" && f != "chatrun.go" && f != "upload.go" {
			t.Errorf("%s starts a process; only herdr.go, chatrun.go and upload.go may", f)
		}
		if shell.MatchString(src) {
			t.Errorf("%s mentions a shell", f)
		}
	}
	herdr, _ := os.ReadFile("herdr.go")
	if n := len(spawn.FindAllString(string(herdr), -1)); n != 2 {
		t.Errorf("herdr.go has %d process starts, want the attach and the list", n)
	}
	chat, _ := os.ReadFile("chatrun.go")
	if n := len(spawn.FindAllString(string(chat), -1)); n != 2 {
		t.Errorf("chatrun.go has %d process starts, want the ssh turn and the ssh pkill", n)
	}
	upload, _ := os.ReadFile("upload.go")
	if n := len(spawn.FindAllString(string(upload), -1)); n != 1 {
		t.Errorf("upload.go has %d process starts, want the one ssh upload", n)
	}
}

func TestCappedBufferRefusesOversizeOutput(t *testing.T) {
	var b cappedBuffer
	if _, err := b.Write(make([]byte, herdrMaxOutput)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Write([]byte("x")); err == nil || !b.overflow {
		t.Fatal("overflow accepted")
	}
}

func TestHerdrVersionRunsOnlyDashDashVersion(t *testing.T) {
	dir := newFakeHerdrDir(t)
	got, err := dir.herdr("agent").Version(t.Context())
	if err != nil || got != "herdr 0.9.3" {
		t.Fatalf("%q %v", got, err)
	}
	calls := dir.calls()
	if len(calls) != 1 || !slices.Equal(calls[0].Args, []string{"--version"}) {
		t.Fatalf("calls %v", calls)
	}
	if _, err := newHerdr(filepath.Join(dir.dir, "missing"), nil).Version(t.Context()); err == nil {
		t.Fatal("a missing binary reported a version")
	}
}

func TestConfigDefaultsHerdrToTheMiseShimOnlyWhenItIsAnExecutableThatExists(t *testing.T) {
	env := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	home := shortTempDir(t)
	shim := filepath.Join(home, ".local", "share", "mise", "shims", "herdr")
	if c, _ := loadConfig(env(nil), home); c.HerdrBin != "herdr" {
		t.Fatalf("no shim yet: %q", c.HerdrBin)
	}
	if err := os.MkdirAll(filepath.Dir(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(home, "herdr-real")
	if err := os.WriteFile(real, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, shim); err != nil {
		t.Fatal(err)
	}
	if c, _ := loadConfig(env(nil), home); c.HerdrBin != shim {
		t.Fatalf("a symlinked executable shim was not used: %q", c.HerdrBin)
	}
	if c, _ := loadConfig(env(map[string]string{"BROKER_WEB_HERDR_BIN": "/opt/herdr"}), home); c.HerdrBin != "/opt/herdr" {
		t.Fatalf("the env var must win: %q", c.HerdrBin)
	}
	if err := os.Chmod(real, 0o644); err != nil {
		t.Fatal(err)
	}
	if c, _ := loadConfig(env(nil), home); c.HerdrBin != "herdr" {
		t.Fatalf("a non-executable shim was used: %q", c.HerdrBin)
	}
}

func TestApprovalMachinesAreOnlyThoseNamedAndNeverIncludeLocal(t *testing.T) {
	env := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	load := func(kv map[string]string) (Config, error) { return loadConfig(env(kv), "/home/x") }
	if c, err := load(nil); err != nil || len(c.ApprovalMachines) != 0 {
		t.Fatalf("no machines configured: %v %v", c.ApprovalMachines, err)
	}
	if c, err := load(map[string]string{"BROKER_WEB_HERDR_MACHINES": "agent,mac"}); err != nil || len(c.ApprovalMachines) != 0 {
		t.Fatalf("unset must mean none, not every herdr machine: %v %v", c.ApprovalMachines, err)
	}
	if c, err := load(map[string]string{"BROKER_WEB_HERDR_MACHINES": "agent,mac", "BROKER_WEB_APPROVAL_MACHINES": " agent "}); err != nil || !slices.Equal(c.ApprovalMachines, []string{"agent"}) {
		t.Fatalf("explicit: %v %v", c.ApprovalMachines, err)
	}
	if c, err := load(map[string]string{"BROKER_WEB_HERDR_MACHINES": "agent", "BROKER_WEB_APPROVAL_MACHINES": "none"}); err != nil || len(c.ApprovalMachines) != 0 {
		t.Fatalf("none: %v %v", c.ApprovalMachines, err)
	}
	for _, bad := range []string{"evil", "agent,evil", "-x"} {
		if _, err := load(map[string]string{"BROKER_WEB_HERDR_MACHINES": "agent", "BROKER_WEB_APPROVAL_MACHINES": bad}); err == nil {
			t.Errorf("approval machines %q accepted", bad)
		}
	}
}

func TestAttachSSHConfigIsValidatedAgainstMachinesAndTargets(t *testing.T) {
	env := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	load := func(kv map[string]string) (Config, error) { return loadConfig(env(kv), "/home/x") }
	c, err := load(map[string]string{"BROKER_WEB_HERDR_MACHINES": "agent", "BROKER_WEB_HERDR_ATTACH_SSH": " agent = agent-local "})
	if err != nil || c.AttachSSH["agent"] != "agent-local" {
		t.Fatalf("good pair: %v %v", c.AttachSSH, err)
	}
	for _, bad := range []string{"agent", "evil=agent-local", "agent=-oProxyCommand=sh", "agent=a b", "agent=a;b", "agent=$(id)", "agent="} {
		if _, err := load(map[string]string{"BROKER_WEB_HERDR_MACHINES": "agent", "BROKER_WEB_HERDR_ATTACH_SSH": bad}); err == nil {
			t.Errorf("attach ssh %q accepted", bad)
		}
	}
}
