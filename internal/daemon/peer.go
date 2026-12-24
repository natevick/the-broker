package daemon

import (
	"context"
	"net"

	"broker/internal/platform"
)

type Caller struct {
	Peer       platform.Peer
	Err        error
	Arrival    platform.Arrival
	ArrivalErr error
}

type callerKey struct{}

func connContext(sys platform.System) func(context.Context, net.Conn) context.Context {
	return func(ctx context.Context, conn net.Conn) context.Context {
		arrival, arrivalErr := sys.Arrive()
		peer, err := sys.PeerCred(conn)
		return context.WithValue(ctx, callerKey{}, Caller{Peer: peer, Err: err, Arrival: arrival, ArrivalErr: arrivalErr})
	}
}

func CallerFrom(ctx context.Context) (Caller, bool) {
	caller, ok := ctx.Value(callerKey{}).(Caller)
	return caller, ok
}
