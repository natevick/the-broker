package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/creack/pty"
)

const (
	fakeHerdrEnv = "BW_FAKE_HERDR"
	fakeOutput   = "OUTPUT-SECRET-123"
	fakeHistory  = "\x1b[31mred\x1b[0m line one\r\nline two\r\n"
)

func TestMain(m *testing.M) {
	if os.Getenv(fakeHerdrEnv) != "" {
		os.Exit(fakeHerdr(os.Args[1:]))
	}
	os.Exit(m.Run())
}

type fakeCall struct {
	Args []string `json:"args"`
	Env  []string `json:"env"`
}

type fakeAttachInfo struct {
	PID   int      `json:"pid"`
	Child int      `json:"child"`
	Args  []string `json:"args"`
}

func fakeHerdr(args []string) int {
	dir := os.Getenv("BW_FAKE_DIR")
	if os.Getenv("BW_FAKE_ROLE") == "sleep" {
		time.Sleep(10 * time.Minute)
		return 0
	}
	var names []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		names = append(names, name)
	}
	slices.Sort(names)
	raw, _ := json.Marshal(fakeCall{Args: args, Env: names})
	if f, err := os.OpenFile(filepath.Join(dir, "calls.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_, _ = f.Write(append(raw, '\n'))
		f.Close()
	}
	if len(args) >= 2 && args[0] == "--machine" && slices.Contains(strings.Split(os.Getenv("BW_FAKE_FAIL"), ","), args[1]) {
		fmt.Fprintln(os.Stderr, "boom: secret detail that must not be shown")
		return 3
	}
	cmd := args
	if len(cmd) >= 2 && cmd[0] == "--machine" {
		cmd = cmd[2:]
	}
	switch {
	case len(cmd) >= 2 && cmd[0] == "workspace" && cmd[1] == "create":
		if ms, err := strconv.Atoi(os.Getenv("BW_FAKE_CREATE_DELAY_MS")); err == nil {
			time.Sleep(time.Duration(ms) * time.Millisecond)
		}
		return fakeStep("workspace", os.Getenv("BW_FAKE_CREATE_OUT"), fakeCreated(fakeOpenedCwd(cmd)))
	case len(cmd) >= 2 && cmd[0] == "agent" && cmd[1] == "start":
		return fakeStep("agent", "", "")
	case len(cmd) >= 2 && cmd[0] == "agent" && cmd[1] == "prompt":
		return fakeStep("prompt", "", "")
	case len(cmd) >= 2 && cmd[0] == "ios":
		return fakeIOS(dir)
	case slices.Contains(args, "--version"):
		fmt.Println("herdr 0.9.3")
		return 0
	case slices.Contains(args, "attach"):
		return fakeAttach(dir, args)
	case len(cmd) >= 2 && cmd[0] == "pane" && cmd[1] == "read":
		return printFile(filepath.Join(dir, "pane-read.out"), fakeHistory)
	case len(cmd) >= 2 && cmd[0] == "pane" && cmd[1] == "process-info":
		return fakeProcessInfo(dir, cmd)
	case os.Getenv("BW_FAKE_HANG") != "":
		time.Sleep(time.Minute)
		return 0
	case slices.Contains(args, "agent") && slices.Contains(args, "list"):
		return printFile(filepath.Join(dir, "agents.json"), `{"result":{"agents":[]}}`)
	case slices.Contains(args, "workspace") && slices.Contains(args, "list"):
		return printFile(filepath.Join(dir, "workspaces.json"), `{"result":{"workspaces":[]}}`)
	case os.Getenv("BW_FAKE_FLOOD") != "":
		fmt.Print(strings.Repeat("x", 2<<20))
		return 0
	}
	return 2
}

func fakeProcessInfo(dir string, cmd []string) int {
	pane := ""
	if i := slices.Index(cmd, "--pane"); i >= 0 && i+1 < len(cmd) {
		pane = cmd[i+1]
	}
	raw, err := os.ReadFile(filepath.Join(dir, "procinfo."+strings.ReplaceAll(pane, ":", "_")+".json"))
	if err != nil {
		return printFile("", fakeForeground("claude"))
	}
	if strings.TrimSpace(string(raw)) == "FAIL" {
		fmt.Fprintln(os.Stderr, `{"error":{"code":"pane_not_found","message":"pane not found"}}`)
		return 1
	}
	os.Stdout.Write(raw)
	return 0
}

func fakeForeground(names ...string) string {
	var procs []string
	for _, n := range names {
		procs = append(procs, `{"argv":["`+n+`"],"name":"`+n+`","pid":1}`)
	}
	return `{"id":"cli:pane:process_info","result":{"process_info":{"foreground_processes":[` + strings.Join(procs, ",") + `],"pane_id":"x"},"type":"pane_process_info"}}`
}

func fakeCreated(cwd string) string {
	raw, _ := json.Marshal(cwd)
	return `{"id":"cli:workspace:create","result":{"type":"workspace_created","workspace":{"workspace_id":"w7"},"tab":{"tab_id":"w7:t1"},"root_pane":{"pane_id":"w7:p1","workspace_id":"w7","tab_id":"w7:t1","cwd":` + string(raw) + `}}}`
}

func fakeOpenedCwd(cmd []string) string {
	if forced := os.Getenv("BW_FAKE_OPENED_CWD"); forced != "" {
		return forced
	}
	if i := slices.Index(cmd, "--cwd"); i >= 0 && i+1 < len(cmd) {
		return path.Clean(cmd[i+1])
	}
	return ""
}

func fakeStep(step, override, out string) int {
	if os.Getenv("BW_FAKE_STEP_FAIL") == step {
		code := os.Getenv("BW_FAKE_STEP_CODE")
		if code == "" {
			code = "agent_not_ready"
		}
		fmt.Fprintln(os.Stderr, `{"error":{"code":"`+code+`","message":"the agent was blocked"},"id":"cli:`+step+`"}`)
		return 1
	}
	if override != "" {
		out = override
	}
	if out != "" {
		fmt.Println(out)
	}
	return 0
}

func printFile(path, fallback string) int {
	raw, err := os.ReadFile(path)
	if err != nil {
		raw = []byte(fallback)
	}
	os.Stdout.Write(raw)
	return 0
}

func ioctlTermios(fd, req uintptr, t *syscall.Termios) {
	_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(unsafe.Pointer(t)))
}

func fakeAttach(dir string, args []string) int {
	if os.Getenv("BW_FAKE_IGNORE_TERM") != "" {
		signal.Ignore(syscall.SIGTERM, syscall.SIGHUP)
	}
	var t syscall.Termios
	ioctlTermios(0, syscall.TCGETS, &t)
	t.Lflag &^= syscall.ECHO | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	t.Iflag &^= syscall.ICRNL | syscall.IXON | syscall.INLCR
	t.Oflag &^= syscall.OPOST
	t.Cc[syscall.VMIN], t.Cc[syscall.VTIME] = 1, 0
	ioctlTermios(0, syscall.TCSETS, &t)

	child := exec.Command(os.Args[0])
	child.Env = []string{fakeHerdrEnv + "=1", "BW_FAKE_ROLE=sleep"}
	if err := child.Start(); err != nil {
		return 4
	}
	info, _ := json.Marshal(fakeAttachInfo{PID: os.Getpid(), Child: child.Process.Pid, Args: args})
	_ = os.WriteFile(filepath.Join(dir, "attach."+strconv.Itoa(os.Getpid())+".json"), info, 0o600)
	stdinLog, _ := os.OpenFile(filepath.Join(dir, "stdin."+strconv.Itoa(os.Getpid())), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)

	winch := make(chan os.Signal, 8)
	signal.Notify(winch, syscall.SIGWINCH)
	go func() {
		for range winch {
			rows, cols, err := pty.Getsize(os.Stdin)
			if err == nil {
				fmt.Printf("SIZE %d %d\r\n", rows, cols)
			}
		}
	}()
	fmt.Printf("%s\r\n", fakeOutput)
	if banner, err := os.ReadFile(filepath.Join(dir, "attach-banner.out")); err == nil {
		_, _ = os.Stdout.Write(banner)
	}
	buf := make([]byte, 4096)
	for {
		n, err := os.Stdin.Read(buf)
		if n > 0 {
			_, _ = stdinLog.Write(buf[:n])
			_ = stdinLog.Sync()
			fmt.Printf("GOT:%q\r\n", buf[:n])
		}
		if err != nil {
			return 0
		}
	}
}

type fakeHerdrDir struct {
	t   *testing.T
	dir string
}

func newFakeHerdrDir(t *testing.T) *fakeHerdrDir {
	t.Helper()
	return &fakeHerdrDir{t: t, dir: shortTempDir(t)}
}

func (d *fakeHerdrDir) herdr(machines ...string) *Herdr {
	h := newHerdr(os.Args[0], machines)
	// Remote attaches go through ssh; point it at the fake too.
	targets := map[string]string{}
	for _, m := range machines {
		targets[m] = m + "-target"
	}
	h.WithAttachSSH(targets)
	h.sshBin = os.Args[0]
	h.extraEnv = []string{fakeHerdrEnv + "=1", "BW_FAKE_DIR=" + d.dir}
	return h
}

func (d *fakeHerdrDir) setEnv(h *Herdr, kv ...string) { h.extraEnv = append(h.extraEnv, kv...) }

func (d *fakeHerdrDir) write(name, content string) {
	d.t.Helper()
	if err := os.WriteFile(filepath.Join(d.dir, name), []byte(content), 0o600); err != nil {
		d.t.Fatal(err)
	}
}

func (d *fakeHerdrDir) calls() []fakeCall {
	raw, _ := os.ReadFile(filepath.Join(d.dir, "calls.jsonl"))
	var out []fakeCall
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var c fakeCall
		if line != "" && json.Unmarshal([]byte(line), &c) == nil {
			out = append(out, c)
		}
	}
	return out
}

func (d *fakeHerdrDir) attaches() []fakeAttachInfo {
	files, _ := filepath.Glob(filepath.Join(d.dir, "attach.*.json"))
	var out []fakeAttachInfo
	for _, f := range files {
		raw, _ := os.ReadFile(f)
		var info fakeAttachInfo
		if json.Unmarshal(raw, &info) == nil {
			out = append(out, info)
		}
	}
	slices.SortFunc(out, func(a, b fakeAttachInfo) int { return a.PID - b.PID })
	return out
}

func (d *fakeHerdrDir) waitAttaches(n int) []fakeAttachInfo {
	d.t.Helper()
	waitFor(d.t, fmt.Sprintf("%d fake herdr attaches", n), func() bool { return len(d.attaches()) >= n })
	return d.attaches()
}

func (d *fakeHerdrDir) stdin(pid int) string {
	raw, _ := os.ReadFile(filepath.Join(d.dir, "stdin."+strconv.Itoa(pid)))
	return string(raw)
}

func processAlive(pid int) bool {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	end := strings.LastIndex(string(raw), ")")
	return end > 0 && end+2 < len(raw) && raw[end+2] != 'Z'
}

func waitDead(t *testing.T, what string, pids ...int) {
	t.Helper()
	waitFor(t, what+" to die", func() bool {
		for _, pid := range pids {
			if processAlive(pid) {
				return false
			}
		}
		return true
	})
}

func killLeftovers(t *testing.T, d *fakeHerdrDir) {
	t.Cleanup(func() {
		for _, a := range d.attaches() {
			for _, pid := range []int{a.PID, a.Child} {
				if processAlive(pid) {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
		}
	})
}

// fakeIOS answers with the next code in ios.txt, repeating the last; "ok" succeeds.
func fakeIOS(dir string) int {
	raw, _ := os.ReadFile(filepath.Join(dir, "ios.txt"))
	codes := strings.Fields(string(raw))
	if len(codes) > 1 {
		_ = os.WriteFile(filepath.Join(dir, "ios.txt"), []byte(strings.Join(codes[1:], " ")), 0o600)
	}
	if len(codes) == 0 || codes[0] == "ok" {
		fmt.Println(`{"id":"cli:ios:select","result":{"type":"ios_selected"}}`)
		return 0
	}
	if codes[0] == "silent" {
		return 1
	}
	fmt.Fprintln(os.Stderr, `{"error":{"code":"`+codes[0]+`","message":"x"}}`)
	return 1
}
