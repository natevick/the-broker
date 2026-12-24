package aws

import (
	"strconv"
	"syscall"
)

func exec_kill0(pid string) error {
	n, err := strconv.Atoi(pid)
	if err != nil {
		return err
	}
	return syscall.Kill(n, 0)
}
