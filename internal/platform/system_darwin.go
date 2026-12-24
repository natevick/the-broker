package platform

import (
	"context"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	psPath              = "/bin/ps"
	dsclPath            = "/usr/bin/dscl"
	psTimeout           = 2 * time.Second
	dsclTimeout         = 5 * time.Second
	procInfoCallPidInfo = 2
	procPidPathInfo     = 11
	procPidPathMax      = 4096
	maxXucredGroups     = 16
)

type darwinSystem struct{}

func Current() System { return darwinSystem{} }

func (darwinSystem) PeerCred(conn net.Conn) (Peer, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return Peer{}, ErrNotUnix
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return Peer{}, err
	}
	var cred *unix.Xucred
	var pid int
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		cred, sockErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		if sockErr == nil {
			pid, sockErr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
		}
	}); err != nil {
		return Peer{}, err
	}
	if sockErr != nil {
		return Peer{}, sockErr
	}
	count := int(cred.Ngroups)
	if pid <= 0 || count < 1 || count > maxXucredGroups {
		return Peer{}, ErrNoPeer
	}
	groups := append([]uint32(nil), cred.Groups[:count]...)
	return Peer{PID: pid, UID: cred.Uid, GID: groups[0], Groups: groups}, nil
}

func cString(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

func kinfo(pid int) (*unix.KinfoProc, error) {
	if pid <= 0 {
		return nil, ErrNoProcess
	}
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(kp.Proc.P_pid) != pid {
		return nil, ErrNoProcess
	}
	return kp, nil
}

func startMicros(kp *unix.KinfoProc) int64 {
	return int64(kp.Proc.P_starttime.Sec)*1_000_000 + int64(kp.Proc.P_starttime.Usec)
}

func commOf(kp *unix.KinfoProc) string {
	comm := make([]byte, len(kp.Proc.P_comm))
	for i, c := range kp.Proc.P_comm {
		comm[i] = byte(c)
	}
	return cString(comm)
}

func pidPath(pid int) string {
	buf := make([]byte, procPidPathMax)
	_, _, errno := syscall.Syscall6(unix.SYS_PROC_INFO, procInfoCallPidInfo, uintptr(pid), procPidPathInfo, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if errno != 0 {
		return ""
	}
	return cString(buf)
}

func psArgs(pid int) ([]string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), psTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, psPath, "-ww", "-o", "args=", "-p", strconv.Itoa(pid))
	cmd.Env = []string{"LC_ALL=C"}
	cmd.Dir = "/"
	out, err := cmd.Output()
	if err != nil {
		return nil, false
	}
	return ParsePSArgs(string(out)), true
}

func (darwinSystem) Snapshot(pid int) (*Snapshot, error) {
	before, err := kinfo(pid)
	if err != nil {
		return nil, err
	}
	argv, ok := psArgs(pid)
	if !ok {
		argv = []string{}
	}
	exe := pidPath(pid)
	after, err := kinfo(pid)
	if err != nil || startMicros(after) != startMicros(before) {
		return nil, ErrNoProcess
	}
	return &Snapshot{
		PID:       pid,
		Comm:      commOf(before),
		Argv:      argv,
		Exe:       exe,
		PPID:      int(before.Eproc.Ppid),
		StartTime: startMicros(before),
	}, nil
}

func (darwinSystem) BootID() (string, error) {
	text, err := unix.Sysctl("kern.bootsessionuuid")
	if err != nil {
		return "", err
	}
	id, ok := NormalizeBootID(text)
	if !ok {
		return "", ErrBadBootID
	}
	return id, nil
}

func readClock() (Reading, error) {
	var raw unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC_RAW, &raw); err != nil {
		return Reading{}, ErrNoClock
	}
	boot, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return Reading{}, ErrNoClock
	}
	return Reading{
		WallMicros: time.Now().UnixMicro(),
		RawNanos:   raw.Nano(),
		BootMicros: int64(boot.Sec)*1_000_000 + int64(boot.Usec),
	}, nil
}

func (darwinSystem) Arrive() (Arrival, error) { return newWallArrival(readClock) }

func (darwinSystem) LookupUID(name string) (uint64, bool) {
	if name == "" || strings.ContainsAny(name, "/\x00") {
		return 0, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), dsclTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, dsclPath, ".", "-read", "/Users/"+name, "UniqueID")
	cmd.Env = []string{}
	cmd.Dir = "/"
	out, err := cmd.Output()
	if err != nil {
		return 0, false
	}
	return ParseDsclUniqueID(string(out))
}
