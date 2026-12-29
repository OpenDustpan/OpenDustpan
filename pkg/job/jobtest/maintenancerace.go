package jobtest

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/activejobs"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

// maintenanceRaceRounds is the number of rounds of the case that races the
// claim of a job with the start of maintenance mode.
const maintenanceRaceRounds = 10

// maintenanceHarness is a job store and the installation state of one
// database. When the database allows it, the state belongs to another
// instance than the jobs.
type maintenanceHarness struct {
	// Harness is the instance that claims the jobs.
	Harness

	// otherJobs and otherState are the instance that enters maintenance mode.
	otherJobs  job.Store
	otherState maintenance.Store
}

// RunMaintenanceRace checks a claim that starts at the same moment as
// maintenance mode. A runner gets its phase only after the write that makes
// the job running. Either maintenance mode refuses this write, or the list of
// the active jobs after the start of maintenance mode holds the job.
//
// open returns the instance that claims the jobs, and the stores of the
// instance that enters maintenance mode, on one fresh database. A database that
// allows one server only gives the stores of one instance for both.
func RunMaintenanceRace(t *testing.T, open func(t *testing.T) (Harness, job.Store, maintenance.Store)) {
	t.Helper()

	newHarness := func(t *testing.T) maintenanceHarness {
		t.Helper()

		h, jobs, state := open(t)

		return maintenanceHarness{Harness: h, otherJobs: jobs, otherState: state}
	}

	t.Run("a claim that maintenance mode overtakes gets no phase", func(t *testing.T) {
		t.Parallel()
		testClaimAfterMaintenance(t, newHarness(t))
	})
	t.Run("a claim before maintenance mode is in the list after it", func(t *testing.T) {
		t.Parallel()
		testClaimBeforeMaintenance(t, newHarness(t))
	})
	t.Run("a claim at the same moment is refused or is in the list", func(t *testing.T) {
		t.Parallel()
		testClaimRacesMaintenance(t, newHarness(t))
	})
}

// firstClaimWrite creates a job that changes resources, dispatches it, and
// makes the first write of a claim: the claim of its durable operation. It
// returns the job and the second write, which makes the job running.
func firstClaimWrite(t *testing.T, h maintenanceHarness, f fixture) (job.Job, func() error) {
	t.Helper()

	j := create(t, h.Harness, f, newJob(f.unit, job.OperationRefresh, ""), nil)
	j = apply(t, h.Harness, f, dispatch(&j))
	claimOp(t, h.Harness, "runner-1", job.RunnerKind(j.Spec.Pool), time.Minute)

	c := change(&j, job.EventClaim)
	c.Executor = "runner-1"

	return j, func() error {
		_, err := h.Jobs.Apply(t.Context(), c, f.fence, nil)

		return err
	}
}

// enter starts maintenance mode on the other instance.
func (h maintenanceHarness) enter(t *testing.T) {
	t.Helper()

	if err := h.otherState.SetStateIf(t.Context(), maintenance.StateNormal, maintenance.StateMaintenance); err != nil {
		t.Fatalf("start of maintenance mode = %v", err)
	}
}

// leave ends maintenance mode on the other instance.
func (h maintenanceHarness) leave(t *testing.T) {
	t.Helper()

	if err := h.otherState.SetStateIf(t.Context(), maintenance.StateMaintenance, maintenance.StateNormal); err != nil {
		t.Fatalf("end of maintenance mode = %v", err)
	}
}

// lists reports whether the active jobs that the other instance reads hold id.
func (h maintenanceHarness) lists(t *testing.T, id job.ID) bool {
	t.Helper()

	active, err := activejobs.New(h.otherJobs)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	jobs, err := active.ActiveJobs(t.Context())
	if err != nil {
		t.Fatalf("ActiveJobs = %v", err)
	}

	return slices.ContainsFunc(jobs, func(a maintenance.ActiveJob) bool { return a.ID == string(id) })
}

func testClaimAfterMaintenance(t *testing.T, h maintenanceHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	j, second := firstClaimWrite(t, h, f)

	h.enter(t)

	if err := second(); !errors.Is(err, maintenance.ErrInMaintenance) {
		t.Fatalf("second write of the claim in maintenance mode = %v, want ErrInMaintenance", err)
	}

	assertState(t, h.Harness, j.ID, job.StateDispatched)

	if h.lists(t, j.ID) {
		t.Fatal("a job whose runner got no phase is in the list of the active jobs")
	}
}

func testClaimBeforeMaintenance(t *testing.T, h maintenanceHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	j, second := firstClaimWrite(t, h, f)

	if err := second(); err != nil {
		t.Fatalf("second write of the claim = %v", err)
	}

	h.enter(t)

	if !h.lists(t, j.ID) {
		t.Fatal("a running job is not in the list of the active jobs after the start of maintenance mode")
	}
}

func testClaimRacesMaintenance(t *testing.T, h maintenanceHarness) {
	t.Helper()

	f := setUp(t, h.Harness)

	for round := range maintenanceRaceRounds {
		j, second := firstClaimWrite(t, h, f)

		var (
			wg       sync.WaitGroup
			claimErr error
			start    = make(chan struct{})
		)

		wg.Go(func() {
			<-start

			claimErr = second()
		})

		close(start)
		h.enter(t)

		// The list runs as soon as the state is written, also while the write of
		// the claim still runs: a claim that commits after the list has lost.
		listed := h.lists(t, j.ID)

		wg.Wait()

		switch {
		case claimErr == nil && !listed:
			t.Fatalf("round %d: the runner got its phase, and the list does not hold the job", round)
		case claimErr != nil && !errors.Is(claimErr, maintenance.ErrInMaintenance):
			t.Fatalf("round %d: second write of the claim = %v, want nil or ErrInMaintenance", round, claimErr)
		case claimErr != nil && listed:
			t.Fatalf("round %d: the list holds a job whose runner got no phase", round)
		default:
			// The claim and the list agree.
		}

		h.leave(t)
		endRound(t, h, f, j.ID)
	}
}

// endRound cancels the job id and ends it, so that the next round can use the
// unit.
func endRound(t *testing.T, h maintenanceHarness, f fixture, id job.ID) {
	t.Helper()

	j := jobOf(t, h.Harness, id)
	j = apply(t, h.Harness, f, change(&j, job.EventCancel))

	if j.State == job.StateCanceling {
		apply(t, h.Harness, f, change(&j, job.EventLastPhaseDone))
	}
}
