package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

var errClock = errors.New("no clock")

// renewTransport answers each renewal with the lease, after the hook ran.
type renewTransport struct {
	*guardTransport

	lease protocol.Duration
	hook  func(ctx context.Context)
}

// Do implements session.Transport.
func (t *renewTransport) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	if req.Path != protocol.PathSessionRenew {
		return t.guardTransport.Do(ctx, req)
	}

	if t.hook != nil {
		t.hook(ctx)
	}

	body, err := json.Marshal(protocol.RenewResponse{
		ExpiresAt: guardClock(), Lease: t.lease, Canceled: false, SessionOpen: false,
	})
	if err != nil {
		return nil, fmt.Errorf("encode the renewal answer: %w", err)
	}

	return &session.Response{Status: 200, Body: body, RetryAfter: 0}, nil
}

// leaseRun returns a run whose renewals go to tr.
func leaseRun(t *testing.T, tr *renewTransport) *phaseRun {
	t.Helper()

	r := guardRun(t, tr.guardTransport, assignmentOf("", ""))
	r.cfg.Client.Transport = tr

	return r
}

// TestRenewClaimSetsTheEndOfTheLease checks the lease that a renewal starts. The
// session of the test has a lease of one minute.
func TestRenewClaimSetsTheEndOfTheLease(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		lease time.Duration
		want  time.Duration
	}{
		{"the lease of the answer", 30 * time.Second, 30 * time.Second},
		{"no lease in the answer", 0, time.Minute},
		{"a lease over the limit", 24 * time.Hour, runner.MaxLease},
		{"a negative lease", -time.Second, -time.Second},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			now := 100 * time.Second
			tr := &renewTransport{guardTransport: newGuardTransport(), lease: protocol.FromStd(tc.lease), hook: nil}
			r := leaseRun(t, tr)
			r.clock = func() (time.Duration, error) { return now, nil }

			// The answer takes 7 seconds: the lease counts from the request.
			tr.hook = func(context.Context) { now += 7 * time.Second }

			if err := r.renewClaim(t.Context()); err != nil {
				t.Fatalf("renewClaim: %v", err)
			}

			if want := 100*time.Second + tc.want - leaseMargin; r.leaseEnds != want {
				t.Fatalf("the lease ends at %v, want %v", r.leaseEnds, want)
			}

			if want := max(tc.want/renewParts, minRenewEvery); r.renewEvery() != want {
				t.Fatalf("renewEvery = %v, want %v", r.renewEvery(), want)
			}
		})
	}
}

// TestARenewalHasALimit checks that one renewal never waits for longer than a
// third of the shortest lease.
func TestARenewalHasALimit(t *testing.T) {
	t.Parallel()

	tr := &renewTransport{guardTransport: newGuardTransport(), lease: 0, hook: func(ctx context.Context) {
		end, ok := ctx.Deadline()
		if left := time.Until(end); !ok || left > runner.MinLease/3 {
			t.Errorf("the renewal has %v left, want at most %v", left, runner.MinLease/3)
		}
	}}

	if err := leaseRun(t, tr).renewClaim(t.Context()); err != nil {
		t.Fatalf("renewClaim: %v", err)
	}
}

// TestLeaseEnded checks the end of the lease at its edge, and that a clock that
// fails ends it.
func TestLeaseEnded(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		now  time.Duration
		err  error
		want bool
	}{
		{"before the end", time.Minute - 1, nil, false},
		{"at the end", time.Minute, nil, true},
		{"after the end", math.MaxInt64, nil, true},
		{"no clock", 0, errClock, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
			r.leaseEnds = time.Minute
			r.clock = func() (time.Duration, error) { return tc.now, tc.err }

			if got := r.leaseEnded(); got != tc.want {
				t.Fatalf("leaseEnded = %t, want %t", got, tc.want)
			}

			reason := ""
			if tc.want {
				reason = claimLostReason
			}

			// No loop watches the lease here: the check before a start works
			// alone.
			if got := r.endReason(); got != reason || r.isLost() != tc.want {
				t.Fatalf("endReason = %q, lost = %t; want %q, %t", got, r.isLost(), reason, tc.want)
			}
		})
	}
}

// TestBootClockMoves checks that the clock of the machine moves forward.
func TestBootClockMoves(t *testing.T) {
	t.Parallel()

	first, err := bootClock()
	if err != nil {
		t.Fatalf("bootClock: %v", err)
	}

	timer := time.NewTimer(20 * time.Millisecond)
	defer timer.Stop()

	<-timer.C

	second, err := bootClock()
	if err != nil {
		t.Fatalf("bootClock: %v", err)
	}

	if d := second - first; d < 20*time.Millisecond || d > time.Minute {
		t.Fatalf("the clock moved by %v in 20 ms", d)
	}
}
