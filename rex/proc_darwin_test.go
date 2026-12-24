package main

import (
	"cmp"
	"os"

	"golang.org/x/sys/unix"
)

const (
	termiosRequest = unix.TIOCGETA
	zombieState    = 5
)

func init() {
	os.Setenv("TMPDIR", "/private/tmp")
	os.Setenv("BROKER_REX_TEST_DIR", cmp.Or(os.Getenv("BROKER_REX_TEST_DIR"), "/private/var/tmp"))
}

func processGone(pid int) bool {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	return err != nil || int(info.Proc.P_pid) != pid || info.Proc.P_stat == zombieState
}
