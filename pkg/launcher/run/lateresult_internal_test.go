//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package run

import (
	"context"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestLateFinishOfAnEarlierLauncher checks the result that a new launcher reads
// from the local state of an earlier one.
func TestLateFinishOfAnEarlierLauncher(t *testing.T) {
	t.Parallel()

	done := newStartingState("one", guardClock())
	done.State, done.ExitCode = stepDone, 0

	noLog := done
	noLog.LogNotStore, noLog.Reason = true, errLogNotStored.Error()+": no answer"

	other := noLog
	other.Reason = "the step timed out"

	for _, tc := range []struct {
		name  string
		state *StepState
		allow bool
		began bool
		ok    bool
	}{
		{"no state", nil, false, false, false},
		{"started", new(newStartingState("one", guardClock())), false, true, false},
		{"started, and may fail", new(newStartingState("one", guardClock())), true, true, false},
		{"done", &done, false, true, true},
		{"done with a log that is not complete", &noLog, false, true, true},
		{"another reason with a log that is not complete", &other, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r, _ := lateRun(t)
			r.sess.Assignment.Steps[0].AllowFailure = tc.allow

			if tc.state != nil {
				if err := r.store.Store("one", *tc.state); err != nil {
					t.Fatalf("store: %v", err)
				}
			}

			if got := r.changeBegan(); got != tc.began {
				t.Errorf("changeBegan = %t, want %t", got, tc.began)
			}

			if f := r.lateFinish(); f.Succeeded != tc.ok || !f.LeaseLost || (f.Message == "") != tc.ok {
				t.Errorf("lateFinish = %+v, want succeeded %t with the mark of the lost lease", f, tc.ok)
			}
		})
	}
}

// TestLateFinishOfABadState checks that a state that the launcher cannot read
// counts as a change that began and has no known end.
func TestLateFinishOfABadState(t *testing.T) {
	t.Parallel()

	r, _ := lateRun(t)
	if err := r.store.Store("one", newStartingState("one", guardClock())); err != nil {
		t.Fatalf("store: %v", err)
	}

	file, err := r.store.fileName("one")
	if err != nil {
		t.Fatalf("fileName: %v", err)
	}

	if err = os.WriteFile(r.store.Path(file), []byte("{"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	if !r.changeBegan() || r.lateFinish().Succeeded {
		t.Error("a state that the launcher cannot read counts as no change or as a success")
	}
}

// TestLateFinishAfterASandboxFailure checks that such a phase never succeeds.
func TestLateFinishAfterASandboxFailure(t *testing.T) {
	t.Parallel()

	done := newStartingState("one", guardClock())
	done.State, done.ExitCode = stepDone, 0

	r, _ := lateRun(t)
	if err := r.store.Store("one", done); err != nil {
		t.Fatalf("store: %v", err)
	}

	r.setSandboxErr(ErrStepDirRemove)

	if f := r.lateFinish(); f.Succeeded {
		t.Errorf("lateFinish = %+v, want a failure", f)
	}
}

// TestLateFinishAfterFailedVariables checks that a phase that got no run variables stays a
// failure after a lost claim, although the step of an earlier launcher succeeded.
//
// Removal test: do not keep the message of the failure.
func TestLateFinishAfterFailedVariables(t *testing.T) {
	t.Parallel()

	done := newStartingState("one", guardClock())
	done.State, done.ExitCode = stepDone, 0

	r, _ := lateRun(t)
	r.sess.Assignment.Variables = true

	if err := r.store.Store("one", done); err != nil {
		t.Fatalf("store: %v", err)
	}

	first := r.runWithVariables(t.Context())
	late := r.lateFinish()

	if first.Succeeded || late.Succeeded || !strings.HasPrefix(first.Message, "run variables: ") ||
		late.Message != first.Message {
		t.Errorf("finish = %+v, late finish = %+v, want the same failure of the variables", first, late)
	}
}

// TestLateResultWhenTheFirstRenewalIsRefused checks that a new launcher whose claim
// is lost before its first step reports the change of an earlier launcher.
func TestLateResultWhenTheFirstRenewalIsRefused(t *testing.T) {
	t.Parallel()

	done := newStartingState("one", guardClock())
	done.State, done.ExitCode = stepDone, 0

	r, tr := lateRun(t)
	if err := r.store.Store("one", done); err != nil {
		t.Fatalf("store: %v", err)
	}

	tr.lost = true

	if code := r.runPhase(t.Context()); code != launcher.ExitClaimLost {
		t.Errorf("exit code = %d, want %d", code, launcher.ExitClaimLost)
	}

	want := protocol.Finish{Succeeded: true, Message: "", ResourcesLeft: nil, LeaseLost: true}
	if len(tr.finishes) != 1 || tr.finishes[0] != want || tr.begins != 0 {
		t.Errorf("finishes = %+v, begins = %d, want one %+v and no begin", tr.finishes, tr.begins, want)
	}
}

// TestLateResultWithABadClock checks that the launcher tries one time when it
// cannot read its clock at the start or later: it cannot tell when to stop.
func TestLateResultWithABadClock(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		away bool
		bad  int
	}{
		{"the server takes it", false, 1},
		{"no answer, bad at the start", true, 1},
		{"no answer, bad later", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r, tr := lateRun(t)
			tr.away = tc.away
			reads := 0
			r.clock = func() (time.Duration, error) {
				reads++
				if reads == tc.bad {
					return 0, os.ErrInvalid
				}

				return time.Duration(reads) * time.Minute, nil
			}
			r.cfg.Sleep = func(context.Context, time.Duration) bool { return true }

			err := r.keepTrying(t.Context(), t.Context(), r.lateFinish())
			if (err != nil) != tc.away || len(tr.finishes) != 1 {
				t.Errorf("keepTrying = %v, finishes = %d, want one", err, len(tr.finishes))
			}
		})
	}
}

// TestLateWait checks that a Retry-After raises a wait, up to the longest one.
func TestLateWait(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ after, want time.Duration }{
		{0, 2 * time.Second},
		{time.Second, 2 * time.Second},
		{10 * time.Second, 10 * time.Second},
		{time.Hour, lateResultPause},
	} {
		err := &session.Error{
			Status:     503,
			Code:       "",
			RetryAfter: tc.after,
			Supported:  "",
		}
		if got := lateWait(err, 2*time.Second); got != tc.want {
			t.Errorf("lateWait(%v) = %v, want %v", tc.after, got, tc.want)
		}
	}
}

// hookTransport runs hook after the answer to each call. An error of hook
// replaces the answer.
type hookTransport struct {
	*guardTransport

	hook func(ctx context.Context, path string) error
}

// Do implements session.Transport.
func (h *hookTransport) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	resp, err := h.guardTransport.Do(ctx, req)
	if hookErr := h.hook(ctx, req.Path); hookErr != nil {
		return nil, hookErr
	}

	return resp, err
}

// doneRun returns a run whose only step ended with success under an earlier
// launcher, so no process starts.
func doneRun(t *testing.T) (*phaseRun, *guardTransport, *hookTransport) {
	t.Helper()

	r, tr := lateRun(t)
	r.cfg.RenewEvery = time.Second

	done := newStartingState("one", guardClock())
	done.State, done.ExitCode = stepDone, 0

	if err := r.store.Store("one", done); err != nil {
		t.Fatalf("store: %v", err)
	}

	hook := &hookTransport{guardTransport: tr, hook: nil}
	r.cfg.Client.Transport = hook

	return r, tr, hook
}

// TestLateFinishHasTheCount checks that a late result has the count of the resources
// that ended before the claim was lost, and that a result of a failure has none.
func TestLateFinishHasTheCount(t *testing.T) {
	t.Parallel()

	n := int64(3)
	left := &protocol.ResourcesLeft{Count: &n, State: strings.Repeat("a", 64)}

	r, _, _ := doneRun(t)
	r.resourcesLeft = left

	if f := r.lateFinish(); !f.Succeeded || !f.LeaseLost || f.ResourcesLeft != left {
		t.Errorf("late finish = %+v, want a success with the count", f)
	}

	failed := newStartingState("one", guardClock())
	failed.State, failed.ExitCode = stepDone, 1

	if err := r.store.Store("one", failed); err != nil {
		t.Fatalf("store: %v", err)
	}

	if f := r.lateFinish(); f.Succeeded || f.ResourcesLeft != nil {
		t.Errorf("late finish of a failed step = %+v, want a failure with no count", f)
	}
}

// TestNoLateResultAfterATakenFinish checks that a claim that ends while the answer
// to the finish is on its way sends no second result: the server has the first.
// As the real transport, the fake loses the answer when the context ends.
func TestNoLateResultAfterATakenFinish(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r, tr, h := doneRun(t)
		h.hook = func(ctx context.Context, path string) error {
			if path != protocol.PathSessionFinish {
				return nil
			}

			tr.mu.Lock()
			tr.lost = true
			tr.mu.Unlock()

			slow, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()

			<-slow.Done()

			return ctx.Err()
		}

		if code := r.runPhase(t.Context()); code != launcher.ExitOK || !r.isLost() {
			t.Errorf("exit code = %d, lost = %t; want 0 after a lost claim", code, r.isLost())
		}

		want := protocol.Finish{Succeeded: true, Message: "", ResourcesLeft: nil, LeaseLost: false}
		if len(tr.finishes) != 1 || tr.finishes[0] != want {
			t.Errorf("finishes = %+v, want one %+v", tr.finishes, want)
		}
	})
}

// TestLateResultWaitsForTheRenewal checks that the result goes out only after the
// last renewal ended, also when that call does not stop at once.
func TestLateResultWaitsForTheRenewal(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r, tr, h := doneRun(t)
		tr.away = true

		var (
			renewals atomic.Int32
			running  atomic.Bool
			late     []bool
		)

		h.hook = func(ctx context.Context, path string) error {
			// A finish with no lost lease can be on its way when the claim ends.
			if path == protocol.PathSessionFinish && tr.lastFinish().LeaseLost {
				late = append(late, running.Load())

				tr.mu.Lock()
				tr.away = false
				tr.mu.Unlock()

				return nil
			}

			// The first renewal comes before the steps.
			if path != protocol.PathSessionRenew || renewals.Add(1) == 1 {
				return nil
			}

			running.Store(true)
			defer running.Store(false)

			r.markLost()
			<-ctx.Done()

			slow, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()

			<-slow.Done()

			return ctx.Err()
		}

		if code := r.runPhase(t.Context()); code != launcher.ExitClaimLost {
			t.Errorf("exit code = %d, want %d", code, launcher.ExitClaimLost)
		}

		if len(late) == 0 || slices.Contains(late, true) {
			t.Errorf("late results during a renewal = %v, want at least one, and none during a renewal", late)
		}
	})
}

// lastFinish returns the last finish that the server got.
func (t *guardTransport) lastFinish() protocol.Finish {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.finishes[len(t.finishes)-1]
}

// lateRun returns a run with one step that changes resources, and its server.
// The phase is a plan phase, because a phase that changes resources needs code and this
// server has none. The rules of the late result read only the steps.
func lateRun(t *testing.T) (*phaseRun, *guardTransport) {
	t.Helper()

	s := stepOf()
	s.Name, s.ChangesResources = "one", true

	a := assignmentOf("job-1", "plan")
	a.Steps = []protocol.Step{s}

	tr := newGuardTransport()
	r := guardRun(t, tr, a)
	r.sess.Assignment = a

	return r, tr
}
