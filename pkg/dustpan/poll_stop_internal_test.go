package dustpan

import (
	"net"
	"testing"
)

// TestShutdownStopsTheRunnerPolls proves the wiring of the stop signal: the
// shutdown of the HTTP server of Run ends the waiting polls, and the drain
// before it does not. A runner polls again at once after an answer, so an
// earlier signal would make it repeat its polls for the length of the drain.
//
// Removal test: remove RegisterOnShutdown from newHTTPServer.
func TestShutdownStopsTheRunnerPolls(t *testing.T) {
	t.Parallel()

	srv := newMuxServer(t, apiOnly())

	var lc net.ListenConfig

	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	httpServer := srv.newHTTPServer(ln, nil)

	srv.ready.drain()

	select {
	case <-srv.polls.ch:
		t.Fatal("the drain ends the polls")
	default:
	}

	if err = httpServer.Shutdown(t.Context()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}

	select {
	case <-srv.polls.ch:
	case <-t.Context().Done():
		t.Fatal("the shutdown did not end the polls")
	}

	if err = ln.Close(); err != nil {
		t.Fatalf("close the listener: %v", err)
	}

	// A second stop does nothing.
	srv.polls.stop()
}
