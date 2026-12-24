package daemon

import "net"

const (
	execSocketMode    = 0o660
	approveSocketMode = 0o600
	approveBindUmask  = 0o177
)

func listenUnix(path string) (net.Listener, error) {
	return net.Listen("unix", path)
}
