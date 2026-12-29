package sandboxroute_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/runner/runneronly/sandboxroute"
)

// closeQuiet closes c. A close that fails at the end of a test has no
// recovery.
func closeQuiet(c io.Closer) {
	if err := c.Close(); err != nil {
		return
	}
}

// TestProbeOpenConnection checks the probe: a direct connection to the server
// that opens ends the claim closed, with the reason network-not-isolated and
// the exit code 72.
func TestProbeOpenConnection(t *testing.T) {
	t.Parallel()

	// A host that allows the direct connection: the listener takes it.
	var lc net.ListenConfig

	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	t.Cleanup(func() { closeQuiet(ln) })

	server := ln.Addr().String()

	got, perr := sandboxroute.Probe(t.Context(), server, sandboxroute.ProbeLimit)
	if perr != nil {
		t.Fatalf("Probe: %v", perr)
	}

	if got.Isolated {
		t.Fatalf("Probe = isolated for %s, want not isolated", server)
	}

	if got.Reason != sandboxroute.ReasonNetworkNotIsolated {
		t.Errorf("Reason = %q, want %q", got.Reason, sandboxroute.ReasonNetworkNotIsolated)
	}

	if got.ExitCode != sandboxroute.ExitNetworkNotIsolated {
		t.Errorf("ExitCode = %d, want %d", got.ExitCode, sandboxroute.ExitNetworkNotIsolated)
	}

	if sandboxroute.ExitNetworkNotIsolated != 72 {
		t.Errorf("the exit code of a claim whose probe opened = %d, want 72",
			sandboxroute.ExitNetworkNotIsolated)
	}

	if sandboxroute.ReasonNetworkNotIsolated != "network-not-isolated" {
		t.Errorf("the reason of the probe = %q, want network-not-isolated",
			sandboxroute.ReasonNetworkNotIsolated)
	}

	if sandboxroute.ProbeLimit != 2*time.Second {
		t.Errorf("the limit of the probe = %s, want 2s", sandboxroute.ProbeLimit)
	}
}

// TestProbeRefusedConnection checks that a direct connection that a host
// refuses is no proof of a drop: a host answered, so the probe fails closed.
func TestProbeRefusedConnection(t *testing.T) {
	t.Parallel()

	// An address on the loopback with no listener: the connection is refused.
	var lc net.ListenConfig

	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	server := ln.Addr().String()

	if cerr := ln.Close(); cerr != nil {
		t.Fatalf("close the listener: %v", cerr)
	}

	got, perr := sandboxroute.Probe(t.Context(), server, sandboxroute.ProbeLimit)
	if !errors.Is(perr, sandboxroute.ErrNotProved) || got.Isolated {
		t.Fatalf("Probe = %+v, %v; want not isolated and ErrNotProved", got, perr)
	}
}

// TestProbeBadAddress checks that the probe refuses an address that is not a
// host and port, instead of treating it as an open connection.
func TestProbeBadAddress(t *testing.T) {
	t.Parallel()

	if _, err := sandboxroute.Probe(t.Context(), "not an address", sandboxroute.ProbeLimit); err == nil {
		t.Fatal("Probe of an address that is not valid = nil error, want one")
	}
}

// TestProbeAddressRefused is the table of hostile addresses of the probe. The
// probe dials an IP address and a port only: a name, a missing part or a
// port of zero is refused with an error, and no dial runs. Guard under test:
// the parse of the address in probe. Without it a name that the sandbox
// cannot resolve would read as a dial that failed, and the claim would pass.
func TestProbeAddressRefused(t *testing.T) {
	t.Parallel()

	cases := []struct{ name, addr string }{
		{"empty", ""},
		{"no host", ":443"},
		{"no port", "127.0.0.1:"},
		{"port zero", "127.0.0.1:0"},
		{"a name", "server.invalid:443"},
		{"no separator", "127.0.0.1"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dialed := false
			dial := func(context.Context, string, string) (net.Conn, error) {
				dialed = true

				return nil, errTestDial
			}

			res, err := sandboxroute.ProbeWith(t.Context(), tc.addr, sandboxroute.ProbeLimit, dial)
			if err == nil {
				t.Fatalf("Probe(%q) = %+v, nil error; want an error", tc.addr, res)
			}

			if res.Isolated {
				t.Errorf("Probe(%q) reports isolated for an address that was not dialed", tc.addr)
			}

			if dialed {
				t.Errorf("Probe(%q) dialed", tc.addr)
			}
		})
	}
}

// errTestDial and errTestBoom are the dial errors of the tests that the probe
// does not know.
var (
	errTestDial = errors.New("dial")
	errTestBoom = errors.New("boom")
)

// TestProbeFailsClosed is the table of dial errors that are no proof of a
// drop. Each gets an error that wraps ErrNotProved and never isolated. Guard
// under test: droppedBy. A probe that reported isolated for each dial error
// would let a claim run when its sandbox has a route and the dial failed for
// another reason.
func TestProbeFailsClosed(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		canceled bool
		expired  bool
		err      error
	}{
		// Guard under test: the check of the parent context. A parent that
		// ended makes every dial fail, so the signs of a drop are no proof,
		// even the sign of the kernel.
		{"canceled parent with an unreachable network", true, false, syscall.ENETUNREACH},
		{"expired parent with an unreachable network", false, true, syscall.ENETUNREACH},
		{"unknown error", false, false, errTestBoom},
		{"timeout before the probe limit", false, false, context.DeadlineExceeded},
		{"dns error", false, false, &net.DNSError{
			UnwrapErr: nil, Err: "no such host", Name: "server.invalid", Server: "", IsTimeout: false,
			IsTemporary: false, IsNotFound: true,
		}},
		{"connection reset", false, false, syscall.ECONNRESET},
		{"canceled context", true, false, context.Canceled},
		{"canceled context with a refusal", true, false, syscall.ECONNREFUSED},
		// A refused connection and an unreachable host mean that a host
		// answered, so the packet did not drop.
		{"refused", false, false, fmt.Errorf("dial: %w", syscall.ECONNREFUSED)},
		{"host unreachable", false, false, fmt.Errorf("dial: %w", syscall.EHOSTUNREACH)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dial := func(context.Context, string, string) (net.Conn, error) { return nil, tc.err }

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			if tc.canceled {
				cancel()
			}

			if tc.expired {
				var stop context.CancelFunc

				// A deadline long past: the parent ended before the dial.
				ctx, stop = context.WithDeadline(ctx, time.Unix(1, 0))
				defer stop()
			}

			res, err := sandboxroute.ProbeWith(ctx, "10.20.0.2:443", sandboxroute.ProbeLimit, dial)
			if !errors.Is(err, sandboxroute.ErrNotProved) {
				t.Fatalf("Probe = %+v, %v; want an error that wraps ErrNotProved", res, err)
			}

			if res.Isolated {
				t.Error("Probe reports isolated with no sign of a drop")
			}
		})
	}
}

// TestProbeLateFailure models a dial result that the probe inspects after
// its timer fires. A timer alone does not say why the connection failed.
func TestProbeLateFailure(t *testing.T) {
	t.Parallel()

	dns := new(net.DNSError)
	dns.Err = "lookup failed"
	dns.UnwrapErr = context.DeadlineExceeded

	cases := []struct {
		name  string
		cause error
	}{
		{"refused", syscall.ECONNREFUSED},
		{"host unreachable", syscall.EHOSTUNREACH},
		{"canceled dial", context.Canceled},
		{"unknown failure", errTestBoom},
		{"DNS timeout", dns},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
				<-ctx.Done()
				return nil, fmt.Errorf("dial: %w", tc.cause)
			}
			res, err := sandboxroute.ProbeWith(t.Context(), "10.20.0.2:443", time.Millisecond, dial)
			if res.Isolated || !errors.Is(err, sandboxroute.ErrNotProved) {
				t.Fatalf("Probe = %+v, %v; want no isolation and ErrNotProved", res, err)
			}
		})
	}
}

// TestProbeDropSigns is the table of the positive signs of a drop: the kernel
// names the network unreachable, and the limit ends the wait. Each leaves the claim isolated.
func TestProbeDropSigns(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
	}{
		{"network unreachable", fmt.Errorf("dial: %w", syscall.ENETUNREACH)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dial := func(context.Context, string, string) (net.Conn, error) { return nil, tc.err }

			res, err := sandboxroute.ProbeWith(t.Context(), "10.20.0.2:443", sandboxroute.ProbeLimit, dial)
			if err != nil || !res.Isolated {
				t.Fatalf("Probe = %+v, %v; want isolated", res, err)
			}
		})
	}

	// Guard under test: the acceptance of os.ErrDeadlineExceeded. A real
	// dialer sets the socket deadline to the dial deadline. When the socket
	// deadline fires first, the dial returns this error while the context
	// timer has not fired yet. The clock of the probe stands at the deadline.
	t.Run("socket deadline before the context timer", func(t *testing.T) {
		t.Parallel()

		var deadline time.Time

		dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
			deadline, _ = ctx.Deadline()

			return nil, socketDeadline()
		}

		res, err := sandboxroute.ProbeWithClock(t.Context(), "10.20.0.2:443", 20*time.Millisecond, dial,
			func() time.Time { return deadline })
		if err != nil || !res.Isolated {
			t.Fatalf("Probe = %+v, %v; want isolated at the limit", res, err)
		}
	})

	t.Run("limit ends the wait", func(t *testing.T) {
		t.Parallel()

		// A dial that eats the packets: it ends only when its context ends.
		dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
			<-ctx.Done()

			return nil, fmt.Errorf("dial: %w", ctx.Err())
		}

		res, err := sandboxroute.ProbeWith(t.Context(), "10.20.0.2:443", 20*time.Millisecond, dial)
		if err != nil || !res.Isolated {
			t.Fatalf("Probe = %+v, %v; want isolated after the limit", res, err)
		}
	})
}

// TestProbeSetsTheLimit checks that the probe gives the dial a deadline that
// is not later than the limit. Guard under test: the timeout of the dial in
// probe. Without it a drop that eats the packets would hang the claim for the
// timeout of the kernel.
func TestProbeSetsTheLimit(t *testing.T) {
	t.Parallel()

	var (
		deadline time.Time
		has      bool
	)

	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		deadline, has = ctx.Deadline()

		return nil, syscall.ENETUNREACH
	}

	// The parent has a deadline far after the limit: a dial deadline before
	// it shows that the probe set its own.
	parent, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()

	parentDeadline, _ := parent.Deadline()

	if _, err := sandboxroute.ProbeWith(parent, "10.20.0.2:443", sandboxroute.ProbeLimit, dial); err != nil {
		t.Fatalf("Probe: %v", err)
	}

	if !has {
		t.Fatal("the dial context has no deadline")
	}

	if !deadline.Before(parentDeadline.Add(-time.Minute)) {
		t.Errorf("the deadline of the dial = %s, want the limit of the probe, not that of the caller", deadline)
	}
}

// socketDeadline is the error of a real dial whose socket deadline fired:
// an *net.OpError that wraps os.ErrDeadlineExceeded.
func socketDeadline() error {
	return &net.OpError{Op: "dial", Net: "tcp", Source: nil, Addr: nil, Err: os.ErrDeadlineExceeded}
}

// TestProbeDeadlineNotConfirmed is the table of deadline errors that the
// clock or the cause of the dial context does not confirm. Each gets an
// error that wraps ErrNotProved and never isolated.
func TestProbeDeadlineNotConfirmed(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		err   error
		limit time.Duration
		// early sets the clock before the dial deadline; otherwise the
		// clock stands at the deadline.
		early bool
		// cancelParent ends the parent when the probe reads the clock, so
		// that the parent ends while the probe waits for the dial context.
		cancelParent bool
	}{
		// Guard under test: the clock check of limitEnded. Without it the
		// probe waits for the timer and reports isolated.
		{"socket deadline before the probe limit", socketDeadline(), 20 * time.Millisecond, true, false},
		{"context deadline before the probe limit", context.DeadlineExceeded, 20 * time.Millisecond, true, false},
		// Guard under test: the cause check of limitEnded. Without it a
		// parent that ends after the parent check counts as the limit.
		{"parent ends during the wait", socketDeadline(), sandboxroute.ProbeLimit, false, true},
		{"parent ends with a context deadline", context.DeadlineExceeded, sandboxroute.ProbeLimit, false, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			var deadline time.Time

			dial := func(dctx context.Context, _, _ string) (net.Conn, error) {
				deadline, _ = dctx.Deadline()

				return nil, tc.err
			}

			clock := func() time.Time {
				if tc.cancelParent {
					cancel()
				}

				if tc.early {
					return deadline.Add(-time.Nanosecond)
				}

				return deadline
			}

			res, err := sandboxroute.ProbeWithClock(ctx, "10.20.0.2:443", tc.limit, dial, clock)
			if !errors.Is(err, sandboxroute.ErrNotProved) || res.Isolated {
				t.Fatalf("Probe = %+v, %v; want no isolation and ErrNotProved", res, err)
			}
		})
	}
}
