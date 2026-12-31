package run

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const (
	// lateResultFor is how long the launcher tries to report the result of a
	// phase after it lost the claim. The server takes a result for this long
	// after the end of the lease, so a later one has no effect.
	lateResultFor = 15 * time.Minute
	// lateResultCall is the longest time of one of these calls.
	lateResultCall = 30 * time.Second
	// lateResultPause is the longest wait between two of these calls.
	lateResultPause = 30 * time.Second
	// serverErrors is the first status of the errors of a server or a proxy.
	serverErrors = 500
)

// endLost ends a phase whose claim is lost. When a step that changes resources
// began, it first reports the result of the phase: without it, nobody knows if
// the change was complete. The report never gives the claim back. It says that
// the launcher lost the lease, so that a server can hold the unit for a person.
//
// The caller ended each step, or could not end it after the kill signal: such a
// step gives a failure. No other call of the session goes out.
func (r *phaseRun) endLost(ctx context.Context) launcher.ExitCode {
	if !r.changeBegan() {
		r.log.WarnContext(ctx, "the claim is lost: the launcher reports nothing more")

		return launcher.ExitClaimLost
	}

	f := r.lateFinish()
	r.log.WarnContext(ctx, "the claim is lost: the launcher reports only the result of the phase")

	if err := r.keepTrying(ctx, ctx, f); err != nil {
		r.log.WarnContext(ctx, "the server did not take the result of the phase",
			slog.Bool("succeeded", f.Succeeded), slog.Any("error", err))

		return launcher.ExitClaimLost
	}

	r.log.WarnContext(ctx, "the server took the result of the phase", slog.Bool("succeeded", f.Succeeded))

	return launcher.ExitClaimLost
}

// changeBegan reports whether a step that changes resources began, in this
// launcher or in an earlier one on this work directory. A local state that the
// launcher cannot read counts as begun.
func (r *phaseRun) changeBegan() bool {
	r.mu.Lock()
	began := r.beganChange
	r.mu.Unlock()

	if began {
		return true
	}

	for i := range r.sess.Assignment.Steps {
		s := &r.sess.Assignment.Steps[i]
		if !s.ChangesResources {
			continue
		}

		if _, err := r.store.Load(s.Name); !errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}

	return false
}

// lateFinish returns the result of a phase whose claim is lost. The phase
// succeeded only when each step of it ended with success before the loss. A log
// that is not complete does not change the result of its step: the server was
// not there to take the log. A success has the count of the resources when the
// launcher has one. No count starts after the loss.
func (r *phaseRun) lateFinish() protocol.Finish {
	f := protocol.Finish{
		Succeeded: false, Message: "", ResourcesLeft: nil, LeaseLost: true, UnstoredState: r.storedUnstoredState(),
	}

	// The phase failed before the loss, and the server can have that report. The
	// steps of an earlier launcher do not make it a success.
	if r.inputFailure != "" {
		f.Message = r.inputFailure

		return f
	}

	if r.sandboxFailed() {
		f.Message = "the sandbox of a step failed"

		return f
	}

	for i := range r.sess.Assignment.Steps {
		s := &r.sess.Assignment.Steps[i]
		st, err := r.store.Load(s.Name)
		if err == nil && st.UnstoredState != nil {
			f.UnstoredState = st.UnstoredState
		}
		if msg, failed := lateStepMessage(s.Name, s.AllowFailure, st, err); failed {
			f.Message = msg

			return f
		}
	}

	if f.UnstoredState != nil {
		f.Message = fmt.Sprintf("step %s: %s", f.UnstoredState.Step, recoveryFinishReason(f.UnstoredState))

		return f
	}

	f.Succeeded = true
	f.ResourcesLeft = r.resourcesLeft

	return f
}

func lateStepMessage(name string, allowFailure bool, st StepState, err error) (string, bool) {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Sprintf("step %s did not run: %s", name, claimLostReason), true
	case err != nil || st.State != stepDone:
		return fmt.Sprintf("step %s has no known end: %s", name, claimLostReason), true
	case st.Reason != "" && !logReason(&st):
		return fmt.Sprintf("step %s: %s", name, st.Reason), true
	case st.ExitCode != 0 && !allowFailure:
		return fmt.Sprintf("step %s ended with the exit code %d", name, st.ExitCode), true
	default:
		return "", false
	}
}

// storedUnstoredState returns the recovery file report of the first step of
// the assignment that has one, or nil when no stored state has one.
func (r *phaseRun) storedUnstoredState() *protocol.UnstoredState {
	for i := range r.sess.Assignment.Steps {
		st, err := r.store.Load(r.sess.Assignment.Steps[i].Name)
		if err == nil && st.UnstoredState != nil {
			return st.UnstoredState
		}
	}

	return nil
}

// recoveryFinishReason returns the failure text for a step that left a
// recovery file. It holds no path and no content.
func recoveryFinishReason(report *protocol.UnstoredState) string {
	if report == nil {
		return ""
	}

	if report.Result == job.UnstoredKept {
		return "the step left a recovery file and the server kept it"
	}

	return "the step left a recovery file that the server did not accept: " + report.Reason
}

// logReason reports whether the reason of st only says that the log is not
// complete. Any other reason stays, also when the log failed too.
func logReason(st *StepState) bool {
	return st.LogNotStore &&
		(strings.HasPrefix(st.Reason, errLogNotStored.Error()) || st.Reason == errLogRateEnded.Error())
}

// keepTrying sends f until the server answers, for at most lateResultFor. An
// answer ends the tries, also a refusal, but not an error of the server. A stop
// signal ends the waits: the launcher then tries one last time. The end of waits
// does the same. The end of ctx also ends a call. With a clock that it cannot read, it tries one time.
func (r *phaseRun) keepTrying(ctx, waits context.Context, f protocol.Finish) error {
	began, beganErr := r.clock()

	waits, end := r.untilStop(waits)
	defer end()

	wait := r.cfg.Retry
	if wait <= 0 {
		wait = DefaultRetry
	}

	for {
		err := r.tryFinish(ctx, f)
		if !lateRetry(err) || waits.Err() != nil {
			return err
		}

		now, clockErr := r.clock()
		pause := lateWait(err, wait)

		if beganErr != nil || clockErr != nil || now-began+pause >= lateResultFor {
			return errors.Join(err, beganErr, clockErr)
		}

		r.sleep(waits, pause)

		// The claim ended during the wait, so this result is no longer correct:
		// it does not say that the lease was lost. endLost sends the late one.
		if r.isLost() && !f.LeaseLost {
			return err
		}

		wait *= 2
		wait = min(wait, lateResultPause)
	}
}

// lateWait returns the wait after a call that ended with err. A Retry-After of
// the answer that is longer than wait raises it, up to lateResultPause.
func lateWait(err error, wait time.Duration) time.Duration {
	var answer *session.Error
	if errors.As(err, &answer) && answer.RetryAfter > wait {
		return min(answer.RetryAfter, lateResultPause)
	}

	return wait
}

// lateRetry reports whether a call that ended with err can succeed later: it got
// no answer, or the answer of a server or a proxy that failed.
func lateRetry(err error) bool {
	var answer *session.Error

	return errors.Is(err, session.ErrUnavailable) ||
		(errors.As(err, &answer) && answer.Status >= serverErrors)
}

// tryFinish sends f one time.
func (r *phaseRun) tryFinish(ctx context.Context, f protocol.Finish) error {
	ctx, cancel := context.WithTimeout(ctx, lateResultCall)
	defer cancel()

	if err := r.sess.Finish(ctx, f); err != nil {
		return fmt.Errorf("report the result of the phase: %w", err)
	}

	return nil
}

// untilStop returns a context that ends at a stop signal, and a function that
// ends the watch.
func (r *phaseRun) untilStop(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	go func() {
		defer close(done)

		select {
		case <-r.cfg.Stop:
			cancel()
		case <-ctx.Done():
		}
	}()

	return ctx, func() {
		cancel()
		<-done
	}
}
