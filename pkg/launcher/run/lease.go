package run

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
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
	leaseCheckEvery = 250 * time.Millisecond
	// killEvery is the time between two signals that end a step. A signal can
	// fail, for example when the machine cannot start the process that sends it.
	killEvery = time.Second
	// renewTimeout is the longest time of one renewal. It is a third of the
	// shortest lease, and renewLoop tries again soon after a failure, so that one
	// renewal with no answer never uses up a lease.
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

	r.mu.Lock()
	r.renewSent = time.Now()
	r.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, renewTimeout)
	defer cancel()

	resp, err := r.sess.Renew(ctx)
	if errors.Is(err, session.ErrClaimLost) {
		r.markLost()
	}

	if err != nil {
		return fmt.Errorf("renew the claim: %w", err)
	}

	lease, err := leaseOf(&resp)
	if err != nil {
		return err
	}

	r.set(func() {
		r.leaseEnds = sent + lease - leaseMargin
		r.lease = lease
		r.canceled = r.canceled || resp.Canceled
	})

	return nil
}

// renewAfter returns the wait before the next renewal, when the last one ended
// with err. It counts from the start of the last renewal, so a slow answer does
// not use up the lease. After a failure, it tries again early.
func (r *phaseRun) renewAfter(err error) time.Duration {
	every := r.renewEvery()
	wait := every

	if err != nil {
		wait /= renewParts
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	return max(wait-time.Since(r.renewSent), min(every, minRenewEvery))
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

// errNoLease reports an answer to a renewal that gives no lease.
var errNoLease = errors.New("the answer to the renewal gives no lease")

// leaseOf returns the lease that the answer to a renewal gives. An answer with
// no lease is refused: the launcher cannot know when the claim ends.
func leaseOf(resp *protocol.RenewResponse) (time.Duration, error) {
	lease := resp.Lease.Std()
	if lease <= 0 {
		return 0, errNoLease
	}

	// Defense in depth: the server limits the lease of a pool too; this limit
	// stays so that a wrong answer never keeps a step alive for longer.
	return min(lease, runner.MaxLease), nil
}

// endLeftSteps ends each step that an earlier launcher on this work directory
// left running. It runs before the first renewal: when the claim is lost, no
// later code reaches these steps, and another runner can have the work. A step
// that it cannot end keeps its state, and resumeStep tries again and refuses.
func (r *phaseRun) endLeftSteps(ctx context.Context) {
	for _, name := range validStepNames(r.sess.Assignment.Steps) {
		st, err := r.store.Load(name)
		if err != nil || st.State != stepRunning {
			continue
		}

		if err := r.endStored(ctx, name, &st); err != nil {
			r.log.ErrorContext(ctx, "end a step of an earlier launcher", slog.String("step", name),
				slog.Any("error", err))
		}
	}
}

// validStepNames returns the names of the steps that can name a file.
//
// Defense in depth: runStep and the step store check the name too; this check
// stays so that a hostile name never reaches a path at the end of a left step.
func validStepNames(steps []protocol.Step) []string {
	names := make([]string, 0, len(steps))

	for i := range steps {
		if job.ValidStepName(steps[i].Name) {
			names = append(names, steps[i].Name)
		}
	}

	return names
}

// startLease renews the claim before the first step. The answer that opened the
// session does not say how much of the lease is left, so the launcher starts no
// step before a renewal. It returns false and the exit code when the server did
// not renew the claim.
func (r *phaseRun) startLease(ctx context.Context) (launcher.ExitCode, bool) {
	// A stop signal ends the wait between two tries, and not the call that runs:
	// an answer to it lets the launcher report the end of the phase.
	wait, end := r.interruptible(ctx)
	defer end()

	err := r.retryWithin(wait, func() error { return r.renewClaim(ctx) })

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
			// The mark comes first: a log that blocks must not hold the kill back.
			r.markLost()
			r.log.WarnContext(ctx, "the lease of the claim ends without a renewal: the claim is lost")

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
