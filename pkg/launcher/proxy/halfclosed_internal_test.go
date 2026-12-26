package proxy

import (
	"net"
	"testing"
	"testing/synctest"
	"time"
)

// halfConn is a pipe that can close its write side, as a TCP connection can. The peer
// does not see the end.
type halfConn struct{ net.Conn }

func (halfConn) CloseWrite() error { return nil }

// TestHalfClosedTunnelEnds checks that a tunnel whose client ended does not wait for
// the idle limit of a host that sends nothing and does not close.
//
// Guards under test: shorten in pipe, in idleConn and in bufConn.
func TestHalfClosedTunnelEnds(t *testing.T) {
	t.Parallel()

	plain := func(c net.Conn) net.Conn { return c }

	for name, tt := range map[string]struct {
		wrap func(c net.Conn) net.Conn
		half time.Duration
		want time.Duration
	}{
		"plain":         {plain, 10 * time.Second, 10 * time.Second},
		"with a buffer": {func(c net.Conn) net.Conn { return &bufConn{Conn: c, r: c} }, 10 * time.Second, 10 * time.Second},
		// A half limit over the idle limit changes nothing.
		"longer half limit": {plain, 2 * tunnelIdle, tunnelIdle},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) { checkHalfClosedEnd(t, tt.wrap, tt.half, tt.want) })
		})
	}
}

// tunnelIdle is the idle limit of the tunnel in TestHalfClosedTunnelEnds.
const tunnelIdle = 2 * time.Minute

// checkHalfClosedEnd closes the client of a tunnel with the half limit half, and wants
// the tunnel to end after want.
func checkHalfClosedEnd(t *testing.T, wrap func(c net.Conn) net.Conn, half, want time.Duration) {
	t.Helper()

	p := new(Proxy)
	p.cfg.Limits.HalfClosedTimeout = half

	client, a := net.Pipe()
	b, host := net.Pipe()

	ended := make(chan struct{})

	go func() {
		p.pipe(newIdleConn(halfConn{a}, tunnelIdle), wrap(newIdleConn(halfConn{b}, tunnelIdle)))
		close(ended)
	}()

	synctest.Wait()

	if err := client.Close(); err != nil {
		t.Error(err)
	}

	if endsIn(t, ended, want-time.Millisecond) || !endsIn(t, ended, time.Millisecond) {
		t.Errorf("the tunnel did not end after %s", want)
	}

	if err := host.Close(); err != nil {
		t.Error(err)
	}
}

// endsIn moves the fake clock by d and reports whether ended is closed then.
func endsIn(t *testing.T, ended <-chan struct{}, d time.Duration) bool {
	t.Helper()

	timer := time.NewTimer(d)
	defer timer.Stop()

	<-timer.C
	synctest.Wait()

	select {
	case <-ended:
		return true
	default:
		return false
	}
}
