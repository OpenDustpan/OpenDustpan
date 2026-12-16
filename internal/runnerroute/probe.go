package runnerroute

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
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

	return probeVia(ctx, addr, limit, d.DialContext)
}

func probeVia(ctx context.Context, addr string, limit time.Duration, dial dialFunc) (Result, error) {
	// Defense in depth: require an IP literal even though the coordinator
	// resolves the server address. A DNS failure cannot prove isolation.
	ap, err := netip.ParseAddrPort(addr)
	if err != nil || ap.Port() == 0 {
		return Result{}, fmt.Errorf("%w: %q", errProbeAddress, addr)
	}

	// The limit is a deadline of the dial itself, so that a drop that eats
	// the packets costs the limit and not a hung job.
	dialCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	c, err := dial(dialCtx, "tcp", ap.String())
	if err == nil {
		// The connection opened: the sandbox has a direct route around the
		// job proxy. Close it at once; the claim ends before any step runs.
		closeQuiet(c)

		return Result{Isolated: false, Reason: ReasonNetworkNotIsolated, ExitCode: ExitNetworkNotIsolated}, nil
	}

	if droppedBy(ctx, dialCtx, err) {
		// A positive sign: the drop of the route holds.
		return Result{Isolated: true, Reason: "", ExitCode: 0}, nil
	}

	return Result{}, fmt.Errorf("%w: the direct connection failed with no sign of a drop", ErrNotProved)
}

// droppedBy reports whether the dial error err is a positive sign of a drop:
// the limit of the probe ended the wait while the caller context was still
// open, or the kernel named the network unreachable.
func droppedBy(parent, dialCtx context.Context, err error) bool {
	if parent.Err() != nil {
		return false
	}

	if _, dns := errors.AsType[*net.DNSError](err); dns {
		return false
	}

	// The timer can fire after the dial fails but before we inspect its
	// result. Only a deadline error from the dial can prove a timeout.
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.Is(dialCtx.Err(), context.DeadlineExceeded)
	}

	// A refused connection and an unreachable host are no proof: a host
	// answered, so the packet did not drop.
	return errors.Is(err, syscall.ENETUNREACH)
}

// closeQuiet closes c. A close that fails after the answer of the probe is
// read has no recovery and no caller for its error.
func closeQuiet(c io.Closer) {
	if err := c.Close(); err != nil {
		return
	}
}
