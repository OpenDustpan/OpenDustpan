package dustpan_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// openPoll sends a poll of f to the server at addr and gives its status.
func openPoll(ctx context.Context, t *testing.T, f *flowRunner, addr string) <-chan int {
	t.Helper()

	raw := encodeFlow(t, protocol.PollRequest{
		Wait: protocol.Duration(protocol.MaxPollWait / time.Millisecond), AssignmentVersion: runner.AssignmentVersion,
	})
	sum := sha256.Sum256(raw)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+protocol.PathPoll, bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	req.Header.Set(protocol.HeaderRelease, "0.0.1")
	req.Header.Set(protocol.HeaderProof, f.proof(protocol.PathPoll, sum[:], f.stamp()))

	var tr http.Transport

	tr.DisableKeepAlives = true
	status := make(chan int, 1)

	go func() {
		defer tr.CloseIdleConnections()

		resp, doErr := tr.RoundTrip(req)
		if doErr != nil {
			status <- 0

			return
		}

		if _, doErr = io.Copy(io.Discard, resp.Body); doErr != nil || resp.Body.Close() != nil {
			status <- 0

			return
		}

		status <- resp.StatusCode
	}()

	return status
}

// closeRecorder is a listener that records its close.
type closeRecorder struct {
	net.Listener

	once   sync.Once
	closed chan struct{}
}

func (l *closeRecorder) Close() error {
	l.once.Do(func() { close(l.closed) })

	if err := l.Listener.Close(); err != nil {
		return fmt.Errorf("close the listener: %w", err)
	}

	return nil
}

// TestRunEndsTheRunnerPolls proves that a runner that waits for work does not
// hold the stop of Run, and that its poll ends after the drain: a runner polls
// again at once after an answer, so an earlier end would make it repeat its
// polls for the length of the drain.
//
// Removal test: remove RegisterOnShutdown from newHTTPServer, give the handler
// no stop signal, or stop the polls at the start of the drain.
func TestRunEndsTheRunnerPolls(t *testing.T) {
	t.Parallel()

	ln := &closeRecorder{Listener: openTestListener(t), once: sync.Once{}, closed: make(chan struct{})}
	s := buildSweepFlowServer(t, func(*sqlite.Store) []dustpan.Option {
		return []dustpan.Option{dustpan.WithListener(ln), dustpan.WithDrainPeriod(time.Second)}
	})
	f := newFlowRunner(t, s.handler, s.now)
	f.join(seedSweepPool(t, s.store))

	ctx, stop := context.WithCancel(t.Context())
	defer stop()

	limit, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	done := runServer(ctx, s.server)
	waitForTCP(t, ln.Addr().String())

	poll := openPoll(limit, t, f, ln.Addr().String())

	stop()

	if status := <-poll; status != http.StatusNoContent {
		t.Fatalf("poll at the stop = %d, want 204", status)
	}

	// The server closes its listener at the end of the drain, before the signal.
	// The test asks the listener and does not dial its port: after the close,
	// another test can get the same port and accept the connection.
	select {
	case <-ln.closed:
	default:
		t.Error("the poll ended in the drain: the listener of the server is still open")
	}

	if err := <-done; err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
}
