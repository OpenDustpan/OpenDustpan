//go:build e2e

package e2e_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestServerStopsWhileARunnerPolls checks that an idle runner does not hold the
// stop of the server. A poll waits up to 50 seconds and the shutdown 30, so a
// poll that goes on makes the server exit with status 1. StopServer fails the
// test on such a status.
func TestServerStopsWhileARunnerPolls(t *testing.T) {
	t.Parallel()

	if !e2e.UseBinaryServer() {
		t.Skip("this scenario stops the server process")
	}

	env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), e2e.StoreSQLite)
	if env.HAEnabled() {
		t.Skip("this scenario stops one server process")
	}

	rn := env.JoinFakeRunner(t.Context(), t, e2e.Namespace, makeLoopPool(t, env), "idle")
	done := make(chan *protocol.Work, 1)

	go func() {
		defer close(done)

		done <- rn.Poll(t.Context(), t, protocol.MaxPollWait)
	}()

	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()

	select {
	case <-done:
		t.Fatal("the poll of an idle pool did not wait")
	case <-timer.C:
	}

	env.StopServer(t.Context(), t)

	if work, answered := <-done; !answered || work != nil {
		t.Fatalf("poll at the stop = %v, answered %t; want 204", work, answered)
	}
}
