package main

import "golang.org/x/sys/unix"

func parentPID(pid int) int {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(info.Proc.P_pid) != pid {
		return 0
	}
	return int(info.Eproc.Ppid)
}
