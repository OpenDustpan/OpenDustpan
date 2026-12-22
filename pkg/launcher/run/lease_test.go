package run_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// errNoServer is the error of a transport that does not reach the server.
var errNoServer = errors.New("connection refused")

// cutServer is a server that nobody reaches after down is true. A renewal then
// waits for its answer when hang is set, as on a network that drops packets.
type cutServer struct {
	*fakeServer

	down *atomic.Bool
	hang bool
}

// Do implements session.Transport.
func (c cutServer) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	if !c.down.Load() {
		return c.fakeServer.Do(ctx, req)
	}

	if c.hang && req.Path == protocol.PathSessionRenew {
		<-ctx.Done()
	}

	return nil, errNoServer
}

// TestAnUnreachableServerEndsTheStepAtTheLease cuts the server off while a step
// runs. The fake lease is one minute. The launcher kills the step when its own
// clock says that the lease ended, also while a renewal still waits.
func TestAnUnreachableServerEndsTheStepAtTheLease(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		hang bool
	}{
		{"no connection", false},
		{"no answer", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var (
				down atomic.Bool
				now  atomic.Int64
			)

			f := newFake(selfStep(t, "wait", "spawn-wait"), step("after", "true"))
			f.renew = func(int) *session.Response {
				// The fake holds its lock in the call of this hook.
				if strings.Contains(string(bytes.Join(f.logs["wait"], nil)), "child=") {
					down.Store(true)
					now.Store(int64(56 * time.Second))
				}

				return nil
			}

			cfg := config(t, f)
			cfg.Clock = func() (time.Duration, error) { return time.Duration(now.Load()), nil }
			cfg.Client.Transport = cutServer{fakeServer: f, down: &down, hang: tc.hang}
			// The renewal that cuts the server off is accepted with the time
			// before it, so only that lease counts.
			wantExit(t, cfg, launcher.ExitClaimLost)
			wantGone(t, childOf(t, f.log("wait")))

			if f.finishes != 0 || len(f.ends) != 0 || len(f.begun) != 1 {
				t.Fatalf("finishes = %d, ends = %v, begun = %v; want no report and no later step",
					f.finishes, f.ends, f.begun)
			}

			if !strings.Contains(cfg.messages.String(), "the lease of the claim ends without a renewal") {
				t.Fatalf("messages = %q, want the end of the lease", cfg.messages.String())
			}
		})
	}
}

// TestNoStepStartsBeforeARenewal checks that the first renewal comes before the
// first step: the answer that opens the session does not say how much of the
// lease is left.
func TestNoStepStartsBeforeARenewal(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		answer *session.Response
		want   launcher.ExitCode
	}{
		{"claim lost", refusal(409, protocol.ErrorClaimLost), launcher.ExitClaimLost},
		{"server not available", refusal(503, protocol.ErrorInvalid), launcher.ExitUnreported},
		{"refused", refusal(400, protocol.ErrorInvalid), launcher.ExitUnreported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(step("one", "true"))
			f.renew = func(int) *session.Response { return tc.answer }

			wantExit(t, config(t, f), tc.want)

			if len(f.begun) != 0 || f.finishes != 0 {
				t.Fatalf("begun = %v, finishes = %d; want no step and no report", f.begun, f.finishes)
			}
		})
	}
}
