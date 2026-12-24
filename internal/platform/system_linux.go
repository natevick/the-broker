package platform

import (
	"net"
	"os"

	"golang.org/x/sys/unix"

	"broker/internal/jscompat"
)

const (
	procRoot   = "/proc"
	passwdPath = "/etc/passwd"
)

type linuxSystem struct{}

func Current() System { return linuxSystem{} }

func (linuxSystem) PeerCred(conn net.Conn) (Peer, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return Peer{}, ErrNotUnix
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return Peer{}, err
	}
	var cred *unix.Ucred
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		cred, sockErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return Peer{}, err
	}
	if sockErr != nil {
		return Peer{}, sockErr
	}
	if cred.Pid <= 0 {
		return Peer{}, ErrNoPeer
	}
	return Peer{PID: int(cred.Pid), UID: cred.Uid, GID: cred.Gid}, nil
}

func (linuxSystem) Snapshot(pid int) (*Snapshot, error) {
	snap := ReadProcFS(procRoot, pid)
	if snap == nil {
		return nil, ErrNoProcess
	}
	return snap, nil
}

func (linuxSystem) BootID() (string, error) { return ReadBootIDFS(procRoot) }

type uptimeArrival struct{ ticks int64 }

func (a uptimeArrival) Covers(startTicks int64) bool { return startTicks <= a.ticks }

func (linuxSystem) Arrive() (Arrival, error) {
	ticks, err := ReadUptimeTicksFS(procRoot)
	if err != nil {
		return nil, err
	}
	return uptimeArrival{ticks: ticks}, nil
}

func (linuxSystem) LookupUID(name string) (uint64, bool) {
	text, err := os.ReadFile(passwdPath)
	if err != nil {
		return 0, false
	}
	return ParsePasswdUID(jscompat.DecodeUTF8(text), name)
}
