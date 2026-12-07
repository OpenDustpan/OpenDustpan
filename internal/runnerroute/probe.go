package runnerroute

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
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
var errProbeAddress = errors.New("the address of the server is not a host and port")

// Result is the answer of a probe. Isolated is true when the direct
// connection did not open: the sandbox has no route around the job proxy,
// and the launcher runs the phase. Isolated is false only when the
// connection opened; the claim then ends with Reason and ExitCode.
type Result struct {
	// Isolated is true when the direct connection to the server did not open.
	Isolated bool
	// Reason is ReasonNetworkNotIsolated when Isolated is false, and empty
	// otherwise.
	Reason string
	// ExitCode is ExitNetworkNotIsolated when Isolated is false, and 0
	// otherwise.
	ExitCode int
}

// Probe tries to open one direct TCP connection to the server at addr, with
// limit as the longest wait. It is the second layer of the route: a drop
// rule that the host kernel ignored leaves the direct connection open, and
// the probe finds it before the first step runs.
//
// A connection that opens means the sandbox is not isolated: the claim ends
// with Reason and ExitCode, and no step runs. A connection that the host
// refuses, or that the limit ends before it opens, means the sandbox is
// isolated: the packet did not get through. The probe reports isolated for
// each dial that does not open, whatever its reason: the text of a dial
// error holds an address, so it is not kept.
//
// It returns an error only when the probe cannot run, for example for an
// address that is not a host and port.
func Probe(ctx context.Context, addr string, limit time.Duration) (Result, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" || port == "" {
		return Result{}, fmt.Errorf("%w: %q", errProbeAddress, addr)
	}

	var d net.Dialer

	d.Timeout = limit

	c, err := d.DialContext(ctx, "tcp", addr)
	if err == nil {
		// The connection opened: the sandbox has a direct route around the
		// job proxy. Close it at once; the claim ends before any step runs.
		closeQuiet(c)

		return Result{Isolated: false, Reason: ReasonNetworkNotIsolated, ExitCode: ExitNetworkNotIsolated}, nil
	}

	// The connection did not open: the drop of the route holds.
	return Result{Isolated: true, Reason: "", ExitCode: 0}, nil
}

// closeQuiet closes c. A close that fails after the answer of the probe is
// read has no recovery and no caller for its error.
func closeQuiet(c io.Closer) {
	if err := c.Close(); err != nil {
		return
	}
}
