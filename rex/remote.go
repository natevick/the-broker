package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"
)

const (
	remoteProtocol    = 1
	remoteMaxArgs     = 64
	remoteMaxArgBytes = 1 << 20
	remoteMaxRequest  = 2 << 20
	remoteMaxStdout   = 4 << 20
	remoteMaxStderr   = 8 << 10
	remoteDefaultWait = 30 * time.Second
	remoteWaitDetail  = 200
	remoteMessageMax  = 500
)

var (
	sshBin       = "/usr/bin/ssh"
	sshMargin    = 6 * time.Second
	callerMargin = 300 * time.Millisecond
)

type remoteRequest struct {
	Version int      `json:"v"`
	Argv    []string `json:"argv"`
}

func sshArgs(m machineConfig) []string {
	return []string{
		"-T",
		"-o", "BatchMode=yes", "-o", "ForwardAgent=no", "-o", "ForwardX11=no",
		"-o", "ClearAllForwardings=yes", "-o", "PermitLocalCommand=no", "-o", "ConnectTimeout=5",
		"-o", "ServerAliveInterval=5", "-o", "ServerAliveCountMax=2",
		m.SSH, "--", m.Bin, "rpc-stdin",
	}
}

func remoteWait(spec commandSpec, rest []string) time.Duration {
	wait := remoteDefaultWait
	if spec.budget != nil {
		wait = spec.budget(rest) + sshMargin
	}
	if spec.caller > 0 {
		wait = min(wait, spec.caller-callerMargin)
	}
	return wait
}

func runRemote(ctx context.Context, machine string, args []string, spec commandSpec, io streams) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	m, err := cfg.machine(machine)
	if err != nil {
		return err
	}
	_, rest := commandKey(args)
	ctx, cancel := context.WithTimeout(ctx, remoteWait(spec, rest))
	defer cancel()
	payload, err := json.Marshal(remoteRequest{Version: remoteProtocol, Argv: args})
	if err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	cmd := exec.CommandContext(ctx, sshBin, sshArgs(m)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.Stdin = bytes.NewReader(payload)
	out := &cappedWriter{w: io.stdout, max: remoteMaxStdout}
	errOut := &cappedBuffer{max: remoteMaxStderr}
	cmd.Stdout, cmd.Stderr = out, errOut
	cmd.WaitDelay = time.Second
	runErr := cmd.Run()
	switch {
	case runErr == nil:
		return nil
	case ctx.Err() != nil:
		return failf("machine_timeout", "machine %s did not answer in time", machine)
	}
	if reply, ok := relayedError(errOut.Bytes()); ok {
		exit := exitCodeOf(runErr)
		if exit != exitUsage {
			exit = exitFailure
		}
		return &cliError{Code: reply.Error.Code, Message: singleLine(reply.Error.Message, remoteMessageMax), Exit: exit}
	}
	return failf("machine_unreachable", "running broker-rex on machine %s over ssh failed (status %d)%s", machine, exitCodeOf(runErr), sshDetail(errOut.Bytes()))
}

func exitCodeOf(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() > 0 {
		return ee.ExitCode()
	}
	return exitFailure
}

func relayedError(stderr []byte) (herdrErrorReply, bool) {
	var reply herdrErrorReply
	ok := json.Unmarshal(lastLine(bytes.TrimSpace(stderr)), &reply) == nil && errorCodeRE.MatchString(reply.Error.Code)
	return reply, ok
}

func lastLine(b []byte) []byte {
	if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
		return b[i+1:]
	}
	return b
}

func sshDetail(stderr []byte) string {
	line := strings.TrimSpace(cleanText(string(lastLine(bytes.TrimSpace(stderr)))))
	if line == "" {
		return ""
	}
	return ": " + singleLine(line, remoteWaitDetail)
}

type cappedWriter struct {
	w   io.Writer
	max int
	n   int
}

func (c *cappedWriter) Write(p []byte) (int, error) {
	if c.n+len(p) > c.max {
		return 0, errors.New("remote output is too large")
	}
	c.n += len(p)
	return c.w.Write(p)
}

type cappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); room > 0 {
		c.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (c *cappedBuffer) Bytes() []byte { return c.buf.Bytes() }

func runRPCStdin(ctx context.Context, in streams) error {
	raw, err := io.ReadAll(io.LimitReader(in.stdin, remoteMaxRequest+1))
	if err != nil || len(raw) > remoteMaxRequest {
		return usagef("rpc-stdin request is unreadable or too large")
	}
	var req remoteRequest
	if json.Unmarshal(raw, &req) != nil || req.Version != remoteProtocol {
		return usagef("rpc-stdin expects {\"v\":%d,\"argv\":[...]}", remoteProtocol)
	}
	if err := checkRemoteArgv(req.Argv); err != nil {
		return err
	}
	return dispatch(ctx, req.Argv, streams{stdin: bytes.NewReader(nil), stdout: in.stdout, stderr: in.stderr})
}

func checkRemoteArgv(argv []string) error {
	if len(argv) == 0 || len(argv) > remoteMaxArgs {
		return usagef("rpc-stdin needs 1..%d arguments", remoteMaxArgs)
	}
	total := 0
	for _, a := range argv {
		total += len(a)
		if len(a) > remoteMaxArgBytes || strings.ContainsRune(a, 0) {
			return usagef("rpc-stdin argument is too large or contains NUL")
		}
	}
	if total > remoteMaxRequest {
		return usagef("rpc-stdin arguments are too large")
	}
	key, _ := commandKey(argv)
	spec, ok := commands[key]
	if !ok || !spec.remote {
		return usagef("%q cannot be run through rpc-stdin", cleanText(fmt.Sprint(argv[:min(2, len(argv))])))
	}
	return nil
}
