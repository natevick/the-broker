package main

import (
	"context"
	"os"
	"os/exec"
	"syscall"
)

const killGroupUnlessReleased = `(read -r _ <&3 || kill -KILL 0) >/dev/null 2>&1 & exec "$0" "$@" 3<&-`

func tetheredCommand(ctx context.Context, name string, args []string) (*exec.Cmd, func(), error) {
	held, holder, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", append([]string{"-c", killGroupUnlessReleased, name}, args...)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.ExtraFiles = []*os.File{held}
	release := func() {
		_, _ = holder.WriteString("\n")
		_ = holder.Close()
		_ = held.Close()
	}
	return cmd, release, nil
}
