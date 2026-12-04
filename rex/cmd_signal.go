package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	signalBudget   = 1800 * time.Millisecond
	maxStatusMsg   = 1500
	signalTTY      = "/dev/tty"
	seqDirMode     = 0o700
	statusAppLimit = 32
)

var (
	statusAppRE    = regexp.MustCompile(`^[A-Za-z0-9_.+-]{1,32}$`)
	statusSourceRE = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)
)

func init() {
	register("pane report-agent", commandSpec{budget: fixedBudget(signalBudget), run: runReportAgent})
	register("pane release-agent", commandSpec{budget: fixedBudget(signalBudget), run: runReleaseAgent})
}

type statusReport struct {
	pane, source, app string
	seq               int64
	hasSeq            bool
}

func parseStatusReport(args []string, extra map[string]flagKind) (*parsedArgs, statusReport, error) {
	spec := map[string]flagKind{"seq": flagValue, "source": flagValue, "agent": flagValue}
	for k, v := range extra {
		spec[k] = v
	}
	p, err := parseArgs(args, spec, 1)
	if err != nil {
		return nil, statusReport{}, err
	}
	r := statusReport{pane: p.Positional[0], source: p.Value("source"), app: p.Value("agent")}
	switch {
	case !validPrefixedID(r.pane, "block"):
		return nil, r, usagef("invalid pane id")
	case !statusSourceRE.MatchString(r.source):
		return nil, r, usagef("--source is required and must match [A-Za-z0-9_.:-]{1,64}")
	case !statusAppRE.MatchString(r.app):
		return nil, r, usagef("--agent is required and must match [A-Za-z0-9_.+-]{1,%d}", statusAppLimit)
	}
	if raw := p.Value("seq"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			return nil, r, usagef("--seq must be a non-negative integer")
		}
		r.seq, r.hasSeq = n, true
	}
	return p, r, nil
}

func runReportAgent(ctx context.Context, args []string, io streams) error {
	p, r, err := parseStatusReport(args, map[string]flagKind{"state": flagValue, "message": flagValue})
	if err != nil {
		return err
	}
	var body string
	switch state := p.Value("state"); state {
	case "idle":
		body = "state=idle:app=" + r.app
	case "working":
		body = "state=working:app=" + r.app
	case "blocked":
		body = "state=blocked:kind=permission:app=" + r.app
		if msg := statusMessage(p.Value("message")); msg != "" {
			body += ":msg=" + base64.StdEncoding.EncodeToString([]byte(msg))
		}
	default:
		return usagef("--state must be idle, working or blocked")
	}
	return r.apply(io, body)
}

func runReleaseAgent(ctx context.Context, args []string, io streams) error {
	_, r, err := parseStatusReport(args, nil)
	if err != nil {
		return err
	}
	return r.apply(io, "state=clear")
}

func statusMessage(raw string) string {
	msg := strings.TrimSpace(cleanText(raw))
	msg = strings.ToValidUTF8(msg, "")
	if len(msg) > maxStatusMsg {
		msg = msg[:maxStatusMsg]
		for !utf8.ValidString(msg) {
			msg = msg[:len(msg)-1]
		}
	}
	return msg
}

func (r statusReport) apply(io streams, body string) error {
	if own := os.Getenv("REX_BLOCK"); own != r.pane {
		return failf("not_own_pane", "rex accepts program status only from the terminal itself; run this inside pane %s", cleanText(r.pane))
	}
	applied, err := r.claimSeq()
	if err != nil {
		return err
	}
	if applied {
		if err := writeStatus(body); err != nil {
			return err
		}
	}
	return emit(io.stdout, map[string]any{"id": "cli:pane:report_agent", "result": map[string]any{"type": "ok", "applied": applied}})
}

func writeStatus(body string) error {
	tty, err := os.OpenFile(signalTTY, os.O_WRONLY, 0)
	if err != nil {
		return failf("no_tty", "no controlling terminal to report status to")
	}
	defer tty.Close()
	if _, err := tty.WriteString("\x1b]7501;" + body + "\x1b\\"); err != nil {
		return failf("tty_write_failed", "cannot write to the terminal: %v", cleanText(err.Error()))
	}
	return nil
}

func seqDir() (string, error) {
	base := os.Getenv("XDG_RUNTIME_DIR")
	if !filepath.IsAbs(base) {
		return "", nil
	}
	dir := filepath.Join(base, "broker-rex", "seq")
	if err := os.MkdirAll(dir, seqDirMode); err != nil {
		return "", failf("seq_state", "cannot create the sequence state directory: %v", cleanText(err.Error()))
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o022 != 0 || !ownedByMeOrRoot(info) {
		return "", failf("seq_state", "the sequence state directory is not private")
	}
	return dir, nil
}

func (r statusReport) claimSeq() (bool, error) {
	if !r.hasSeq {
		return true, nil
	}
	dir, err := seqDir()
	if err != nil {
		return false, err
	}
	if dir == "" {
		return true, nil
	}
	sum := sha256.Sum256([]byte(r.pane + "\x00" + r.source + "\x00" + r.app))
	f, err := os.OpenFile(filepath.Join(dir, hex.EncodeToString(sum[:16])), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return false, failf("seq_state", "cannot open the sequence state: %v", cleanText(err.Error()))
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return false, failf("seq_state", "cannot lock the sequence state")
	}
	buf := make([]byte, 32)
	n, _ := f.ReadAt(buf, 0)
	if last, err := strconv.ParseInt(strings.TrimSpace(string(buf[:n])), 10, 64); err == nil && r.seq < last {
		return false, nil
	}
	if err := f.Truncate(0); err != nil {
		return false, failf("seq_state", "cannot update the sequence state")
	}
	_, err = f.WriteAt([]byte(strconv.FormatInt(r.seq, 10)), 0)
	return err == nil, err
}
