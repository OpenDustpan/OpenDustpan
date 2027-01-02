package storetest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// reasonLiveNotKnown is a part of the reason of a job whose live record does not
// decode.
const reasonLiveNotKnown = "it is not known if a change ran"

// reasonLiveNoStep is a part of the reason of a job that had the phase of the
// change, and no begun step.
const reasonLiveNoStep = "no begin of a change"

// lockLiveChange and lockLiveUnknown are parts of the reasons of the locks.
const (
	lockLiveChange  = "had begun a change on the live server"
	lockLiveUnknown = "the live state of a job could not be read"
)

// liveJobCase is an apply that is queued in the backup, and what happens to it
// between the backup and the restore.
type liveJobCase struct {
	ns namespace.Name
	// act changes the live job j, which a reconcile dispatched. It is nil for a
	// job that waits for an approval in the live data.
	act    func(t *testing.T, l *liveJobs, j *job.Job)
	want   job.State
	reason string
	live   *job.LiveJob
	// lock is a part of the reason of the lock on the workspace, and empty when
	// the restore sets no lock.
	lock string
}

// liveJobs is the installation of a liveJobCase.
type liveJobs struct {
	JobBackup

	records job.RecordStore
	ops     durable.Store
}

func newLiveJobs(t *testing.T, b JobBackup) *liveJobs {
	t.Helper()

	records, ok := b.Jobs.(job.RecordStore)
	if !ok {
		t.Fatal("the store of the jobs keeps no records")
	}

	store, ok := b.Store.(jobEndStore)
	if !ok {
		t.Fatal("the store has no durable operations")
	}

	return &liveJobs{JobBackup: b, records: records, ops: store.DurableOperationsPort()}
}

// dispatch queues the job id of the namespace ns, dispatches it and returns it.
func (l *liveJobs) dispatch(t *testing.T, ns namespace.Name, id job.ID) *job.Job {
	t.Helper()

	mustDo(t, "queue the job", l.Domain.SetJobStates(t.Context(), ns, job.StateQueued))
	reconcileJobs(t, l.JobBackup)

	j, err := l.Jobs.Get(t.Context(), id)
	if err != nil {
		t.Fatalf("read the live job: %v", err)
	}

	return &j
}

func liveJobCases() []liveJobCase {
	begin := func(t *testing.T, l *liveJobs, j *job.Job) {
		t.Helper()

		pc := l.claim(t, j)
		mustDo(t, "begin the step", l.records.BeginStep(t.Context(), pc, j.Spec.Steps[0].Name))
	}

	return []liveJobCase{
		{
			"live-step", begin, job.StateFailed, reasonNotKnown,
			&job.LiveJob{State: job.StateRunning, Step: "refresh", Branch: ""}, lockLiveChange,
		},
		{
			"live-phase", func(t *testing.T, l *liveJobs, j *job.Job) {
				t.Helper()
				l.claim(t, j)
			},
			job.StateFailed, reasonLiveNoStep,
			&job.LiveJob{State: job.StateRunning, Step: "", Branch: ""}, "",
		},
		{
			"live-damaged", func(t *testing.T, l *liveJobs, j *job.Job) {
				t.Helper()
				begin(t, l, j)
				mustDo(t, "damage the live job", l.Domain.DamageJobBody(t.Context(), j.ID))
			},
			job.StateFailed, reasonLiveNotKnown,
			&job.LiveJob{State: "", Step: "", Branch: ""}, lockLiveUnknown,
		},
		{
			"live-ended", func(t *testing.T, l *liveJobs, j *job.Job) {
				t.Helper()
				begin(t, l, j)
				mustDo(t, "end the live job", l.Domain.SetJobStates(t.Context(), "live-ended", job.StateSucceeded))
			},
			job.StateCanceled, reasonStartAgain, nil, "",
		},
		{"live-waits", nil, job.StateCanceled, reasonStartAgain, nil, ""},
		// This case is the last one, because its operation stays open for a claim.
		{
			"live-no-claim", func(*testing.T, *liveJobs, *job.Job) {},
			job.StateCanceled, reasonStartAgain, nil, "",
		},
	}
}

// claim takes the operation of the current phase of the job j for an executor and
// applies the claim to the job.
func (l *liveJobs) claim(t *testing.T, j *job.Job) job.PhaseClaim {
	t.Helper()

	ctx, kind := t.Context(), job.RunnerKind(j.Spec.Pool)
	if j.Spec.Executor == job.ExecutorWriteBack {
		kind = job.KindWriteBack
	}

	op, err := l.ops.Claim(ctx, durable.ClaimRequest{
		Owner: "runner-" + j.Spec.Unit.Namespace().String(), Kinds: []durable.Kind{kind},
		MaxVersions: nil, Lease: time.Hour, TakeCanceled: false,
	}.WithLabels(j.Spec.RequiredLabels()))
	mustDo(t, "claim the operation", err)

	if op.Key != job.PhaseKey(j.ID, j.Current) {
		t.Fatalf("claimed the operation %s, want the one of job %s", op.Key, j.ID)
	}

	ns, err := l.Namespaces.GetNamespace(ctx, j.Spec.Unit.Namespace())
	mustDo(t, "read the namespace", err)

	claimed, err := l.Jobs.Apply(ctx, job.Change{
		Job: j.ID, Version: j.Version, Event: job.EventClaim, Wait: job.WaitNone, Reason: "", Dispatch: nil,
		PlanNotBefore: time.Time{}, Executor: op.Claim.Owner, Claim: &op.Claim, Delivery: nil, MergedAt: time.Time{},
		Approval: nil, End: nil,
	}, ns.Fence(), seedEntries(&restoredJobCases()[0], j.Spec.Unit))
	mustDo(t, "apply the claim", err)

	return job.PhaseClaim{Job: j.ID, Phase: claimed.Current, Fence: ns.Fence(), Claim: op.Claim}
}

// restoreLiveChange proves that a restore names a change that began after the
// backup. The backup holds each apply queued. In the live data, a runner then has
// the job. The restore ends such a job failed and not canceled, and its mark
// holds what the job did. A live record that does not decode does not stop the
// restore. A second restore counts its own jobs only.
func restoreLiveChange(t *testing.T, b JobBackup, kind RestoreKind) {
	t.Helper()

	l := newLiveJobs(t, b)
	cases := liveJobCases()
	ids := make([]job.ID, len(cases))

	for i := range cases {
		ids[i] = l.seedQueued(t, cases[i].ns, &restoredJobCases()[0])
	}

	files, sum, descs := PortableFiles(t, b.Store)

	// One job at a time is dispatched, so each claim gets the job of its case.
	for i := range cases {
		mustDo(t, "queue the job", b.Domain.SetJobStates(t.Context(), cases[i].ns, job.StateAwaitingApproval))
	}

	for i := range cases {
		if cases[i].act != nil {
			cases[i].act(t, l, l.dispatch(t, cases[i].ns, ids[i]))
		}
	}

	restore := func(want backup.JobChanges) {
		_, err := b.Store.StagePortable(
			t.Context(),
			PortableOpener(files),
			backup.WantOf(sum),
			descs,
			StageAs(t, b.Store),
		)
		mustDo(t, "stage the portable backup", err)
		checkJobCounts(t, b, kind, want)
	}

	restore(backup.JobChanges{Canceled: 3, Failed: 3, LockedWorkspaces: 2})

	for i := range cases {
		checkLiveMark(t, b, ids[i], &cases[i])
	}

	// Each live job has ended now, so nothing ran when this restore starts. It
	// keeps the two locks.
	restore(backup.JobChanges{Canceled: 6, Failed: 0, LockedWorkspaces: 2})

	for i := range cases {
		checkLiveLock(t, b, ids[i], cases[i].lock)
	}
}

// restoreLiveCommit proves that a restore names the commit of a write-back that
// began after the backup. The backup holds the write-back queued. In the live
// data its executor began the commit and gave the job back, so the job waits
// again. Its reason names the branch and the trailer of the commit.
func restoreLiveCommit(t *testing.T, b JobBackup, kind RestoreKind) {
	t.Helper()

	ctx, l := t.Context(), newLiveJobs(t, b)
	deliveries := map[namespace.Name]job.Delivery{
		"live-push": job.DeliveryDirectPush, "live-review": job.DeliveryReviewRequest,
	}
	ids := make(map[namespace.Name]job.ID, len(deliveries))

	for ns, delivery := range deliveries {
		c := restoredJobCases()[0]
		c.executor, c.delivery = job.ExecutorWriteBack, delivery
		ids[ns] = l.seedQueued(t, ns, &c)
	}

	files, sum, descs := PortableFiles(t, b.Store)

	for ns := range deliveries {
		mustDo(t, "hold the job", b.Domain.SetJobStates(ctx, ns, job.StateAwaitingApproval))
	}

	for ns, id := range ids {
		l.beginCommitAndGiveBack(t, l.dispatch(t, ns, id), "fix/"+ns.String())
		// The operation of the job stays open. A hold keeps it from the claim of
		// the next job.
		mustDo(t, "take the operation of the job", l.holdOperation(ctx))
	}

	_, err := b.Store.StagePortable(ctx, PortableOpener(files), backup.WantOf(sum), descs, StageAs(t, b.Store))
	mustDo(t, "stage the portable backup", err)
	checkJobCounts(t, b, kind, backup.JobChanges{Canceled: 0, Failed: 2, LockedWorkspaces: 0})

	for ns, id := range ids {
		branch := "fix/" + ns.String()
		live := &job.LiveJob{State: job.StateDispatched, Step: job.WriteBackStepCommit, Branch: branch}

		for _, reason := range []string{reasonNotKnown, branch, job.TrailerJob + ": " + string(id)} {
			checkLiveMark(
				t,
				b,
				id,
				&liveJobCase{ns: ns, act: nil, want: job.StateFailed, reason: reason, live: live, lock: ""},
			)
		}
	}
}

// holdOperation claims the write-back operation that waits, and changes no job.
func (l *liveJobs) holdOperation(ctx context.Context) error {
	_, err := l.ops.Claim(ctx, durable.ClaimRequest{
		Owner: "holder", Kinds: []durable.Kind{job.KindWriteBack},
		MaxVersions: nil, Lease: time.Hour, TakeCanceled: false,
	})

	return err
}

// beginCommitAndGiveBack claims the write-back j, begins its commit on branch and
// gives the job back.
func (l *liveJobs) beginCommitAndGiveBack(t *testing.T, j *job.Job, branch string) {
	t.Helper()

	ctx, pc := t.Context(), l.claim(t, j)

	mustDo(t, "begin the commit", l.records.BeginCommit(ctx, pc, job.DeliveryIntent{Branch: branch, Changes: "abc"}))

	cur, err := l.Jobs.Get(ctx, j.ID)
	mustDo(t, "read the write-back", err)

	got, err := l.Jobs.Apply(ctx, job.Change{
		Job: j.ID, Version: cur.Version, Event: job.EventRelease, Wait: job.WaitNone, Reason: "", Dispatch: nil,
		PlanNotBefore: time.Time{}, Executor: "", Claim: nil, Delivery: nil, MergedAt: time.Time{}, Approval: nil,
		End: &job.OperationEnd{
			Claim: pc.Claim, Kind: job.EndRelease, Refusal: "", Avoid: nil,
			Failure: durable.Failure{Message: "", Final: false, RetryAfter: 0},
			Delay:   0, NoPush: "", Reported: false, LeaseLost: false, UnstoredState: nil,
		},
	}, pc.Fence, seedEntries(&restoredJobCases()[0], j.Spec.Unit))
	mustDo(t, "give the write-back back", err)

	if got.State != job.StateDispatched || got.Intent == nil {
		t.Fatalf(
			"write-back after the give-back = %s, intent %v; want dispatched with its intent",
			got.State,
			got.Intent,
		)
	}
}

// errSwapFails is the error that fails the first try of a swap.
var errSwapFails = errors.New("the first try of the swap fails")

// restoreLiveRetry proves that the mark and the counts come from the last try of
// a swap. The first try fails after it read the live jobs. Then the step of the
// job begins, and the second try names it.
func restoreLiveRetry(t *testing.T, b JobBackup, kind RestoreKind) {
	t.Helper()

	const ns = "live-retry"

	ctx, l := t.Context(), newLiveJobs(t, b)
	id := l.seedQueued(t, ns, &restoredJobCases()[0])
	files, sum, descs := PortableFiles(t, b.Store)
	j := l.dispatch(t, ns, id)
	claim := l.claim(t, j)

	_, err := b.Store.StagePortable(ctx, PortableOpener(files), backup.WantOf(sum), descs, StageAs(t, b.Store))
	mustDo(t, "stage the portable backup", err)

	b.BeforeSwapCommit(func(context.Context) error { return errSwapFails })

	if keeper, ok := b.Store.(backup.AccessKeepingApplier); ok && kind.KeepAccess {
		_, err = keeper.ApplyStagingKeepingAccess(ctx)
	} else {
		err = b.Store.ApplyStaging(ctx)
	}

	if !errors.Is(err, errSwapFails) {
		t.Fatalf("first try of the swap = %v, want %v", err, errSwapFails)
	}

	b.BeforeSwapCommit(nil)

	mustDo(t, "begin the step", l.records.BeginStep(ctx, claim, j.Spec.Steps[0].Name))
	checkJobCounts(t, b, kind, backup.JobChanges{Canceled: 0, Failed: 1, LockedWorkspaces: 1})
	checkLiveMark(t, b, id, &liveJobCase{
		ns: ns, act: nil, want: job.StateFailed, reason: reasonNotKnown,
		live: &job.LiveJob{State: job.StateRunning, Step: "refresh", Branch: ""},
		lock: lockLiveChange,
	})
}

// seedQueued stores the queued job of c in the new namespace ns, with a plan when
// it has a plan phase.
func (l *liveJobs) seedQueued(t *testing.T, ns namespace.Name, c *restoredJobCase) job.ID {
	t.Helper()

	ctx := t.Context()

	fence, err := l.Domain.CreateNamespace(ctx, ns)
	mustDo(t, "create the namespace", err)

	unit, err := l.Domain.CreateUnit(ctx, fence, "opentofu", "network")
	mustDo(t, "create the unit", err)

	seeded := c.job(t, unit)
	// The reconcile dispatches an apply only with a stored plan that is not old,
	// and with gates that allowed it.
	if seeded.Phases[0].Kind == job.PhasePlan {
		seeded.Phases[0].Plan = &job.PlanRef{
			ID: "pln-1", ItemKey: "ik-1", StateVersion: "", Parts: nil,
			CreatedAt: time.Now().UTC().Truncate(time.Millisecond), ExpiresAt: time.Time{}, RedactedAt: time.Time{},
		}
		seeded.Phases[seeded.Current].Decision = &job.PlanDecision{
			Record: gate.NewRecordID(), Result: gate.ResultAllow, Plan: seeded.Phases[0].Plan.Binding(),
			At: seeded.Phases[0].Plan.CreatedAt, Start: nil,
		}
	}

	j, _, err := l.Jobs.Create(ctx, seeded, nil, fence, seedEntries(c, unit))
	mustDo(t, "create the job", err)

	return j.ID
}

// checkJobCounts applies the staged backup. For a restore that keeps the access
// tables it checks the counts of the jobs too.
func checkJobCounts(t *testing.T, b JobBackup, kind RestoreKind, want backup.JobChanges) {
	t.Helper()

	if !kind.KeepAccess {
		ApplyStagedAs(t, b.Store, kind)

		return
	}

	keeper, ok := b.Store.(backup.AccessKeepingApplier)
	if !ok {
		t.Fatal("the store cannot keep the access tables in a restore")
	}

	kept, err := keeper.ApplyStagingKeepingAccess(t.Context())
	mustDo(t, "apply the staged backup and keep the access tables", err)

	if kept.Jobs != want {
		t.Errorf("counts = %+v, want %+v", kept.Jobs, want)
	}
}

// checkLiveMark checks the job id of c after the restore.
func checkLiveMark(t *testing.T, b JobBackup, id job.ID, c *liveJobCase) {
	t.Helper()

	got, err := b.Jobs.Get(t.Context(), id)
	mustDo(t, "read the job of "+c.ns.String(), err)

	if got.State != c.want || !strings.Contains(got.Reason, c.reason) {
		t.Errorf("%s: %s, reason %q; want %s, reason %q", c.ns, got.State, got.Reason, c.want, c.reason)
	}

	if got.Restored == nil || got.Restored.State != job.StateQueued {
		t.Fatalf("%s: mark %+v, want the state queued", c.ns, got.Restored)
	}

	live := got.Restored.Live
	if (live == nil) != (c.live == nil) || live != nil && *live != *c.live {
		t.Errorf("%s: live %+v, want %+v", c.ns, live, c.live)
	}

	checkLiveLock(t, b, id, c.lock)
}

// checkLiveLock checks that the workspace of the job id has the lock of a restore
// with the text want and the job in its reason, or no lock for an empty want.
func checkLiveLock(t *testing.T, b JobBackup, id job.ID, want string) {
	t.Helper()

	store, ok := b.Store.(jobEndStore)
	if !ok {
		t.Fatal("the store has no workspaces")
	}

	j, err := b.Jobs.Get(t.Context(), id)
	mustDo(t, "read the job", err)

	w, err := store.GetWorkspaceByID(t.Context(), workspace.ID(j.Spec.Unit.UnitID()))
	mustDo(t, "read the workspace of the job", err)

	if want == "" {
		if w.Lock.Locked() {
			t.Errorf("job %s: lock %+v, want none", id, w.Lock)
		}

		return
	}

	if !w.Lock.SetByRestore() || !strings.Contains(w.Lock.Reason, want) || !newLockOfJob(w.Lock, id) {
		t.Errorf("job %s: lock %+v, want the lock of a restore with %q and the job", id, w.Lock, want)
	}
}
