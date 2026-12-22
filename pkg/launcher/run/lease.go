package run

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const (
	// leaseMargin is the time before the end of the lease at which the launcher
	// counts the claim as lost. The server can give the claim to another runner
	// at the end of the lease, and the step must be dead by then.
	leaseMargin = 5 * time.Second
	// leaseCheckEvery is the time between two checks of the lease.
	leaseCheckEvery = time.Second
	// renewTimeout is the longest time of one renewal. It is a third of the
	// shortest lease, so that a renewal with no answer never uses up a lease.
	renewTimeout = runner.MinLease / renewParts
)

// renewClaim renews the claim one time. A renewal that the server accepted
// starts the lease again, from the time before the request: the server starts it
// later than that, so the launcher never counts a lease as longer than the
// server does.
func (r *phaseRun) renewClaim(ctx context.Context) error {
	sent, err := r.clock()
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, renewTimeout)
	defer cancel()

	resp, err := r.sess.Renew(ctx)
	if errors.Is(err, session.ErrClaimLost) {
		r.markLost()
	}

	if err != nil {
		return fmt.Errorf("renew the claim: %w", err)
	}

	lease := r.leaseOf(&resp)

	r.set(func() {
		r.leaseEnds = sent + lease - leaseMargin
		r.lease = lease
		r.canceled = r.canceled || resp.Canceled
	})

	return nil
}

// renewEvery returns the time between two renewals: a third of the lease of the
// last renewal. A pool that gets a shorter lease changes it.
func (r *phaseRun) renewEvery() time.Duration {
	if r.cfg.RenewEvery > 0 {
		return r.cfg.RenewEvery
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	return max(r.lease/renewParts, minRenewEvery)
}

// leaseOf returns the lease that the answer to a renewal gives. An answer with
// no lease keeps the lease of the session.
func (r *phaseRun) leaseOf(resp *protocol.RenewResponse) time.Duration {
	lease := resp.Lease.Std()
	if lease == 0 {
		lease = r.sess.Lease
	}

	// Defense in depth: the server limits the lease of a pool too; this limit
	// stays so that a wrong answer never keeps a step alive for longer.
	return min(lease, runner.MaxLease)
}

// startLease renews the claim before the first step. The answer that opened the
// session does not say how much of the lease is left, so the launcher starts no
// step before a renewal. It returns false and the exit code when the server did
// not renew the claim.
func (r *phaseRun) startLease(ctx context.Context) (launcher.ExitCode, bool) {
	err := r.retry(ctx, func() error { return r.renewClaim(ctx) })

	switch {
	case err == nil:
		return launcher.ExitOK, true
	case errors.Is(err, session.ErrClaimLost):
		r.log.WarnContext(ctx, "the claim is lost before the first step")

		return launcher.ExitClaimLost, false
	default:
		r.log.WarnContext(ctx, "the server did not renew the claim: no step starts", slog.Any("error", err))

		return launcher.ExitUnreported, false
	}
}

// watchLease records the claim as lost when its lease ends without a renewal,
// until ctx ends. It does not need the server: the renewals can all wait for an
// answer at that time.
func (r *phaseRun) watchLease(ctx context.Context) {
	t := time.NewTicker(leaseCheckEvery)
	defer t.Stop()

	for {
		if r.leaseEnded() {
			r.log.WarnContext(ctx, "the lease of the claim ends without a renewal: the claim is lost")
			r.markLost()

			return
		}

		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// leaseEnded reports whether the lease ended, less the margin. A clock that the
// launcher cannot read ends the lease.
func (r *phaseRun) leaseEnded() bool {
	now, err := r.clock()

	r.mu.Lock()
	defer r.mu.Unlock()

	return err != nil || now >= r.leaseEnds
}
