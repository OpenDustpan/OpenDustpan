package run

import (
	"os"
	"testing"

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
		began bool
		ok    bool
	}{
		{"no state", nil, false, false},
		{"started", new(newStartingState("one", guardClock())), true, false},
		{"done", &done, true, true},
		{"done with a log that is not complete", &noLog, true, true},
		{"another reason with a log that is not complete", &other, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := lateRun(t)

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

	r := lateRun(t)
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

	r := lateRun(t)
	if err := r.store.Store("one", done); err != nil {
		t.Fatalf("store: %v", err)
	}

	r.setSandboxErr(ErrStepDirRemove)

	if f := r.lateFinish(); f.Succeeded {
		t.Errorf("lateFinish = %+v, want a failure", f)
	}
}

// lateRun returns a run with one step that changes resources.
func lateRun(t *testing.T) *phaseRun {
	t.Helper()

	s := stepOf()
	s.Name, s.ChangesResources = "one", true

	a := assignmentOf("", "")
	a.Steps = []protocol.Step{s}

	r := guardRun(t, newGuardTransport(), a)
	r.sess.Assignment = a

	return r
}
