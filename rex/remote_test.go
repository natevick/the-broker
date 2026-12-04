package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

type fakeSSH struct {
	log  string
	bin  string
	node string
}

func (f fakeSSH) calls(t *testing.T) [][]string {
	t.Helper()
	raw, err := os.ReadFile(f.log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	var cur []string
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		if line == "--end--" {
			calls = append(calls, cur)
			cur = nil
			continue
		}
		cur = append(cur, line)
	}
	return calls
}

func installFakeSSH(t *testing.T, s *rexServer, extraConfig map[string]any) fakeSSH {
	t.Helper()
	dir := t.TempDir()
	exe, _ := os.Executable()
	remote := filepath.Join(dir, "remote-broker-rex")
	remoteScript := "#!/bin/sh\nexec env " + cliEnv + "=1 BROKER_REX_SOCKET=" + s.sock + " BROKER_REX_CONFIG=" + filepath.Join(s.dir, "config.json") + " HOME=" + s.home + " " + exe + " \"$@\"\n"
	if err := os.WriteFile(remote, []byte(remoteScript), 0o700); err != nil {
		t.Fatal(err)
	}
	f := fakeSSH{log: filepath.Join(dir, "ssh.log"), bin: filepath.Join(dir, "ssh"), node: "agent-local"}
	script := `#!/bin/sh
for a in "$@"; do printf '%s\n' "$a" >> "` + f.log + `"; done
printf '%s\n' '--end--' >> "` + f.log + `"
case "$FAKE_SSH_MODE" in
fail) echo "ssh: connect to host agent-local port 22: Connection refused" >&2; exit 255;;
hang) echo $$ >> "` + f.log + `.pid"; exec sleep 30;;
esac
while [ "$1" != "--" ]; do shift; done
shift
exec sh -c "$*"
`
	if err := os.WriteFile(f.bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := map[string]any{
		"shell":    "/bin/sh",
		"machines": map[string]any{"agent": map[string]string{"ssh": f.node, "bin": remote}},
	}
	for k, v := range extraConfig {
		cfg[k] = v
	}
	s.writeConfig(t, cfg)
	old := sshBin
	sshBin = f.bin
	t.Cleanup(func() { sshBin = old })
	return f
}

var safeArgRE = regexp.MustCompile(`^[A-Za-z0-9_./=@:,-]+$`)

func TestRemoteRunsTheAdapterOverSSHWithFixedArgvAndMatchesTheLocalResult(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeSSH(t, s, nil)
	t.Setenv("BROKER_REX_CONFIG", filepath.Join(s.dir, "config.json"))
	b := s.newBlock(t, "remote-ws", "")
	local, _, _ := runCLI(t, "workspace", "list")
	remote, errOut, code := runCLI(t, "--machine", "agent", "workspace", "list")
	if code != 0 || remote != local {
		t.Fatalf("exit %d: %s\nremote %s\nlocal  %s", code, errOut, remote, local)
	}
	if !strings.Contains(remote, b.Session) {
		t.Fatalf("session missing: %s", remote)
	}
	calls := fake.calls(t)
	if len(calls) != 1 {
		t.Fatalf("expected one ssh call, got %v", calls)
	}
	want := sshArgs(machineConfig{SSH: "agent-local", Bin: calls[0][len(calls[0])-2]})
	if strings.Join(calls[0], "\n") != strings.Join(want, "\n") {
		t.Fatalf("ssh argv\n%q\nwant\n%q", calls[0], want)
	}
	for _, a := range []string{"BatchMode=yes", "ForwardAgent=no", "ForwardX11=no", "ClearAllForwardings=yes", "PermitLocalCommand=no"} {
		if !slicesContains(calls[0], a) {
			t.Errorf("ssh option %s missing", a)
		}
	}
	if calls[0][len(calls[0])-1] != "rpc-stdin" {
		t.Fatalf("remote command must be the fixed rpc-stdin: %q", calls[0])
	}
}

func slicesContains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func TestRemoteNeverPutsFreeTextOnTheSSHCommandLine(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeSSH(t, s, nil)
	t.Setenv("BROKER_REX_CONFIG", filepath.Join(s.dir, "config.json"))
	cwd := t.TempDir()
	hostile := "x'; touch PWNED; echo \"$(id)\" `id` \n\\ $HOME ✓"
	out, errOut, code := runCLI(t, "--machine", "agent", "workspace", "create", "--cwd", cwd, "--label", hostile, "--no-focus")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	var created createReply
	decodeJSON(t, out, &created)
	if created.Result.Root.Cwd != cwd {
		t.Fatalf("reply %s", out)
	}
	for _, call := range fake.calls(t) {
		for _, arg := range call {
			if !safeArgRE.MatchString(arg) {
				t.Errorf("ssh argv carries free text: %q", arg)
			}
		}
	}
	if _, err := os.Stat("PWNED"); err == nil {
		t.Fatal("injected command ran")
	}
	list, _, _ := runCLI(t, "workspace", "list")
	var ws struct {
		Result struct {
			Workspaces []struct {
				Label string `json:"label"`
			} `json:"workspaces"`
		} `json:"result"`
	}
	decodeJSON(t, list, &ws)
	wantLabel := singleLine(hostile, labelMax)
	if len(ws.Result.Workspaces) != 1 || ws.Result.Workspaces[0].Label != wantLabel {
		t.Fatalf("label did not arrive intact: %s want %q", list, wantLabel)
	}
}

func TestRemoteAgentPromptDeliversTextExactly(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeAgent(t)
	f := installFakeSSH(t, s, fakeAgentConfig(s, fake, "idle"))
	t.Setenv("BROKER_REX_CONFIG", filepath.Join(s.dir, "config.json"))
	b := s.newBlock(t, "remote-prompt", "")
	if _, errOut, code := runCLI(t, "--machine", "agent", "agent", "start", "n-1", "--kind", "claude", "--pane", b.Block, "--timeout", "20000"); code != 0 {
		t.Fatalf("start exit %d: %s", code, errOut)
	}
	text := "line one $(touch PWNED2)\n`id` 'q' \"d\"\n日本"
	if _, errOut, code := runCLI(t, "--machine", "agent", "agent", "prompt", b.Block, text); code != 0 {
		t.Fatalf("prompt exit %d: %s", code, errOut)
	}
	waitFor(t, 10*time.Second, "the prompt to arrive", func() bool { return len(fake.submitted(t)) == 1 })
	if got := fake.submitted(t)[0]; got != "\x1b[200~"+text+"\x1b[201~" {
		t.Fatalf("remote agent got %q", got)
	}
	for _, call := range f.calls(t) {
		for _, arg := range call {
			if strings.Contains(arg, "touch") || strings.Contains(arg, "line one") {
				t.Errorf("prompt text on the ssh command line: %q", arg)
			}
		}
	}
}

func TestRemoteRelaysRemoteErrorsAndExitStatus(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	installFakeSSH(t, s, nil)
	t.Setenv("BROKER_REX_CONFIG", filepath.Join(s.dir, "config.json"))
	_, errOut, code := runCLI(t, "--machine", "agent", "pane", "process-info", "--pane", "block:01a1e2bb-ee7b-7a07-ad4f-7c214fa9060b")
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code != exitFailure || reply.Error.Code != "pane_not_found" {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	_, errOut, code = runCLI(t, "--machine", "agent", "agent", "prompt", "block:01a1e2bb-ee7b-7a07-ad4f-7c214fa9060b", "--wait")
	decodeJSON(t, errOut, &reply)
	if code != exitUsage || reply.Error.Code != "usage" {
		t.Fatalf("remote usage error: exit %d: %s", code, errOut)
	}
}

func TestRemoteReportsAnUnreachableMachine(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	installFakeSSH(t, s, nil)
	t.Setenv("BROKER_REX_CONFIG", filepath.Join(s.dir, "config.json"))
	t.Setenv("FAKE_SSH_MODE", "fail")
	_, errOut, code := runCLI(t, "--machine", "agent", "agent", "list")
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code != exitFailure || reply.Error.Code != "machine_unreachable" || !strings.Contains(reply.Error.Message, "Connection refused") {
		t.Fatalf("exit %d: %s", code, errOut)
	}
}

func TestRemoteTimesOutInsideTheCommandBudget(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	installFakeSSH(t, s, nil)
	t.Setenv("BROKER_REX_CONFIG", filepath.Join(s.dir, "config.json"))
	t.Setenv("FAKE_SSH_MODE", "hang")
	old := sshMargin
	sshMargin = 100 * time.Millisecond
	t.Cleanup(func() { sshMargin = old })
	began := time.Now()
	_, errOut, code := runCLI(t, "--machine", "agent", "pane", "process-info", "--pane", "block:01a1e2bb-ee7b-7a07-ad4f-7c214fa9060b")
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code != exitFailure || reply.Error.Code != "machine_timeout" || time.Since(began) > 5*time.Second {
		t.Fatalf("exit %d after %v: %s", code, time.Since(began), errOut)
	}
}

func TestRemoteRefusesUnknownMachinesAndUnsafeConfig(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	installFakeSSH(t, s, map[string]any{"machines": map[string]any{
		"evil":  map[string]string{"ssh": "-oProxyCommand=touch PWNED", "bin": "/usr/local/bin/broker-rex"},
		"evil2": map[string]string{"ssh": "host", "bin": "-oFoo"},
		"evil3": map[string]string{"ssh": "host", "bin": "/bin/x; id"},
	}})
	t.Setenv("BROKER_REX_CONFIG", filepath.Join(s.dir, "config.json"))
	for _, m := range []string{"nope", "evil", "evil2", "evil3"} {
		_, errOut, code := runCLI(t, "--machine", m, "agent", "list")
		var reply herdrErrorReply
		decodeJSON(t, errOut, &reply)
		if code != exitFailure || !slicesContains([]string{"unknown_machine", "config_invalid"}, reply.Error.Code) {
			t.Errorf("%s: exit %d: %s", m, code, errOut)
		}
	}
	if _, err := os.Stat("PWNED"); err == nil {
		t.Fatal("a malicious ssh target ran")
	}
}

func TestMachineFlagIsRefusedForLocalOnlyCommands(t *testing.T) {
	for _, args := range [][]string{
		{"--machine", "agent", "agent", "attach", someBlock, "--takeover"},
		{"--machine", "agent", "pane", "report-agent", someBlock},
		{"--machine", "agent", "plugin", "pane", "open"},
		{"--machine", "agent", "machine", "list", "--json"},
		{"--machine", "agent", "--version"},
		{"--machine", "agent", "rpc-stdin"},
	} {
		if _, _, code := runCLI(t, args...); code != exitUsage {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

func rpc(t *testing.T, payload string) (string, string, int) {
	t.Helper()
	var out, errb bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	code := run(ctx, []string{"rpc-stdin"}, streams{stdin: strings.NewReader(payload), stdout: &out, stderr: &errb})
	return out.String(), errb.String(), code
}

func TestRPCStdinRunsOnlyRemoteSafeCommands(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	s.newBlock(t, "rpc-ws", "")
	req := func(argv ...string) string {
		raw, _ := json.Marshal(map[string]any{"v": 1, "argv": argv})
		return string(raw)
	}
	out, errOut, code := rpc(t, req("workspace", "list"))
	if code != 0 || !strings.Contains(out, `"rpc-ws"`) {
		t.Fatalf("exit %d: %s %s", code, out, errOut)
	}
	big := strings.Repeat("a", remoteMaxArgBytes+1)
	for name, payload := range map[string]string{
		"attach":       req("agent", "attach", someBlock, "--takeover"),
		"nested hop":   req("--machine", "agent", "agent", "list"),
		"nested rpc":   req("rpc-stdin"),
		"report":       req("pane", "report-agent", someBlock),
		"plugin":       req("plugin", "pane", "open"),
		"machine list": req("machine", "list", "--json"),
		"unknown":      req("bogus"),
		"empty":        req(),
		"huge arg":     req("agent", "prompt", someBlock, big),
		"bad version":  `{"v":2,"argv":["workspace","list"]}`,
		"not json":     `not json`,
		"nul":          req("agent", "prompt", someBlock, "a\x00b"),
	} {
		if _, _, code := rpc(t, payload); code != exitUsage {
			t.Errorf("%s: exit %d", name, code)
		}
	}
	many := make([]string, remoteMaxArgs+1)
	for i := range many {
		many[i] = "x"
	}
	if _, _, code := rpc(t, req(many...)); code != exitUsage {
		t.Errorf("too many args: exit %d", code)
	}
}

var callerTimeoutRE = regexp.MustCompile(`(\d+)\s*\*\s*time\.(Second|Millisecond)`)

func sourceTimeout(t *testing.T, file, pattern string) time.Duration {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	line := regexp.MustCompile(pattern + `.*`).FindString(string(raw))
	m := callerTimeoutRE.FindStringSubmatch(line)
	if line == "" || m == nil {
		t.Fatalf("no caller timeout matching %q in %s", pattern, file)
	}
	n, _ := strconv.Atoi(m[1])
	if m[2] == "Millisecond" {
		return time.Duration(n) * time.Millisecond
	}
	return time.Duration(n) * time.Second
}

func TestEveryRemoteCommandGivesUpBeforeItsBrokerCallerDoes(t *testing.T) {
	tuiExec := sourceTimeout(t, "../tui/sessions.go", `context\.WithTimeout\(context\.Background\(\), `)
	webList := sourceTimeout(t, "../web/herdr.go", `herdrListTimeout\s*=`)
	callers := map[string]time.Duration{
		"agent list":        min(tuiExec, webList),
		"workspace list":    min(tuiExec, webList),
		"pane process-info": sourceTimeout(t, "../web/wheelgate.go", `wheelProbeTimeout\s*=`),
		"workspace create":  sourceTimeout(t, "../web/herdrstart.go", `herdrCreateTimeout\s*=`),
		"agent start":       sourceTimeout(t, "../web/herdrstart.go", `herdrStartTimeout\s*=`),
		"agent prompt":      sourceTimeout(t, "../web/herdrstart.go", `herdrPromptTimeout\s*=`),
		"pane read":         sourceTimeout(t, "../web/history.go", `historyTimeout\s*=`),
		"agent focus":       tuiExec,
		"ios select":        sourceTimeout(t, "../web/rexselect.go", `rexSelectTimeout\s*=`),
	}
	for key, spec := range commands {
		if !spec.remote {
			continue
		}
		limit, known := callers[key]
		if !known {
			t.Errorf("%q can run over ssh but its broker caller timeout is not listed here", key)
			continue
		}
		args := []string{}
		if key == "agent start" {
			args = []string{"--timeout", "60000"}
		}
		if got := remoteWait(spec, args); got >= limit {
			t.Errorf("%q waits %v over ssh, its caller gives up after %v", key, got, limit)
		}
		if got := spec.budget(args); got >= limit {
			t.Errorf("%q runs for up to %v locally, its caller gives up after %v", key, got, limit)
		}
	}
}

func processGone(pid int) bool {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	fields := strings.Fields(string(raw[strings.LastIndexByte(string(raw), ')')+1:]))
	return len(fields) > 0 && fields[0] == "Z"
}

func TestKillingTheAdapterLeavesNoSSHBehind(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	fake := installFakeSSH(t, s, nil)
	exe, _ := os.Executable()
	cmd := exec.Command(exe, "--machine", "agent", "agent", "list")
	cmd.Env = []string{cliEnv + "=1", "FAKE_SSH_MODE=hang", "BROKER_REX_SOCKET=" + s.sock, "BROKER_REX_CONFIG=" + filepath.Join(s.dir, "config.json"), "BROKER_REX_TEST_SSH=" + fake.bin}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	var pid int
	waitFor(t, 10*time.Second, "the fake ssh to start", func() bool {
		raw, err := os.ReadFile(fake.log + ".pid")
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(raw)))
		return err == nil
	})
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	<-done
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	waitFor(t, 3*time.Second, "the orphaned ssh to die with its parent", func() bool { return processGone(pid) })
}
