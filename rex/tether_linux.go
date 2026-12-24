package main

import (
	"context"
	"os/exec"
	"syscall"
)

func tetheredCommand(ctx context.Context, name string, args []string) (*exec.Cmd, func(), error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	return cmd, func() {}, nil
}
