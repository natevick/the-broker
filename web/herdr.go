package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	herdrListTimeout = 5 * time.Second
	herdrMaxOutput   = 1 << 20
	herdrMaxStderr   = 8 << 10
	herdrTerm        = "xterm-256color"
	herdrColorTerm   = "truecolor"
)

var (
	herdrIDRE      = regexp.MustCompile(`^[A-Za-z0-9:_.-]{1,64}$`)
	herdrStates    = []string{"idle", "working", "blocked", "done", "unknown"}
	childEnvPrefix = []string{"HERDR_", "XDG_", "LC_"}
	childEnvNames  = []string{"HOME", "USER", "LOGNAME", "PATH", "LANG", "TMPDIR"}
)

func validHerdrID(s string) bool {
	return herdrIDRE.MatchString(s) && !strings.HasPrefix(s, "-")
}

type PaneView struct {
	Machine   string `json:"machine"`
	Workspace string `json:"workspace"`
	Pane      string `json:"pane"`
	Agent     string `json:"agent"`
	State     string `json:"state"`
	Title     string `json:"title"`
	Cwd       string `json:"cwd"`
}

type Herdr struct {
	bin       string
	machines  []string
	attachSSH map[string]string
	sshBin    string
	extraEnv  []string
	timeout   time.Duration
	mux       string
	remoteBin string
	disabled  error
}

const (
	muxHerdr      = "herdr"
	muxRex        = "rex"
	rexAdapter    = "broker-rex"
	defaultRexBin = "/usr/local/bin/" + rexAdapter
)

var muxNames = []string{muxHerdr, muxRex}

var remoteBinRE = regexp.MustCompile(`^[A-Za-z0-9_./-]{1,128}$`)

func validRemoteBin(s string) bool {
	return remoteBinRE.MatchString(s) && !strings.HasPrefix(s, "-")
}

func (h *Herdr) WithMux(mux, remoteBin string) *Herdr {
	h.mux, h.remoteBin = mux, remoteBin
	return h
}

func (h *Herdr) Disable(err error) { h.disabled = err }

func (h *Herdr) VersionMatchesMux(version string) bool {
	return strings.HasPrefix(version, rexAdapter+" ") == (h.mux == muxRex)
}

func (h *Herdr) Mux() string {
	if h == nil {
		return muxHerdr
	}
	return h.mux
}

// sshBin runs a remote machine's attach. herdr refuses `agent attach` with
// --machine, so the attach runs the machine's own herdr over ssh instead.
const sshBin = "/usr/bin/ssh"

// WithAttachSSH maps machine labels to the ssh target that runs that machine's
// herdr (e.g. agent -> agent-local). Labels must already be configured machines.
func (h *Herdr) WithAttachSSH(targets map[string]string) *Herdr {
	h.attachSSH = make(map[string]string, len(targets))
	for label, target := range targets {
		if slices.Contains(h.machines, label) && validSSHTarget(target) {
			h.attachSSH[label] = target
		}
	}
	return h
}

var sshTargetRE = regexp.MustCompile(`^[A-Za-z0-9_.@-]{1,64}$`)

func validSSHTarget(s string) bool {
	return sshTargetRE.MatchString(s) && !strings.HasPrefix(s, "-")
}

func newHerdr(bin string, machines []string) *Herdr {
	if bin == "" {
		bin = "herdr"
	}
	return &Herdr{bin: bin, machines: slices.Clone(machines), sshBin: sshBin, timeout: herdrListTimeout, mux: muxHerdr, remoteBin: muxHerdr}
}

func (h *Herdr) Machines() []string { return append([]string{""}, h.machines...) }

func (h *Herdr) KnownMachine(machine string) bool {
	return machine == "" || slices.Contains(h.machines, machine)
}

func (h *Herdr) argv(machine string, tail ...string) []string {
	if machine == "" {
		return slices.Clone(tail)
	}
	return append([]string{"--machine", machine}, tail...)
}

func childEnv() []string {
	var out []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if slices.Contains(childEnvNames, name) || hasAnyPrefix(name, childEnvPrefix) {
			out = append(out, kv)
		}
	}
	return out
}

func (h *Herdr) env() []string {
	env := append(childEnv(), "TERM="+herdrTerm, "COLORTERM="+herdrColorTerm)
	if h.mux == muxRex {
		env = append(env, rexAdapterEnv()...)
	}
	return append(env, h.extraEnv...)
}

func rexAdapterEnv() []string {
	var out []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if name == "REX_SERVER" || strings.HasPrefix(name, "BROKER_REX_") {
			out = append(out, kv)
		}
	}
	return out
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func (h *Herdr) checked(machine string, pane string) error {
	if h.disabled != nil {
		return h.disabled
	}
	if !h.KnownMachine(machine) {
		return errors.New("unknown machine")
	}
	if pane != "" && !validHerdrID(pane) {
		return errors.New("invalid pane id")
	}
	return nil
}

func (h *Herdr) AttachCmd(machine, pane string) (*exec.Cmd, error) {
	if pane == "" {
		return nil, errors.New("invalid pane id")
	}
	if err := h.checked(machine, pane); err != nil {
		return nil, err
	}
	path, args := h.bin, []string{"agent", "attach", pane, "--takeover"}
	if machine != "" {
		target, ok := h.attachSSH[machine]
		if !ok {
			return nil, errors.New("this machine has no attach target; set BROKER_WEB_HERDR_ATTACH_SSH")
		}
		// Fixed argv, no local shell. The pane id is validated to [A-Za-z0-9:_.-],
		// so the command line ssh hands to the far side's shell carries nothing it
		// can interpret.
		path = h.sshBin
		args = append([]string{"-tt",
			"-o", "BatchMode=yes", "-o", "ForwardAgent=no", "-o", "ForwardX11=no",
			"-o", "ClearAllForwardings=yes", "-o", "PermitLocalCommand=no",
			target, "--", "env", "COLORTERM=" + herdrColorTerm, h.remoteBin}, args...)
	}
	cmd := exec.Command(path, args...)
	cmd.Env = h.env()
	return cmd, nil
}

type cappedBuffer struct {
	buf      bytes.Buffer
	overflow bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > herdrMaxOutput {
		c.overflow = true
		return 0, errors.New("herdr output is too large")
	}
	return c.buf.Write(p)
}

type quietBuffer struct{ buf bytes.Buffer }

func (q *quietBuffer) Write(p []byte) (int, error) {
	if room := herdrMaxStderr - q.buf.Len(); room > 0 {
		q.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (h *Herdr) output(ctx context.Context, machine string, tail ...string) ([]byte, error) {
	out, _, err := h.exec(ctx, h.timeout, machine, tail...)
	return out, err
}

// These mark a command that never started: errMuxMissing when there is nothing
// to run, errMuxNotRun when trying again may help. They have no text of their own.
var (
	errMuxNotRun  = errors.New("")
	errMuxMissing = errors.New("")
)

func (h *Herdr) exec(ctx context.Context, timeout time.Duration, machine string, tail ...string) (stdout, stderr []byte, err error) {
	var out cappedBuffer
	errOut, err := h.run(ctx, timeout, &out, machine, tail...)
	if err != nil {
		return nil, errOut, err
	}
	return out.buf.Bytes(), errOut, nil
}

func (h *Herdr) run(ctx context.Context, timeout time.Duration, stdout io.Writer, machine string, tail ...string) (stderr []byte, err error) {
	if err := h.checked(machine, ""); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, h.bin, h.argv(machine, tail...)...)
	cmd.Env = h.env()
	cmd.WaitDelay = time.Second
	var errOut quietBuffer
	cmd.Stdout = stdout
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return errOut.buf.Bytes(), errors.New(h.mux + " did not answer in time")
		}
		if cmd.Process == nil {
			why := errMuxNotRun
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
				why = errMuxMissing
			}
			return nil, fmt.Errorf("%w%s could not be run", why, h.mux)
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return errOut.buf.Bytes(), fmt.Errorf("%s exited with status %d", h.mux, exit.ExitCode())
		}
		return errOut.buf.Bytes(), errors.New(h.mux + " could not be run")
	}
	return errOut.buf.Bytes(), nil
}

func (h *Herdr) Version(ctx context.Context) (string, error) {
	raw, err := h.output(ctx, "", "--version")
	if err != nil {
		return "", err
	}
	return clip(cleanLine(strings.TrimSpace(string(raw))), 64), nil
}

func (h *Herdr) List(ctx context.Context, machine string) ([]PaneView, error) {
	agents, err := h.output(ctx, machine, "agent", "list")
	if err != nil {
		return nil, err
	}
	workspaces, _ := h.output(ctx, machine, "workspace", "list")
	return parsePanes(agents, machine, parseWorkspaceLabels(workspaces)), nil
}

type herdrAgent struct {
	Agent       string `json:"agent"`
	Status      string `json:"agent_status"`
	PaneID      string `json:"pane_id"`
	WorkspaceID string `json:"workspace_id"`
	Title       string `json:"terminal_title_stripped"`
	Cwd         string `json:"cwd"`
}

func parsePanes(raw []byte, machine string, workspaces map[string]string) []PaneView {
	var wrap struct {
		Result struct {
			Agents []herdrAgent `json:"agents"`
		} `json:"result"`
		Agents []herdrAgent `json:"agents"`
	}
	if json.Unmarshal(raw, &wrap) != nil {
		return nil
	}
	src := wrap.Result.Agents
	if len(src) == 0 {
		src = wrap.Agents
	}
	rows := make([]PaneView, 0, len(src))
	for _, a := range src {
		if !validHerdrID(a.PaneID) {
			continue
		}
		workspace := workspaces[a.WorkspaceID]
		if workspace == "" && validHerdrID(a.WorkspaceID) {
			workspace = a.WorkspaceID
		}
		state := cleanLine(a.Status)
		if !slices.Contains(herdrStates, state) {
			state = "unknown"
		}
		rows = append(rows, PaneView{
			Machine:   machine,
			Workspace: clip(cleanLine(workspace), 64),
			Pane:      a.PaneID,
			Agent:     clip(cleanLine(a.Agent), 64),
			State:     state,
			Title:     clip(paneTitle(a.Title), 120),
			Cwd:       usableCwd(a.Cwd),
		})
	}
	return rows
}

func usableCwd(cwd string) string {
	if validCwd(cwd) != nil {
		return ""
	}
	return cwd
}

func paneTitle(raw string) string {
	title := []rune(cleanLine(raw))
	if len(title) > 1 && title[1] == ' ' && unicode.In(title[0], unicode.So, unicode.Braille) {
		title = title[1:]
	}
	return strings.TrimSpace(string(title))
}

func parseWorkspaceLabels(raw []byte) map[string]string {
	labels := map[string]string{}
	var wrap struct {
		Result struct {
			Workspaces []struct {
				ID    string `json:"workspace_id"`
				Label string `json:"label"`
			} `json:"workspaces"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &wrap) != nil {
		return labels
	}
	for _, w := range wrap.Result.Workspaces {
		if w.ID != "" && w.Label != "" {
			labels[w.ID] = w.Label
		}
	}
	return labels
}

func clip(s string, max int) string {
	if r := []rune(s); len(r) > max {
		return string(r[:max])
	}
	return s
}
