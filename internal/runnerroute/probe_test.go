package runnerroute_test

import (
	"io"
	"net"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/runnerroute"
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

	got, perr := runnerroute.Probe(t.Context(), server, runnerroute.ProbeLimit)
	if perr != nil {
		t.Fatalf("Probe: %v", perr)
	}

	if got.Isolated {
		t.Fatalf("Probe = isolated for %s, want not isolated", server)
	}

	if got.Reason != runnerroute.ReasonNetworkNotIsolated {
		t.Errorf("Reason = %q, want %q", got.Reason, runnerroute.ReasonNetworkNotIsolated)
	}

	if got.ExitCode != runnerroute.ExitNetworkNotIsolated {
		t.Errorf("ExitCode = %d, want %d", got.ExitCode, runnerroute.ExitNetworkNotIsolated)
	}

	if runnerroute.ExitNetworkNotIsolated != 72 {
		t.Errorf("the exit code of a claim whose probe opened = %d, want 72",
			runnerroute.ExitNetworkNotIsolated)
	}

	if runnerroute.ReasonNetworkNotIsolated != "network-not-isolated" {
		t.Errorf("the reason of the probe = %q, want network-not-isolated",
			runnerroute.ReasonNetworkNotIsolated)
	}

	if runnerroute.ProbeLimit != 2*time.Second {
		t.Errorf("the limit of the probe = %s, want 2s", runnerroute.ProbeLimit)
	}
}

// TestProbeRefusedConnection checks the pass path of the probe: a direct
// connection that the host refuses leaves the claim isolated, with no reason
// and no exit code, so that the launcher runs the phase.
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

	got, perr := runnerroute.Probe(t.Context(), server, runnerroute.ProbeLimit)
	if perr != nil {
		t.Fatalf("Probe: %v", perr)
	}

	if !got.Isolated {
		t.Fatalf("Probe = not isolated for %s, want isolated", server)
	}

	if got.Reason != "" || got.ExitCode != 0 {
		t.Errorf("Reason = %q, ExitCode = %d; want none for an isolated claim",
			got.Reason, got.ExitCode)
	}
}

// TestProbeBadAddress checks that the probe refuses an address that is not a
// host and port, instead of treating it as an open connection.
func TestProbeBadAddress(t *testing.T) {
	t.Parallel()

	if _, err := runnerroute.Probe(t.Context(), "not an address", runnerroute.ProbeLimit); err == nil {
		t.Fatal("Probe of an address that is not valid = nil error, want one")
	}
}
