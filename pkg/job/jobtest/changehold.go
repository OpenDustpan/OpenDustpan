package jobtest

import (
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
)

// HoldRow is the stored change hold of one phase, as the suite reads it.
type HoldRow struct {
	Phase int
	// OpenCode is the reason code of the opening, or empty.
	OpenCode string
	// EndKind is the kind of the end, or empty.
	EndKind string
}

// ChangeHolds is what RunChangeHolds needs.
type ChangeHolds struct {
	RecorderHarness

	// Holds returns the stored change holds of the unit unitID, by phase.
	Holds func(t *testing.T, unitID string) []HoldRow
}

// holdCase is one way in which a phase ends.
type holdCase struct {
	name string
	// end runs the phase of a and ends it.
	end  func(t *testing.T, h RecorderHarness, f fixture, a *job.Assignment)
	want []HoldRow
}

// RunChangeHolds tests that the begin of a step that changes resources stores a
// change hold, and that only the reported result of the phase ends it. Each
// call of newHarness returns stores on an empty database.
func RunChangeHolds(t *testing.T, newHarness func(t *testing.T) ChangeHolds) {
	t.Helper()

	h := newHarness(t)
	f := setUp(t, h.Harness)

	for i, tc := range slices.Concat(confirmedHolds(), openHolds()) {
		// The cases run one after the other, because each claims the next phase.
		a := openApply(t, h.RecorderHarness, f, unitName(i))
		tc.end(t, h.RecorderHarness, f, a)

		j := jobOf(t, h.Harness, a.Claim.Job)
		if got := h.Holds(t, j.Spec.Unit.UnitID()); !slices.Equal(got, tc.want) {
			t.Errorf("%s: holds = %+v, want %+v (job %s, %q)", tc.name, got, tc.want, j.State, j.Reason)
		}

		// A case that leaves its phase claimed must not give it to the next case.
		if !j.State.Terminal() {
			if err := h.Claimer.Release(t.Context(), a.Claim, job.ReleaseGiveBack); err != nil {
				t.Fatalf("%s: Release = %v", tc.name, err)
			}
		}

		if !jobOf(t, h.Harness, j.ID).State.Terminal() {
			cancelJob(t, h.Harness, f, j.ID)
		}
	}
}

// confirmedHolds returns the cases with no hold or with a confirmed end.
func confirmedHolds() []holdCase {
	confirmed := []HoldRow{{Phase: 0, OpenCode: "", EndKind: "confirmed"}}

	return []holdCase{
		{"no changing step began", func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
			t.Helper()
			mustBegin(t, h, a, stepPrepare)
		}, nil},
		{"the changing step runs", func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, noEnd)
		}, []HoldRow{{Phase: 0, OpenCode: "", EndKind: ""}}},
		{"success", func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, 0)
			finishPhase(t, h, a, true)
		}, confirmed},
		{"failure with an exit code of the tool", func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, 1)
			finishPhase(t, h, a, false)
		}, confirmed},
	}
}

// openHolds returns the cases that leave the hold open.
func openHolds() []holdCase {
	opened := func(code string) []HoldRow { return []HoldRow{{Phase: 0, OpenCode: code, EndKind: ""}} }

	return []holdCase{
		{"failure after a signal", func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, killedExit)
			finishPhase(t, h, a, false)
		}, opened("step-not-ended")},
		{"failure with no exit code", func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, -1)
			finishPhase(t, h, a, false)
		}, opened("step-not-ended")},
		{"failure with no end of the step", func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, noEnd)
			finishPhase(t, h, a, false)
		}, opened("step-not-ended")},
		{"the runner gives the phase back", func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, 0)

			if err := h.Claimer.Release(t.Context(), a.Claim, job.ReleaseGiveBack); err != nil {
				t.Fatalf("Release = %v", err)
			}
		}, opened("given-back")},
		{"the lease ends", endByTakeover, opened("lease-ended")},
		{"the server ends the job", func(t *testing.T, h RecorderHarness, f fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, 0)

			j := jobOf(t, h.Harness, a.Claim.Job)
			apply(t, h.Harness, f, change(&j, job.EventPhaseFailed))
		}, opened("reconciled")},
		{"the server ends a canceling job", func(t *testing.T, h RecorderHarness, f fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, 0)

			j := cancelJob(t, h.Harness, f, a.Claim.Job)
			apply(t, h.Harness, f, change(&j, job.EventPhaseFailed))
		}, opened("canceled")},
	}
}

const (
	// killedExit is the exit code of a step that SIGKILL ended.
	killedExit = 137
	// noEnd makes runSteps leave the changing step with no end.
	noEnd = -2
)

// runSteps begins the steps of a, and ends the changing step with exit.
func runSteps(t *testing.T, h RecorderHarness, a *job.Assignment, exit int) {
	t.Helper()

	mustBegin(t, h, a, stepPrepare)
	mustEnd(t, h, a, stepPrepare, 0)
	mustBegin(t, h, a, "apply")

	if exit != noEnd {
		mustEnd(t, h, a, "apply", exit)
	}
}

// finishPhase reports the result of the phase of a.
func finishPhase(t *testing.T, h RecorderHarness, a *job.Assignment, succeeded bool) {
	t.Helper()

	if err := h.Claimer.Finish(t.Context(), a.Claim, job.Outcome{Succeeded: succeeded, Message: ""}); err != nil {
		t.Fatalf("Finish = %v", err)
	}
}

// endByTakeover lets the lease of a end, and another runner asks for work.
func endByTakeover(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
	t.Helper()

	runSteps(t, h, a, 0)
	lapse(t, h.Harness, a)

	j := jobOf(t, h.Harness, a.Claim.Job)

	_, err := h.Claimer.Claim(t.Context(), request(runnerTwo, time.Minute, runnerKind(&j)))
	if !errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("takeover = %v, want durable.ErrNoWork", err)
	}
}
