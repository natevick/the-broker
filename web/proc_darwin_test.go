package main

import "golang.org/x/sys/unix"

const zombieState = 5

func processAlive(pid int) bool {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	return err == nil && int(info.Proc.P_pid) == pid && info.Proc.P_stat != zombieState
}
