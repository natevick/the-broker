package platform

import (
	"errors"
	"net"
)

var (
	ErrNoPeer    = errors.New("platform: no peer credentials")
	ErrNoProcess = errors.New("platform: no such process")
	ErrBadBootID = errors.New("platform: malformed boot id")
	ErrNoClock   = errors.New("platform: clock unreadable")
	ErrNotUnix   = errors.New("platform: not a unix connection")
)

type Peer struct {
	PID    int
	UID    uint32
	GID    uint32
	Groups []uint32
}

type Snapshot struct {
	PID       int
	Comm      string
	Argv      []string
	ArgvExact bool
	Exe       string
	PPID      int
	StartTime int64
}

func (s *Snapshot) Argv0() string {
	if len(s.Argv) == 0 {
		return ""
	}
	return s.Argv[0]
}

type Arrival interface {
	Covers(startTime int64) bool
}

type System interface {
	PeerCred(conn net.Conn) (Peer, error)
	Snapshot(pid int) (*Snapshot, error)
	BootID() (string, error)
	Arrive() (Arrival, error)
	LookupUID(name string) (uint64, bool)
}
