package stack_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/jobwritestest"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
)

// jobPort is the port that answers whether a job may write a stack.
type jobPort interface {
	jobwritestest.Port[stack.ID]
	jobwritestest.EncryptPort[stack.ID]
	jobwritestest.LeasePort[stack.ID]
}

// TestJobWritesConformance runs the suite of the port on the adapter in
// memory.
func TestJobWritesConformance(t *testing.T) {
	t.Parallel()

	jobwritestest.RunSuite(t, func(_ *testing.T, j jobwritestest.Job[stack.ID]) jobwritestest.Port[stack.ID] {
		return jobwritestest.Jobs[stack.ID]{j}
	})
	jobwritestest.RunLeaseSuite(t, func(_ *testing.T, j jobwritestest.Job[stack.ID]) jobwritestest.LeasePort[stack.ID] {
		return jobwritestest.Jobs[stack.ID]{j}
	})
	jobwritestest.RunEncryptSuite(t,
		func(_ *testing.T, j jobwritestest.Job[stack.ID]) jobwritestest.EncryptPort[stack.ID] {
			return jobwritestest.Jobs[stack.ID]{j}
		})
}

// errJobStoreDown is the error of a job store that does not answer.
var errJobStoreDown = errors.New("job store down")

// brokenJobs is a job port that cannot read a job.
type brokenJobs struct{}

func (brokenJobs) CheckStateWrite(context.Context, string, stack.ID) error { return errJobStoreDown }

func (brokenJobs) CheckEncrypt(context.Context, string, stack.ID) error { return errJobStoreDown }
func (brokenJobs) CheckLease(context.Context, string, stack.ID) error   { return errJobStoreDown }

// jobWriter is the job that starts updates in the tests of the port.
const jobWriter = "job-a"

// jobUpdate is one method of the service that starts an update.
type jobUpdate struct {
	name string
	// mutates says that the update writes state.
	mutates bool
	// never says that no job starts the update, also with the yes of the port.
	never bool
	start func(ctx context.Context, svc *stack.Updates, f updatesFixture) error
}

// startOf returns the start of an update of plan whose context names the job.
func startOf(plan stack.Plan) func(context.Context, *stack.Updates, updatesFixture) error {
	return func(ctx context.Context, svc *stack.Updates, f updatesFixture) error {
		return startUpdate(ctx, svc, f, plan, "")
	}
}

// startNaming returns the start of an update of plan that names the job itself.
// Its context names no job.
func startNaming(plan stack.Plan) func(context.Context, *stack.Updates, updatesFixture) error {
	return func(ctx context.Context, svc *stack.Updates, f updatesFixture) error {
		return startUpdate(stack.WithJob(ctx, ""), svc, f, plan, stack.JobFrom(ctx))
	}
}

func startUpdate(ctx context.Context, svc *stack.Updates, f updatesFixture, plan stack.Plan, jobID string) error {
	u, err := svc.Create(stack.WithJob(ctx, cmp.Or(jobID, stack.JobFrom(ctx))), f.ref, plan)
	if err != nil {
		return err
	}

	_, err = svc.StartBy(
		ctx,
		f.ref,
		u.ID,
		stack.StartedBy{TokenID: "", JobID: jobID, CLIVersion: "", GateRevision: ""},
		0,
	)

	return err
}

func jobUpdates() []jobUpdate {
	return []jobUpdate{
		{name: "update", mutates: true, never: false, start: startOf(planOf(stack.KindUpdate, false))},
		{
			name:    "update that names the job",
			mutates: true,
			never:   false,
			start:   startNaming(planOf(stack.KindUpdate, false)),
		},
		{name: "refresh", mutates: true, never: false, start: startOf(planOf(stack.KindRefresh, false))},
		{name: "destroy", mutates: true, never: false, start: startOf(planOf(stack.KindDestroy, false))},
		{name: "import", mutates: true, never: false, start: func(
			ctx context.Context, svc *stack.Updates, f updatesFixture,
		) error {
			_, err := svc.Import(ctx, f.ref, "alice", checkpoint(0, `{"imported":true}`))

			return err
		}},
		{name: "restore", mutates: true, never: true, start: func(
			ctx context.Context, svc *stack.Updates, f updatesFixture,
		) error {
			_, err := svc.Restore(ctx, f.ref, 1, "alice", restoreTemplate(f.ref))

			return err
		}},
		{name: "preview", mutates: false, never: false, start: startOf(planOf(stack.KindPreview, false))},
		{name: "dry run", mutates: false, never: false, start: startOf(planOf(stack.KindUpdate, true))},
	}
}

// TestJobStartsUpdatesOnlyWithThePortsAnswer starts updates from a job on a
// service with no adapter and no guard. The service refuses each update that
// writes state when the port refuses the job, when the port cannot answer and
// when it has no port. A preview and a dry run write no state, so they start.
// It fails when the service stops asking the port, or when a missing port or a
// read error lets the update start.
func TestJobStartsUpdatesOnlyWithThePortsAnswer(t *testing.T) {
	t.Parallel()

	jobOf := func(id stack.ID, passed, ended bool) jobPort {
		return jobwritestest.Jobs[stack.ID]{
			{ID: jobWriter, Holds: id, PassedApply: passed, Ended: ended, Canceling: false, StepRuns: false},
		}
	}

	const own = stack.ID("stk-test")

	tests := []struct {
		name string
		jobs jobPort
		want error
	}{
		{"an apply phase", jobOf(own, true, false), nil},
		{"a plan phase", jobOf(own, false, false), stack.ErrJobWrite},
		{"a job that ended", jobOf(own, true, true), stack.ErrJobWrite},
		{"a job of another stack", jobOf("stk-other", true, false), stack.ErrJobWrite},
		{"no port", nil, stack.ErrJobWrite},
		{"a port that cannot answer", brokenJobs{}, errJobStoreDown},
	}

	for _, method := range jobUpdates() {
		for _, tc := range tests {
			t.Run(method.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				want := tc.want
				switch {
				case method.never:
					want = stack.ErrJobNotOwn
				case !method.mutates:
					want = nil
				default:
				}

				checkJobUpdate(t, method, tc.jobs, want)
			})
		}
	}
}

// checkJobUpdate starts the update of method from the job job-a. It fails t
// unless the start gives want, and unless a refused start leaves the state
// version of the stack.
func checkJobUpdate(t *testing.T, method jobUpdate, jobs jobPort, want error) {
	t.Helper()

	f := newUpdates(t)
	seedOneVersion(t, f)

	svc := withManualLocksAndStacks(t, f, nil, jobs, f.store)

	err := method.start(stack.WithJob(t.Context(), jobWriter), svc, f)
	if want == nil {
		if err != nil {
			t.Fatalf("start = %v, want success", err)
		}

		return
	}

	// Only a refused job is a denial. A port that cannot answer is a fault.
	if !errors.Is(err, want) || errors.Is(err, identity.ErrDenied) != errors.Is(want, identity.ErrDenied) {
		t.Fatalf("start = %v, want %v", err, want)
	}

	if v, readErr := svc.LatestStateVersion(t.Context(), f.ref); readErr != nil || v != 1 {
		t.Fatalf("latest state version = %d, %v, want 1: a refused update changed the state", v, readErr)
	}
}

// TestAnUpdateWithNoJobNeverAsksThePort proves that a person starts each update
// on a service with no port.
func TestAnUpdateWithNoJobNeverAsksThePort(t *testing.T) {
	t.Parallel()

	for _, method := range jobUpdates() {
		t.Run(method.name, func(t *testing.T) {
			t.Parallel()

			f := newUpdates(t)
			seedOneVersion(t, f)

			if err := method.start(t.Context(), withManualLocksAndStacks(t, f, nil, nil, f.store), f); err != nil {
				t.Fatalf("start = %v, want success", err)
			}
		})
	}
}

// seedOneVersion gives the stack of f its first state version.
func seedOneVersion(t *testing.T, f updatesFixture) {
	t.Helper()

	if _, err := f.svc.Import(t.Context(), f.ref, "alice", checkpoint(0, `{"seed":true}`)); err != nil {
		t.Fatalf("seed a state version: %v", err)
	}
}

// TestJobChangesNoTags changes the tags of a stack from a job on a service with no
// adapter and no guard. It fails when the service lets a job change tags.
func TestJobChangesNoTags(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		job  string
		want error
	}{
		{"a job", jobWriter, stack.ErrJobWrite},
		{"a person", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			svc, rec, ref := tagService(t, time.Unix(100, 0))

			_, err := svc.UpdateTags(
				stack.WithJob(t.Context(), tc.job), ref, map[string]string{"owner": "mallory"}, zeroEntry(),
			)
			if !errors.Is(err, tc.want) ||
				errors.Is(err, identity.ErrDenied) != errors.Is(tc.want, identity.ErrDenied) {
				t.Fatalf("UpdateTags = %v, want %v", err, tc.want)
			}

			if changed := rec.count() != 0; changed != (tc.want == nil) {
				t.Fatalf("the store got the tags = %t, want %t", changed, tc.want == nil)
			}
		})
	}
}

// TestJobCancelsOnlyWithThePortsAnswer cancels the own update of a job from this job
// on a service with no adapter and no guard. It fails when the service stops
// asking the port. A person cancels an update on a service with no port.
func TestJobCancelsOnlyWithThePortsAnswer(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		job  string
		jobs jobPort
		want error
	}{
		{"a job that may write", jobWriter, jobwritestest.AnyJob[stack.ID]{}, nil},
		{"a job that the port does not know", jobWriter, jobwritestest.Jobs[stack.ID]{}, stack.ErrJobWrite},
		{"no port", jobWriter, nil, stack.ErrJobWrite},
		{"a port that cannot answer", jobWriter, brokenJobs{}, errJobStoreDown},
		{"a person", "", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkJobCancel(t, tc.job, tc.jobs, tc.want)
		})
	}
}

// checkJobCancel starts an update of a job and cancels it from this job. It
// fails t unless the cancel gives refusal, and unless a refused cancel leaves the
// update running.
func checkJobCancel(t *testing.T, job string, jobs jobPort, refusal error) {
	t.Helper()

	f := newUpdates(t)
	svc := withManualLocksAndStacks(t, f, nil, jobs, f.store)

	// The start asks the port too, so it uses the service that lets each job write.
	open := withManualLocksAndStacks(t, f, nil, jobwritestest.AnyJob[stack.ID]{}, f.store)
	u := startedUpdate(t, f, open, job)

	_, err := svc.Cancel(stack.WithJob(t.Context(), job), f.ref, u.ID)
	if !errors.Is(err, refusal) {
		t.Fatalf("cancel = %v, want %v", err, refusal)
	}

	want := stack.StatusCanceled
	if refusal != nil {
		want = stack.StatusRunning
	}

	if after, readErr := svc.Get(t.Context(), f.ref, u.ID); readErr != nil || after.Status != want {
		t.Fatalf("update = %s, %v, want %s", after.Status, readErr, want)
	}
}

// TestUpdatesCheckEncrypt asks the service about the encryption of a request. The port
// decides for a job, and a request with no job needs no port.
func TestUpdatesCheckEncrypt(t *testing.T) {
	t.Parallel()

	canceled := jobwritestest.Job[stack.ID]{
		ID: jobWriter, Holds: "stack-1", PassedApply: true, Ended: false, Canceling: true, StepRuns: true,
	}
	idle := canceled
	idle.StepRuns = false

	for _, tc := range []struct {
		name string
		job  string
		port jobPort
		want error
	}{
		{"a canceled job with a running step", jobWriter, jobwritestest.Jobs[stack.ID]{canceled}, nil},
		{"a canceled job with no running step", jobWriter, jobwritestest.Jobs[stack.ID]{idle}, stack.ErrJobWrite},
		{"no port", jobWriter, nil, stack.ErrJobWrite},
		{"a port that cannot answer", jobWriter, brokenJobs{}, errJobStoreDown},
		{"a person with no port", "", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newUpdates(t)
			svc := withManualLocksAndStacks(t, f, nil, tc.port, f.store)

			err := svc.CheckEncrypt(stack.WithJob(t.Context(), tc.job), "stack-1")
			if !errors.Is(err, tc.want) {
				t.Fatalf("CheckEncrypt() = %v, want %v", err, tc.want)
			}

			if errors.Is(tc.want, errJobStoreDown) && errors.Is(err, identity.ErrDenied) {
				t.Fatalf("CheckEncrypt() = %v, want a failure that is not a denial", err)
			}
		})
	}
}

// startedUpdate makes and starts an update of the stack of f with svc, from the job
// job, or from a person when job is empty.
func startedUpdate(t *testing.T, f updatesFixture, svc *stack.Updates, job string) stack.Update {
	t.Helper()

	ctx := stack.WithJob(t.Context(), job)

	u, err := svc.Create(ctx, f.ref, planOf(stack.KindUpdate, false))
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	by := stack.StartedBy{TokenID: "", JobID: job, CLIVersion: "", GateRevision: ""}
	if _, err = svc.StartBy(ctx, f.ref, u.ID, by, 0); err != nil {
		t.Fatalf("start: %v", err)
	}

	return u
}

// ownUpdateCase is one caller that starts or cancels an update of one maker. All
// makers and callers have the subject alice. An empty job is alice without a job.
type ownUpdateCase struct {
	name          string
	maker, caller string
	want          error
}

func ownUpdateCases() []ownUpdateCase {
	return []ownUpdateCase{
		{"the job that made the update", jobWriter, jobWriter, nil},
		{"a second job of the same starter", jobWriter, "job-b", stack.ErrJobNotOwn},
		{"a job on an update of its starter", "", jobWriter, stack.ErrJobNotOwn},
		{"a job with an ID that differs only in case", jobWriter, "JOB-A", stack.ErrJobNotOwn},
		{"a job with an ID that starts the same", jobWriter, jobWriter + "a", stack.ErrJobNotOwn},
		{"a person on the update of a job", jobWriter, "", nil},
		{"a person on the update of a person", "", "", nil},
	}
}

// TestJobStartsOnlyItsOwnUpdate starts an update from each caller of the table. The
// port lets each job write the stack, so only the maker of the update refuses. A
// preview writes no state, and the rule holds for it too. The job comes from the
// context in one run and from the start in the other. It fails when the service
// stops comparing the job of the update.
func TestJobStartsOnlyItsOwnUpdate(t *testing.T) {
	t.Parallel()

	for _, kind := range []stack.UpdateKind{stack.KindUpdate, stack.KindPreview} {
		for _, tc := range ownUpdateCases() {
			for from, caller := range map[string]startCaller{"the context": inContext, "the start": inStart} {
				t.Run(fmt.Sprintf("%s/%s/job of %s", kind, tc.name, from), func(t *testing.T) {
					t.Parallel()

					checkOwnStart(t, kind, tc, caller)
				})
			}
		}
	}
}

// startCaller returns the context and the start of a request of the job job.
type startCaller func(ctx context.Context, job string) (context.Context, stack.StartedBy)

func inContext(ctx context.Context, job string) (context.Context, stack.StartedBy) {
	return stack.WithJob(ctx, job), stack.StartedBy{TokenID: "", JobID: "", CLIVersion: "", GateRevision: ""}
}

func inStart(ctx context.Context, job string) (context.Context, stack.StartedBy) {
	return ctx, stack.StartedBy{TokenID: "", JobID: job, CLIVersion: "", GateRevision: ""}
}

func checkOwnStart(t *testing.T, kind stack.UpdateKind, tc ownUpdateCase, caller startCaller) {
	t.Helper()

	f := newUpdates(t)
	svc := withManualLocksAndStacks(t, f, nil, jobwritestest.AnyJob[stack.ID]{}, f.store)

	u, err := svc.Create(stack.WithJob(t.Context(), tc.maker), f.ref, planOf(kind, false))
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	ctx, by := caller(t.Context(), tc.caller)

	_, err = svc.StartBy(ctx, f.ref, u.ID, by, 0)
	if !errors.Is(err, tc.want) || errors.Is(err, identity.ErrDenied) != (tc.want != nil) {
		t.Fatalf("start = %v, want %v", err, tc.want)
	}

	want := stack.StatusRunning
	if tc.want != nil {
		want = u.Status
	}

	if after, readErr := svc.Get(t.Context(), f.ref, u.ID); readErr != nil || after.Status != want {
		t.Fatalf("update = %s, %v, want %s", after.Status, readErr, want)
	}
}

// TestJobCancelsOnlyItsOwnUpdate cancels a running update from each caller of the
// table. The port lets each job write the stack. It fails when the service stops
// comparing the job of the update.
func TestJobCancelsOnlyItsOwnUpdate(t *testing.T) {
	t.Parallel()

	for _, tc := range ownUpdateCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newUpdates(t)
			svc := withManualLocksAndStacks(t, f, nil, jobwritestest.AnyJob[stack.ID]{}, f.store)
			u := startedUpdate(t, f, svc, tc.maker)

			_, err := svc.Cancel(stack.WithJob(t.Context(), tc.caller), f.ref, u.ID)
			if !errors.Is(err, tc.want) || errors.Is(err, identity.ErrDenied) != (tc.want != nil) {
				t.Fatalf("cancel = %v, want %v", err, tc.want)
			}

			want := stack.StatusCanceled
			if tc.want != nil {
				want = stack.StatusRunning
			}

			if after, readErr := svc.Get(t.Context(), f.ref, u.ID); readErr != nil || after.Status != want {
				t.Fatalf("update = %s, %v, want %s", after.Status, readErr, want)
			}
		})
	}
}

// changedOwner gives the update to a job on its first read only, as when a
// start gives the update to another caller between two reads.
type changedOwner struct {
	stack.UpdateStore

	job   string
	reads int
}

func (s *changedOwner) GetUpdate(ctx context.Context, ref stack.Ref, id stack.UpdateID) (stack.Update, error) {
	u, err := s.UpdateStore.GetUpdate(ctx, ref, id)

	s.reads++
	if s.reads == 1 {
		u.JobID = s.job
	}

	return u, err
}

// TestJobCancelComparesTheJobAgain cancels the update of a person as a job, when only
// the first read names this job. It fails when the cancel does not compare the job of
// the row that it ends.
func TestJobCancelComparesTheJobAgain(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)
	u := startedUpdate(t, f, f.svc, "")
	svc := withUpdateStore(t, f, nil, &changedOwner{UpdateStore: f.store, job: jobWriter, reads: 0})

	_, err := svc.Cancel(stack.WithJob(t.Context(), jobWriter), f.ref, u.ID)
	if !errors.Is(err, stack.ErrJobNotOwn) {
		t.Fatalf("cancel = %v, want %v", err, stack.ErrJobNotOwn)
	}

	if after, readErr := f.svc.Get(t.Context(), f.ref, u.ID); readErr != nil || after.Status != stack.StatusRunning {
		t.Fatalf("update = %s, %v, want %s", after.Status, readErr, stack.StatusRunning)
	}
}

// TestJobCancelsNoUpdateThatDidNotStart cancels an update that no caller started
// yet. It names no job, so the service refuses the job.
func TestJobCancelsNoUpdateThatDidNotStart(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)
	svc := withManualLocksAndStacks(t, f, nil, jobwritestest.AnyJob[stack.ID]{}, f.store)

	u, err := svc.Create(t.Context(), f.ref, planOf(stack.KindUpdate, false))
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	_, err = svc.Cancel(stack.WithJob(t.Context(), jobWriter), f.ref, u.ID)
	if !errors.Is(err, stack.ErrJobNotOwn) || !errors.Is(err, stack.ErrJobWrite) {
		t.Fatalf("cancel = %v, want ErrJobNotOwn that wraps ErrJobWrite", err)
	}
}

// TestRefusedImportOfAJobEndsItsUpdate checks that a failed import ends
// only its new update. The update of the person still holds the stack.
func TestRefusedImportOfAJobEndsItsUpdate(t *testing.T) {
	t.Parallel()
	f := newUpdates(t)
	svc := withManualLocksAndStacks(t, f, nil, jobwritestest.AnyJob[stack.ID]{}, f.store)
	held, err := startPlan(t, svc, f, planOf(stack.KindUpdate, false))
	if err != nil {
		t.Fatalf("start the update of a person: %v", err)
	}
	_, err = svc.Import(stack.WithJob(t.Context(), jobWriter), f.ref, "alice", checkpoint(0, `{"imported":true}`))
	if !errors.Is(err, stack.ErrUpdateConflict) || errors.Is(err, identity.ErrDenied) {
		t.Fatalf("import = %v, want only ErrUpdateConflict", err)
	}
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	if len(f.store.updates) != 2 || f.store.updates[held.ID].Status != stack.StatusRunning {
		t.Fatal("want two updates with the original still running")
	}
	for id, u := range f.store.updates {
		if id != held.ID && (u.Status != stack.StatusCanceled || u.Kind != stack.KindImport || u.JobID != jobWriter) {
			t.Errorf("second update = %s %s %s, want the canceled import of the job", u.Kind, u.Status, u.JobID)
		}
	}
}

// leaseOfJob starts an update of plan as the job job, on a service whose port allows
// each job.
func leaseOfJob(t *testing.T, f updatesFixture, plan stack.Plan, job string) stack.Started {
	t.Helper()

	svc := withManualLocksAndStacks(t, f, nil, jobwritestest.AnyJob[stack.ID]{}, f.store)

	u, err := svc.Create(stack.WithJob(t.Context(), job), f.ref, plan)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	s, err := svc.StartBy(t.Context(), f.ref, u.ID,
		stack.StartedBy{TokenID: "", JobID: job, CLIVersion: "", GateRevision: ""}, 0)
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	return s
}

// TestALeaseEndsWithItsJob sends each lease request of an update that a job started to a
// service whose port gives another answer about the job. The lease itself is valid. Each
// refused request changes nothing: the update still runs with the same lease, and the
// stack has the same version.
func TestALeaseEndsWithItsJob(t *testing.T) {
	t.Parallel()

	type held = jobwritestest.Job[stack.ID]

	live := func(id stack.ID) held {
		return held{ID: jobWriter, Holds: id, PassedApply: true, Ended: false, Canceling: false, StepRuns: false}
	}

	for _, tc := range []struct {
		name string
		job  string
		port func(id stack.ID) jobPort
		// update and preview are the refusals of an update that changes the stack and of a
		// preview.
		update, preview error
	}{
		{"a live job", jobWriter, func(id stack.ID) jobPort { return jobwritestest.Jobs[stack.ID]{live(id)} }, nil, nil},
		{"a canceling job", jobWriter, func(id stack.ID) jobPort {
			j := live(id)
			j.Canceling = true

			return jobwritestest.Jobs[stack.ID]{j}
		}, nil, nil},
		{"a job that ended", jobWriter, func(id stack.ID) jobPort {
			j := live(id)
			j.Ended = true

			return jobwritestest.Jobs[stack.ID]{j}
		}, stack.ErrJobWrite, stack.ErrJobWrite},
		{"a job without the apply decision", jobWriter, func(id stack.ID) jobPort {
			j := live(id)
			j.PassedApply = false

			return jobwritestest.Jobs[stack.ID]{j}
		}, stack.ErrJobWrite, nil},
		{"a job of another stack", jobWriter, func(stack.ID) jobPort {
			return jobwritestest.Jobs[stack.ID]{live("another-stack")}
		}, stack.ErrJobWrite, stack.ErrJobWrite},
		{
			"an unknown job", jobWriter, func(stack.ID) jobPort { return jobwritestest.Jobs[stack.ID]{} },
			stack.ErrJobWrite, stack.ErrJobWrite,
		},
		{"no port", jobWriter, func(stack.ID) jobPort { return nil }, stack.ErrJobWrite, stack.ErrJobWrite},
		{
			"a port that cannot answer", jobWriter, func(stack.ID) jobPort { return brokenJobs{} },
			errJobStoreDown, errJobStoreDown,
		},
		{"a person with no port", "", func(stack.ID) jobPort { return nil }, nil, nil},
	} {
		for _, r := range leaseRequests() {
			t.Run(tc.name+"/update/"+r.name, func(t *testing.T) {
				t.Parallel()
				checkLeaseOfJob(t, tc.port, r, leaseCase{
					plan: planOf(stack.KindUpdate, false), job: tc.job, refusal: tc.update,
				})
			})
			t.Run(tc.name+"/preview/"+r.name, func(t *testing.T) {
				t.Parallel()
				checkLeaseOfJob(t, tc.port, r, leaseCase{
					plan: planOf(stack.KindUpdate, true), job: tc.job, refusal: tc.preview,
				})
			})
		}
	}
}

// leaseCase is an update of plan that the job called job starts, and the refusal of its lease or
// nil.
type leaseCase struct {
	plan    stack.Plan
	job     string
	refusal error
}

// checkLeaseOfJob starts an update of plan as job, and sends r to a service with the
// port of newPort. It fails t unless r gives refusal, or no refusal of a job for nil.
func checkLeaseOfJob(t *testing.T, newPort func(stack.ID) jobPort, r leaseRequest, c leaseCase) {
	t.Helper()

	plan, job, refusal := c.plan, c.job, c.refusal

	f := newUpdates(t)
	s := leaseOfJob(t, f, plan, job)

	st, err := f.store.GetStack(t.Context(), f.ref)
	if err != nil {
		t.Fatalf("read the stack: %v", err)
	}

	svc := withManualLocksAndStacks(t, f, nil, newPort(st.ID), f.store)

	err = r.do(svc, f, s)
	if refusal == nil {
		// A request can fail for its own reason, for example a preview that saves state.
		if errors.Is(err, identity.ErrDenied) {
			t.Fatalf("%s = %v, want no refusal of the job", r.name, err)
		}

		return
	}

	if !errors.Is(err, refusal) {
		t.Fatalf("%s = %v, want %v", r.name, err, refusal)
	}

	after, err := svc.Get(t.Context(), f.ref, s.Update.ID)
	if err != nil || after.Status != stack.StatusRunning || !after.Lease.ExpiresAt.Equal(s.Update.Lease.ExpiresAt) {
		t.Fatalf("update after the refusal = %s with a lease to %s, %v", after.Status, after.Lease.ExpiresAt, err)
	}

	if now, readErr := f.store.GetStack(t.Context(), f.ref); readErr != nil || now.Version != st.Version {
		t.Fatalf("version after the refusal = %d, %v, want %d", now.Version, readErr, st.Version)
	}
}

// TestAForeignTokenLearnsNothingOfTheJob sends each lease request with a token that is
// not the lease, for an update of a job that ended. The answer is the one for a wrong
// lease, and not the refusal of the job.
func TestAForeignTokenLearnsNothingOfTheJob(t *testing.T) {
	t.Parallel()

	for _, r := range leaseRequests() {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()

			f := newUpdates(t)
			s := leaseOfJob(t, f, planOf(stack.KindUpdate, false), jobWriter)

			foreign, err := token.New()
			if err != nil {
				t.Fatalf("new token: %v", err)
			}

			s.Token = foreign

			svc := withManualLocksAndStacks(t, f, nil, jobwritestest.Jobs[stack.ID]{}, f.store)

			err = r.do(svc, f, s)
			if !errors.Is(err, stack.ErrLeaseInvalid) || errors.Is(err, stack.ErrJobWrite) {
				t.Fatalf("%s = %v, want %v", r.name, err, stack.ErrLeaseInvalid)
			}
		})
	}
}
