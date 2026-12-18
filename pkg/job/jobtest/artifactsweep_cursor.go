package jobtest

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
)

// sweepCursorCases are the cases of job.ArtifactSweepCursorStore and of the
// walk of the sweep over it.
func sweepCursorCases() []artifactSweepCase {
	return []artifactSweepCase{
		{"cursor: a new store has no place, and a stored place reads back", testCursorReadsBack},
		{"cursor: a place that is not a job ID is refused and changes nothing", testCursorRefusesBadPlace},
		{"cursor: a stored place that is not a job ID reads ErrDamaged", testCursorDamaged},
		{"sweep: the walk starts after the stored place and stores where it stopped", testSweepWalkFromPlace},
		{"sweep: a damaged place starts the walk at the newest job", testSweepWalkDamagedPlace},
		{"sweep: a place that is not a job ID from the store starts the walk at the newest job", testSweepWalkBadPlace},
	}
}

// requirePlace checks that the store holds the place want.
func requirePlace(t *testing.T, h ArtifactSweepHarness, want job.ID) {
	t.Helper()

	got, err := h.Cursors.ArtifactSweepCursor(t.Context())
	if err != nil || got != want {
		t.Fatalf("ArtifactSweepCursor = %q, %v; want %q", got, err, want)
	}
}

func testCursorReadsBack(t *testing.T, h ArtifactSweepHarness) {
	t.Helper()

	requirePlace(t, h, "")

	for _, place := range []job.ID{"job-0a1", "job-0b2-x", ""} {
		if err := h.Cursors.SetArtifactSweepCursor(t.Context(), place); err != nil {
			t.Fatalf("SetArtifactSweepCursor(%q) = %v", place, err)
		}

		requirePlace(t, h, place)
	}
}

// badPlaces returns hostile values of a place: none is a job ID.
func badPlaces() []job.ID {
	return []job.ID{"job-", "../job-1", "job-1/x", "JOB-1", "job-1\n", "job-1'; --", "x"}
}

func testCursorRefusesBadPlace(t *testing.T, h ArtifactSweepHarness) {
	t.Helper()

	const kept job.ID = "job-kept"

	if err := h.Cursors.SetArtifactSweepCursor(t.Context(), kept); err != nil {
		t.Fatalf("SetArtifactSweepCursor = %v", err)
	}

	for _, bad := range badPlaces() {
		if err := h.Cursors.SetArtifactSweepCursor(t.Context(), bad); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("SetArtifactSweepCursor(%q) = %v, want ErrInvalid", bad, err)
		}

		requirePlace(t, h, kept)
	}
}

func testCursorDamaged(t *testing.T, h ArtifactSweepHarness) {
	t.Helper()

	h.DamageCursor(t)

	got, err := h.Cursors.ArtifactSweepCursor(t.Context())
	if !errors.Is(err, job.ErrDamaged) || got != "" {
		t.Fatalf("ArtifactSweepCursor = %q, %v; want ErrDamaged and no place", got, err)
	}

	// A new place replaces the damaged value.
	if err := h.Cursors.SetArtifactSweepCursor(t.Context(), ""); err != nil {
		t.Fatalf("SetArtifactSweepCursor = %v", err)
	}

	requirePlace(t, h, "")
}

// fixtureJobs is the number of jobs of a sweep fixture: the plan job and the
// log job.
const fixtureJobs = 2

// sweptAllThree is the number of jobs that a run sweeps over a sweep fixture
// when the walk starts at the newest job: both jobs run, so each of the three
// passes reads both.
const sweptAllThree = 3 * fixtureJobs

func testSweepWalkFromPlace(t *testing.T, h ArtifactSweepHarness) {
	t.Helper()

	fx := newSweepFixture(t, h)
	clk := newTestClock(t, h)

	// The log job is the newest job. The walk starts after it, so it reads
	// the plan job only, then reaches the end of the list.
	if err := h.Cursors.SetArtifactSweepCursor(t.Context(), fx.a.Claim.Job); err != nil {
		t.Fatalf("SetArtifactSweepCursor = %v", err)
	}

	res, err := newSweeper(t, h, clk, newGuardSwitch(clk), sweepAfter).Sweep(t.Context())
	if err != nil {
		t.Fatalf("Sweep = %v", err)
	}

	// Both jobs run, so the pass of the live jobs and the pass of the window
	// read both. The walk reads one.
	if res.WalkFrom != fx.a.Claim.Job || res.WalkNext != "" || res.Jobs != 2*fixtureJobs+1 {
		t.Fatalf("Sweep = from %q, next %q, %d jobs; want from %q, no next place, %d jobs",
			res.WalkFrom, res.WalkNext, res.Jobs, fx.a.Claim.Job, 2*fixtureJobs+1)
	}

	requirePlace(t, h, "")

	// The next walk starts at the newest job and reads both.
	res, err = newSweeper(t, h, clk, newGuardSwitch(clk), sweepAfter).Sweep(t.Context())
	if err != nil || res.WalkFrom != "" || res.Jobs != sweptAllThree {
		t.Fatalf("Sweep = %+v, %v; want a walk from the newest job and %d jobs", res, err, sweptAllThree)
	}
}

func testSweepWalkDamagedPlace(t *testing.T, h ArtifactSweepHarness) {
	t.Helper()

	newSweepFixture(t, h)
	clk := newTestClock(t, h)

	h.DamageCursor(t)

	res, err := newSweeper(t, h, clk, newGuardSwitch(clk), sweepAfter).Sweep(t.Context())
	if err != nil || res.WalkRestarted == "" || res.WalkFrom != "" || res.Jobs != sweptAllThree {
		t.Fatalf("Sweep = %+v, %v; want a restart of the walk over %d jobs", res, err, sweptAllThree)
	}

	// The run stored a valid place over the damaged one.
	requirePlace(t, h, "")
}

// lyingCursors gives a place that is not a job ID, as if the check of the
// store failed, and stores each place in the store under test.
type lyingCursors struct {
	job.ArtifactSweepCursorStore

	place job.ID
}

func (c lyingCursors) ArtifactSweepCursor(context.Context) (job.ID, error) {
	return c.place, nil
}

func testSweepWalkBadPlace(t *testing.T, h ArtifactSweepHarness) {
	t.Helper()

	newSweepFixture(t, h)
	clk := newTestClock(t, h)

	for _, bad := range badPlaces() {
		lying := h
		lying.Cursors = lyingCursors{ArtifactSweepCursorStore: h.Cursors, place: bad}

		res, err := newSweeper(t, lying, clk, newGuardSwitch(clk), sweepAfter).Sweep(t.Context())
		if err != nil || res.WalkRestarted == "" || res.WalkFrom != "" || res.Jobs != sweptAllThree {
			t.Fatalf("Sweep with place %q = %+v, %v; want a restart of the walk over %d jobs", bad, res, err,
				sweptAllThree)
		}
	}
}
