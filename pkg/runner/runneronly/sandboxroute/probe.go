package sandboxroute

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"syscall"
	"time"
)

// ProbeLimit is the longest wait of the probe: a wrong rule of the host
// costs this time for each claim, not a hung job.
const ProbeLimit = 2 * time.Second

// The report of a probe that found a direct route. The launcher runs no step
// and ends the claim with them.
const (
	// ReasonNetworkNotIsolated is the reason of a claim whose probe opened a
	// direct connection to the server.
	ReasonNetworkNotIsolated = "network-not-isolated"
	// ExitNetworkNotIsolated is the exit code of the launcher for a claim
	// whose probe opened a direct connection to the server.
	ExitNetworkNotIsolated = 72
)

// errProbeLimit is the cause of the dial context when the limit of the probe
// ends it. Only this cause proves that the limit, and not the caller, ended
// the wait.
var errProbeLimit = errors.New("the limit of the probe ended the wait")

// errProbeAddress is the error for an address that the probe cannot dial.
var errProbeAddress = errors.New("the address of the server is not an IP address and a port")

// Result is the answer of a probe. Isolated is true when the direct
// connection did not open: the sandbox has no route around the job proxy,
// and the launcher runs the phase. Isolated is false only when the
// connection opened; the claim then ends with Reason and ExitCode.
type Result struct {
	// Isolated is true when the direct connection to the server did not open
	// and the probe saw a positive sign of a drop.
	Isolated bool
	// Reason is ReasonNetworkNotIsolated when Isolated is false, and empty
	// otherwise.
	Reason string
	// ExitCode is ExitNetworkNotIsolated when Isolated is false, and 0
	// otherwise.
	ExitCode int
}

// ErrNotProved is the error for a probe that could neither open the direct
// connection nor see a sign that the route drops it: a name that did not
// resolve, a context that ended, or a dial error that the probe does not
// know. Such a claim is not proved isolated, so it fails closed.
var ErrNotProved = errors.New("the isolation of the sandbox is not proved")

// dialFunc opens one TCP connection. The probe takes it as a parameter, so
// that a test gives a dial that fails in a chosen way.
type dialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// Probe tries to open one direct TCP connection to the server at addr, with
// limit as the longest wait. It is the second layer of the route: a drop
// rule that the host kernel ignored leaves the direct connection open, and
// the probe finds it before the first step runs.
//
// The address is an IP address and a port. The probe never resolves a name:
// a name that does not resolve in the sandbox would look like a drop, so the
// caller resolves the host of the server outside the sandbox.
//
// A connection that opens means the sandbox is not isolated: the claim ends
// with Reason and ExitCode, and no step runs. The sandbox is isolated only
// for a positive sign of a drop: the limit ends the wait before the
// connection opens, or the kernel answers that the network is unreachable.
// A refused connection or an unreachable host is no proof, because a host
// answered. Any other
// dial error, and a caller context that ends, is not a proof: the probe
// returns an error that wraps ErrNotProved, and the caller fails closed.
// The text of a dial error holds an address, so it is not kept.
//
// It returns an error also when the probe cannot run, for example for an
// address that is not an IP address and a port.
func Probe(ctx context.Context, addr string, limit time.Duration) (Result, error) {
	var d net.Dialer

	return probeVia(ctx, addr, limit, d.DialContext, time.Now)
}

func probeVia(
	ctx context.Context, addr string, limit time.Duration, dial dialFunc, now func() time.Time,
) (Result, error) {
	// Defense in depth: the probe never resolves a name, because a name that
	// does not resolve in the sandbox would look like a drop. The coordinator
	// resolves the server address and the launcher refuses a server URL whose
	// host is a name; this check stays so that a new caller cannot skip them.
	ap, err := netip.ParseAddrPort(addr)
	if err != nil || ap.Port() == 0 {
		return Result{}, fmt.Errorf("%w: %q", errProbeAddress, addr)
	}

	// The limit is a deadline of the dial itself, so that a drop that eats
	// the packets costs the limit and not a hung job.
	dialCtx, cancel := context.WithTimeoutCause(ctx, limit, errProbeLimit)
	defer cancel()

	c, err := dial(dialCtx, "tcp", ap.String())
	if err == nil {
		// The connection opened: the sandbox has a direct route around the
		// job proxy. Close it at once; the claim ends before any step runs.
		closeQuiet(c)

		return Result{Isolated: false, Reason: ReasonNetworkNotIsolated, ExitCode: ExitNetworkNotIsolated}, nil
	}

	if droppedBy(ctx, dialCtx, err, now) {
		// A positive sign: the drop of the route holds.
		return Result{Isolated: true, Reason: "", ExitCode: 0}, nil
	}

	return Result{}, fmt.Errorf("%w: the direct connection failed with no sign of a drop", ErrNotProved)
}

// droppedBy reports whether the dial error err is a positive sign of a drop:
// the limit of the probe ended the wait while the caller context was still
// open, or the kernel named the network unreachable.
//
// A deadline error has two shapes. The context timer gives
// context.DeadlineExceeded. The socket deadline of a real dialer is set to the
// same instant, and when it fires first the dial gives os.ErrDeadlineExceeded
// while the context can still be open. Both shapes count only when the clock
// of the probe confirms that the dial deadline has passed and the cause of
// the dial context is the limit of the probe.
func droppedBy(parent, dialCtx context.Context, err error, now func() time.Time) bool {
	if parent.Err() != nil {
		return false
	}

	if _, dns := errors.AsType[*net.DNSError](err); dns {
		return false
	}

	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return limitEnded(dialCtx, now)
	}

	// A refused connection and an unreachable host are no proof: a host
	// answered, so the packet did not drop.
	return errors.Is(err, syscall.ENETUNREACH)
}

// limitEnded reports whether the limit of the probe ended the dial context.
// A deadline error that arrives before the dial deadline is no proof. When
// the deadline has passed, the context timer fires at once, so the wait for
// it is short; a parent that ends during the wait gives another cause, and
// the probe fails closed.
func limitEnded(dialCtx context.Context, now func() time.Time) bool {
	deadline, ok := dialCtx.Deadline()
	if !ok || now().Before(deadline) {
		return false
	}

	<-dialCtx.Done()

	return errors.Is(context.Cause(dialCtx), errProbeLimit)
}

// closeQuiet closes c. A close that fails after the answer of the probe is
// read has no recovery and no caller for its error.
func closeQuiet(c io.Closer) {
	if err := c.Close(); err != nil {
		return
	}
}
