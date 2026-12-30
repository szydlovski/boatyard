package backup

import (
	"context"
	"net"
	"sync/atomic"
	"time"
)

// dialTimeout covers a device's way onto the Tailscale network right after
// Boatyard starts, too.
const dialTimeout = 30 * time.Second

type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

var dialer atomic.Pointer[dialFunc]

// SetDial says how connections to storage locations are made: Boatyard's own
// way onto the Tailscale network, which a NAS at home may be on.
func SetDial(fn func(ctx context.Context, network, addr string) (net.Conn, error)) {
	f := dialFunc(fn)
	dialer.Store(&f)
}

func dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if f := dialer.Load(); f != nil {
		return (*f)(ctx, network, addr)
	}
	return (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, network, addr)
}
