//go:build rexlive

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func rexRow(t *testing.T, h *Herdr, pane string) (PaneView, bool) {
	t.Helper()
	views, err := h.List(context.Background(), "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, v := range views {
		if v.Pane == pane {
			return v, true
		}
	}
	return PaneView{}, false
}

func waitState(t *testing.T, h *Herdr, pane, want string) {
	t.Helper()
	var last PaneView
	waitRex(t, "pane "+pane+" to be "+want, func() bool {
		last, _ = rexRow(t, h, pane)
		return last.State == want
	})
}

func TestRexLiveVersionNamesTheAdapterAndFailsWhenTheServerIsGone(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	v, err := h.Version(context.Background())
	if err != nil || !strings.HasPrefix(v, "broker-rex ") || !strings.Contains(v, "rex ") {
		t.Fatalf("version %q err %v", v, err)
	}
	gone := r.herdr()
	gone.extraEnv = append(gone.extraEnv, "BROKER_REX_SOCKET="+filepath.Join(r.dir, "absent.sock"))
	if _, err := gone.Version(context.Background()); err == nil || !strings.Contains(err.Error(), "rex exited with status") {
		t.Fatalf("an unreachable server must fail the version probe, got %v", err)
	}
}

func TestRexLiveListMapsAgentFieldsTitleAndEveryState(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	work := t.TempDir()
	r.setAgent("ready", "REXFAKE_TITLE='⠋ fix login'")
	pane := r.newAgent(h, "alpha", work)
	shell := r.newShell(h, "plain-shell", work)

	v, ok := rexRow(t, h, pane)
	want := PaneView{Machine: "", Workspace: "alpha", Pane: pane, Agent: "claude", State: "idle", Title: "fix login", Cwd: work}
	if !ok || v != want {
		t.Fatalf("row %+v ok=%v, want %+v", v, ok, want)
	}
	if _, found := rexRow(t, h, shell); found {
		t.Fatal("a plain shell was listed as an agent")
	}
	for send, state := range map[string]string{"working": "working", "blocked": "blocked", "done": "done", "error": "done", "idle": "idle"} {
		r.send(pane, "/state "+send+"\r")
		waitState(t, h, pane, state)
		if v, _ := rexRow(t, h, pane); !slices.Contains(herdrStates, v.State) {
			t.Fatalf("state %q is outside herdr's value domain", v.State)
		}
	}
}

func TestRexLiveAnAgentKindWithoutNativeStatusStartsAndListsAsUnknown(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	r.setAgent("silent")
	pane, err := h.StartSession(context.Background(), SessionSpec{Label: "quiet", Cwd: t.TempDir(), Kind: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := rexRow(t, h, pane); !ok || v.State != "unknown" || v.Agent != "codex" {
		t.Fatalf("row %+v ok=%v", v, ok)
	}
}

func TestRexLiveStartSessionCreatesLabelsAndDeliversTheFirstMessageIntact(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	work := t.TempDir()
	prompt := "hello wörld\nsecond line 日本語 🙂\n\nfourth"
	pane, err := h.StartSession(context.Background(), SessionSpec{Label: "Fix login", Cwd: work, Kind: "claude", Prompt: prompt})
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	waitRex(t, "the agent to receive the first message", func() bool { return len(r.submitted()) == 1 })
	if got := r.submitted()[0]; got != prompt {
		t.Fatalf("the agent received %q, want %q", got, prompt)
	}
	if v, ok := rexRow(t, h, pane); !ok || v.Workspace != "Fix login" || v.Cwd != work {
		t.Fatalf("row %+v ok=%v", v, ok)
	}
	if label := agentName("Fix login", pane); !strings.Contains(r.mustRex("block", "ls", "--json"), `"label": "`+label+`"`) {
		t.Fatalf("the block was not labelled %q", label)
	}
}

func TestRexLiveStartSessionDetectsAMissingDirectory(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	missing := filepath.Join(t.TempDir(), "no", "such", "dir")
	pane, err := h.StartSession(context.Background(), SessionSpec{Label: "ghost", Cwd: missing, Kind: "claude", Prompt: "hi"})
	var step *stepError
	if !errors.As(err, &step) || step.Step != stepWorkspace || step.Pane != pane || pane == "" || !strings.Contains(step.Detail, "instead") {
		t.Fatalf("pane %q err %v", pane, err)
	}
	if len(r.submitted()) != 0 {
		t.Fatal("the agent was started after the directory check failed")
	}
	if r.sessionCount() != 1 {
		t.Fatalf("the workspace is left open for the user to see: %d sessions", r.sessionCount())
	}
}

func TestRexLiveStartSessionReportsABlockedAgentAndAsksTreatItAsWaiting(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	r.setAgent("blocked")
	pane, err := h.StartSession(context.Background(), SessionSpec{Label: "trust", Cwd: t.TempDir(), Kind: "claude", Prompt: "do it"})
	var step *stepError
	if !errors.As(err, &step) || step.Step != stepAgent || step.Code != "agent_blocked" || step.Pane != pane {
		t.Fatalf("pane %q err %v", pane, err)
	}
	if !waitingCode(step.Code) || !needsYou(err) || !agentRunning(pane, err, step) {
		t.Fatalf("an agent_blocked start must count as a running agent that needs the user: %+v", step)
	}
	if len(r.submitted()) != 0 {
		t.Fatal("the first message was sent into a blocked agent")
	}
}

func TestRexLiveAgentNotReadyIsReportedWithHerdrsErrorShape(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	r.setAgent("slow", "REXFAKE_DELAY_MS=20000")
	pane := r.newShell(h, "slowpoke", t.TempDir())
	start := time.Now()
	_, stderr, err := h.exec(context.Background(), herdrStartTimeout, "", "agent", "start", agentName("slowpoke", pane), "--kind", "claude", "--pane", pane, "--timeout", "1500")
	if err == nil || herdrCode(stderr) != "agent_not_ready" || !strings.HasPrefix(herdrDetail(stderr, err), "agent_not_ready: ") {
		t.Fatalf("code %q detail %q err %v", herdrCode(stderr), herdrDetail(stderr, err), err)
	}
	if took := time.Since(start); took > 8*time.Second {
		t.Fatalf("a 1.5s readiness timeout took %s", took)
	}
	step := &stepError{Step: stepAgent, Code: herdrCode(stderr), Pane: pane}
	if !waitingCode(step.Code) || !agentRunning(pane, step, step) {
		t.Fatal("agent_not_ready must count as a running agent")
	}
}

func TestRexLiveStartSessionWaitsOutTheFullReadyTimeoutThenSaysAgentNotReady(t *testing.T) {
	if testing.Short() {
		t.Skip("takes the broker's whole 60s readiness window")
	}
	t.Parallel()
	r := startRexLive(t)
	h := r.herdr()
	r.setAgent("slow", "REXFAKE_DELAY_MS=120000")
	pane, err := h.StartSession(context.Background(), SessionSpec{Label: "never", Cwd: t.TempDir(), Kind: "claude", Prompt: "hi"})
	var step *stepError
	if !errors.As(err, &step) || step.Step != stepAgent || step.Code != "agent_not_ready" || pane == "" {
		t.Fatalf("pane %q err %v", pane, err)
	}
	if !needsYou(err) {
		t.Fatal("a not-ready agent must be reported as needing the user")
	}
}

func TestRexLiveForegroundNamesReadClaudeEvenWhenRexNamesTheVersionedBinary(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	versions := filepath.Join(r.tools, "versions")
	if err := os.MkdirAll(versions, 0o755); err != nil {
		t.Fatal(err)
	}
	r.build(filepath.Join(versions, "2.1.325"), "test/fixtures/fakeagent/main.go")
	r.setAgent("ready")
	cfg, _ := os.ReadFile(r.config)
	script := "bash -c 'exec -a claude " + filepath.Join(versions, "2.1.325") + "'"
	patched := strings.Replace(string(cfg), r.agent+`"`, script+`"`, 1)
	if err := os.WriteFile(r.config, []byte(patched), 0o600); err != nil {
		t.Fatal(err)
	}
	pane := r.newAgent(h, "versioned", t.TempDir())
	names, err := h.ForegroundNames(context.Background(), "", pane)
	if err != nil || !onlyClaude(names) {
		t.Fatalf("names %q err %v", names, err)
	}
	raw, _, err := h.exec(context.Background(), wheelProbeTimeout, "", "pane", "process-info", "--pane", pane)
	var info struct {
		Result struct {
			Info struct {
				Processes []struct {
					PID int `json:"pid"`
				} `json:"foreground_processes"`
			} `json:"process_info"`
		} `json:"result"`
	}
	if err != nil || json.Unmarshal(raw, &info) != nil || len(info.Result.Info.Processes) != 1 {
		t.Fatalf("process-info %s err %v", raw, err)
	}
	comm, _ := exec.Command("ps", "-o", "ucomm=", "-p", fmt.Sprint(info.Result.Info.Processes[0].PID)).Output()
	if strings.TrimSpace(string(comm)) != "2.1.325" {
		t.Fatalf("the fixture no longer reproduces rex's versioned name: comm %q", comm)
	}
}

func TestRexLiveForegroundNamesOfAShellFailTheWheelGate(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	shell := r.newShell(h, "sh", t.TempDir())
	names, err := h.ForegroundNames(context.Background(), "", shell)
	if err != nil || len(names) == 0 || onlyClaude(names) {
		t.Fatalf("names %q err %v", names, err)
	}
	if _, err := h.ForegroundNames(context.Background(), "", "block:00000000-0000-0000-0000-000000000000"); err == nil {
		t.Fatal("an unknown pane must be an error, not an empty list")
	}
}

func TestRexLivePaneHistoryKeepsColoursAndUnwrapsLongLines(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	shell := r.newShell(h, "hist", t.TempDir())
	long := strings.Repeat("x", 300)
	r.send(shell, "printf '\\033[31mred\\033[0m line one\\n%s\\nlast\\n' "+long+"\r")
	waitRex(t, "the shell to print", func() bool { return strings.Contains(r.capture(shell), "\nlast") })
	raw, err := h.PaneHistory(context.Background(), "", shell, 500)
	if err != nil {
		t.Fatal(err)
	}
	body := string(stripEscapes(raw))
	if !regexp.MustCompile(`\x1b\[[0-9;:]*mred\x1b\[0m line one\r\n`).MatchString(body) || !strings.Contains(body, "\r\n"+long+"\r\n") {
		t.Fatalf("history lost colour or wrapped a line: %q", body)
	}
	if bad := regexp.MustCompile(`\x1b\[[0-9;:]*[A-HJKdf]`).FindString(body); bad != "" {
		t.Fatalf("history carries cursor addressing %q", bad)
	}
}

func TestRexLiveBrokerWebPassesTheAdapterVariablesThroughItsProcessEnvironment(t *testing.T) {
	r := startRexLive(t)
	for _, kv := range r.env() {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	h := newHerdr(r.adapter, nil).WithMux(muxRex, rexAdapter)
	r.assertIsolatedEnv(h.env())
	pane := r.newShell(h, "env", t.TempDir())
	if pane == "" || r.sessionCount() != 1 {
		t.Fatalf("pane %q sessions %d", pane, r.sessionCount())
	}
	if _, err := h.List(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
}
