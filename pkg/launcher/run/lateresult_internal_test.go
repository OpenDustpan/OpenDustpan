package run

import (
	"context"
	"os"
	"testing"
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

	want := protocol.Finish{Succeeded: true, Message: "", LeaseLost: true}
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
			Body:       protocol.Error{Code: "", Message: "", Supported: ""},
			RetryAfter: tc.after,
		}
		if got := lateWait(err, 2*time.Second); got != tc.want {
			t.Errorf("lateWait(%v) = %v, want %v", tc.after, got, tc.want)
		}
	}
}

// lateRun returns a run with one step that changes resources, and its server.
func lateRun(t *testing.T) (*phaseRun, *guardTransport) {
	t.Helper()

	s := stepOf()
	s.Name, s.ChangesResources = "one", true

	a := assignmentOf("", "")
	a.Steps = []protocol.Step{s}

	tr := newGuardTransport()
	r := guardRun(t, tr, a)
	r.sess.Assignment = a

	return r, tr
}
