package storetest

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// restoreEndAction is the action of the audit entry of each job that a restore
// ends.
const restoreEndAction = "restore:end-job"

// jobEndStore is the part of a store that the case of the restored jobs reads.
type jobEndStore interface {
	audit.EntryReader
	workspace.Store
	GetUnit(ctx context.Context, unitID string) (inventory.Entry, error)
	DurableOperationsPort() durable.Store
	ListClaims(ctx context.Context, ws workspace.ID) ([]workspace.Claim, error)
	WithClaims(ctx context.Context, ws workspace.ID, fence namespace.Fence, fn func(tx workspace.ClaimTx) error) error
	audit.Store
}

// gateAnswer is what the gates of a job said about its plan before the backup.
type gateAnswer int

const (
	noGates gateAnswer = iota
	// warned is a warn that no person answered, so the job waits.
	warned
	// warnedAndStarted is a warn after which a person started the apply.
	warnedAndStarted
)

// restoredJobCase is one job of the backup and what a restore makes of it.
type restoredJobCase struct {
	name      string
	operation job.Operation
	purpose   job.Purpose
	executor  job.ExecutorKind
	// state is the state of the job in the backup.
	state job.State
	// began records the begin of the step that changes resources.
	began bool
	// want is the state after the restore. ended is true when the restore
	// must end the job.
	want   job.State
	ended  bool
	reason string
	// locked is true when the restore must lock the workspace, because the
	// change of the job began.
	locked bool
	// delivery is the delivery of a write-back. A write-back with a claim has an
	// intent too, so its commit can exist.
	delivery job.Delivery
	claimed  bool
	// cleaned is true when the restore must start the cleanup of the review
	// request and of the branch.
	cleaned bool
	// gates is the answer of the gates in the backup.
	gates gateAnswer
}

const (
	reasonStartAgain = job.ReasonRestored
	reasonNotKnown   = "the result is not known"
)

// restoredJobCases returns a job of each open state, for each kind of job that
// a restore must end and for each kind that it keeps.
func restoredJobCases() []restoredJobCase {
	apply := func(name string, state job.State, began bool, want job.State, reason string) restoredJobCase {
		return restoredJobCase{
			name: name, operation: job.OperationApply, purpose: "", executor: job.ExecutorRunner,
			state: state, began: began, want: want, ended: true, reason: reason, locked: began,
			delivery: "", claimed: false, cleaned: false, gates: noGates,
		}
	}

	cases := []restoredJobCase{
		apply("a queued apply", job.StateQueued, false, job.StateCanceled, reasonStartAgain),
		apply(
			"an apply that waits for approval",
			job.StateAwaitingApproval,
			false,
			job.StateCanceled,
			reasonStartAgain,
		),
		apply("a dispatched apply", job.StateDispatched, false, job.StateCanceled, reasonStartAgain),
		apply("a running apply before its change", job.StateRunning, false, job.StateFailed, reasonStartAgain),
		apply("a running apply after the start of its change", job.StateRunning, true, job.StateFailed, reasonNotKnown),
		apply("a canceled apply before its change", job.StateCanceling, false, job.StateCanceled, reasonStartAgain),
		apply(
			"a canceled apply after the start of its change",
			job.StateCanceling,
			true,
			job.StateFailed,
			reasonNotKnown,
		),
	}

	destroy := cases[0]
	destroy.name, destroy.operation = "a queued destroy", job.OperationDestroy

	writeBack := cases[0]
	writeBack.name, writeBack.executor = "a queued write-back", job.ExecutorWriteBack
	writeBack.delivery = job.DeliveryDirectPush

	waits, started, waitsDestroy := cases[0], cases[0], destroy
	waits.name, waits.gates = "an apply that waits for a person after a warn", warned
	started.name, started.gates = "an apply that a person started after a warn", warnedAndStarted
	waitsDestroy.name, waitsDestroy.gates = "a destroy that waits for a person after a warn", warned

	cases = append(cases, destroy, writeBack, waits, started, waitsDestroy)
	cases = append(cases, claimedWriteBacks(writeBack)...)

	keep := func(name string, op job.Operation, purpose job.Purpose, state job.State) restoredJobCase {
		return restoredJobCase{
			name: name, operation: op, purpose: purpose, executor: job.ExecutorRunner, state: state,
			began: false, want: state, ended: false, reason: "", locked: false,
			delivery: "", claimed: false, cleaned: false, gates: noGates,
		}
	}

	waiting := keep("a write-back that waits for its state", job.OperationApply, "", job.StateAwaitingState)
	waiting.executor, waiting.delivery = job.ExecutorWriteBack, job.DeliveryDirectPush

	return append(cases,
		keep("a queued plan", job.OperationPlan, "", job.StateQueued),
		keep("a queued refresh", job.OperationRefresh, "", job.StateQueued),
		keep("a queued drift check", job.OperationRefresh, job.PurposeDriftCheck, job.StateQueued),
		keep("an apply that ended", job.OperationApply, "", job.StateSucceeded),
		waiting,
	)
}

// claimedWriteBacks returns the write-backs whose commit can exist. The server
// cleans up after a review request, and nobody can undo a direct push.
func claimedWriteBacks(template restoredJobCase) []restoredJobCase {
	states := []job.State{job.StateRunning, job.StateCanceling}
	deliveries := []job.Delivery{job.DeliveryReviewRequest, job.DeliveryDirectPush}
	out := make([]restoredJobCase, 0, len(states)*len(deliveries))

	for _, state := range states {
		for _, delivery := range deliveries {
			c := template
			c.name = fmt.Sprintf("a write-back with a commit, %s, %s", state, delivery)
			c.state, c.delivery, c.claimed = state, delivery, true
			c.want, c.reason = job.StateFailed, reasonNotKnown
			c.cleaned = delivery == job.DeliveryReviewRequest
			out = append(out, c)
		}
	}

	return out
}

// RunJobRestoreEnd proves that no job of a backup changes real resources after
// a restore without a new act of a person. The backup holds one job for each
// case, and each job has its own namespace. For each kind of restore, the case
// restores into a new installation and into the installation of the backup. In
// the second one a reconcile runs first, so the live data holds a pending
// operation for the jobs that were queued in the backup.
func RunJobRestoreEnd(t *testing.T, open func(t *testing.T) JobBackup) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		for _, same := range []bool{false, true} {
			t.Run(fmt.Sprintf("same installation %t", same), func(t *testing.T) {
				t.Parallel()

				restoreWithJobs(t, restoreRun{open: open, kind: kind, same: same})
			})
		}

		t.Run("a job of a runner that ended", func(t *testing.T) {
			t.Parallel()

			restoreJobOfEndedRunner(t, open(t), kind)
		})

		t.Run("a change that began after the backup", func(t *testing.T) {
			t.Parallel()

			restoreLiveChange(t, open(t), kind)
		})

		t.Run("a commit that began after the backup", func(t *testing.T) {
			t.Parallel()

			restoreLiveCommit(t, open(t), kind)
		})

		t.Run("a retry of the swap after a change", func(t *testing.T) {
			t.Parallel()

			restoreLiveRetry(t, open(t), kind)
		})

		t.Run("the late records of an earlier phase", func(t *testing.T) {
			t.Parallel()

			restoreLateRecords(t, open(t), kind)
		})
	})
}

// restoreRun is one case of RunJobRestoreEnd.
type restoreRun struct {
	open func(t *testing.T) JobBackup
	kind RestoreKind
	// same says that the restore goes into the installation of the backup.
	same bool
}

// restoreWithJobs runs one case of RunJobRestoreEnd.
func restoreWithJobs(t *testing.T, run restoreRun) {
	t.Helper()

	src := run.open(t)
	jobs := seedRestoredJobs(t, src)
	files, sum, descs := PortableFiles(t, src.Store)

	dst := src
	if run.same {
		reconcileJobs(t, src)
	} else {
		dst = run.open(t)
	}

	stage := func() {
		_, err := dst.Store.StagePortable(
			t.Context(),
			PortableOpener(files),
			backup.WantOf(sum),
			descs,
			StageAs(t, dst.Store),
		)
		if err != nil {
			t.Fatalf("stage the portable backup: %v", err)
		}
	}

	stage()
	applyWithJobs(t, dst, run.kind)
	checkJobsEndedByRestore(t, dst, jobs)
	locks := checkRestoreLocks(t, dst, jobs)

	// The reconcile dispatches what it finds queued.
	reconcileJobs(t, dst)
	checkNoClaimOfEndedJob(t, dst, jobs)

	// A later restore keeps each lock as it is: the same ID and the same first
	// restore, until a person ends it.
	stage()
	applyWithJobs(t, dst, run.kind)

	if again := checkRestoreLocks(t, dst, jobs); !maps.Equal(again, locks) {
		t.Errorf("locks after a later restore = %v, want %v", again, locks)
	}
}

// restoreLateRecords proves that the store alone refuses the last proxy records of a
// job that a restore ended, also for a phase that ended before the backup. The same
// claim can write before the restore.
func restoreLateRecords(t *testing.T, b JobBackup, kind RestoreKind) {
	t.Helper()

	records, ok := b.Jobs.(job.RecordStore)
	if !ok {
		t.Fatal("the store of the jobs keeps no records")
	}

	ctx := t.Context()
	fence, err := b.Domain.CreateNamespace(ctx, "acme")
	mustDo(t, "create the namespace", err)

	unit, err := b.Domain.CreateUnit(ctx, fence, "opentofu", "network")
	mustDo(t, "create the unit", err)

	apply := restoredJobCases()[0]
	seeded := apply.job(t, unit)
	log := backedUpProxyLogs()[0]
	log.EndedAt, log.Mark = time.Now().UTC().Truncate(time.Millisecond), nil
	seeded.Phases[0].Operation, seeded.Phases[0].ProxyLogs = "op-1", []job.ProxyLog{log}

	j, _, err := b.Jobs.Create(ctx, seeded, nil, fence, seedEntries(&apply, unit))
	mustDo(t, "create the apply", err)

	claim := job.PhaseClaim{
		Job: j.ID, Phase: 0, Fence: fence,
		Claim: durable.Claim{Operation: "op-1", Owner: log.Owner, Token: log.Token, ExpiresAt: time.Time{}},
	}
	caps := job.LogCaps{ChunksPerStep: 9, BytesPerStep: 99, ChunksPerPhase: 9, BytesPerPhase: 99}
	batch := job.ChunkReserve{
		Seq:    1,
		SHA256: strings.Repeat("cd", sha256.Size),
		Size:   1,
		Caps:   &caps,
		Newest: log.OpenedAt,
	}
	mark := job.ProxyLogMark{Batches: log.Log.Chunks, Missing: 0}

	mustDo(t, "write the end mark before the restore", records.MarkProxyLog(ctx, claim, log.Session, mark))

	files, sum, descs := PortableFiles(t, b.Store)
	_, err = b.Store.StagePortable(ctx, PortableOpener(files), backup.WantOf(sum), descs, StageAs(t, b.Store))
	mustDo(t, "stage the portable backup", err)
	ApplyStagedAs(t, b.Store, kind)

	ns, err := b.Namespaces.GetNamespace(ctx, "acme")
	mustDo(t, "read the namespace", err)

	claim.Fence = ns.Fence()

	// The store writes nothing for the same mark, so only the refusal gives an error.
	if err = records.MarkProxyLog(ctx, claim, log.Session, mark); !errors.Is(err, job.ErrClaimLost) {
		t.Errorf("end mark after the restore = %v, want %v", err, job.ErrClaimLost)
	}

	_, err = records.ReserveLogChunk(ctx, claim, job.ProxyLogStep, batch, nil)
	if !errors.Is(err, job.ErrClaimLost) {
		t.Errorf("batch after the restore = %v, want %v", err, job.ErrClaimLost)
	}
}

// restoreJobOfEndedRunner proves that one restore ends both a runner that was
// retired after the backup and the apply that the runner had. The operation of
// the apply has no holder after the restore, and no other runner gets it.
func restoreJobOfEndedRunner(t *testing.T, b JobBackup, kind RestoreKind) {
	t.Helper()

	store, ok := b.Store.(interface {
		RestoreStore
		RunnerSeeder
		DurableOperationsPort() durable.Store
	})
	if !ok {
		t.Fatal("the store has no runners or no durable operations")
	}

	ctx, c := t.Context(), newRunnerCase(t, store)
	fence, ops := c.ns.Fence(), store.DurableOperationsPort()
	ended := c.addRunner(t, c.addPool(t, "builds"), "a")

	unit, err := b.Domain.CreateUnit(ctx, fence, "opentofu", "network")
	mustDo(t, "create the unit", err)

	apply := restoredJobCases()[0]
	// The reconcile dispatches an apply only with a stored plan that is not old.
	seeded := apply.job(t, unit)
	seeded.Phases[0].Plan = &job.PlanRef{
		ID: "pln-1", ItemKey: "ik-1", StateVersion: "", Parts: nil,
		CreatedAt: time.Now().UTC().Truncate(time.Millisecond), ExpiresAt: time.Time{}, RedactedAt: time.Time{},
	}
	// The gates allowed the plan, else the reconcile does not dispatch the apply.
	seeded.Phases[seeded.Current].Decision = &job.PlanDecision{
		Record: gate.NewRecordID(), Result: gate.ResultAllow, Plan: seeded.Phases[0].Plan.Binding(),
		At: seeded.Phases[0].Plan.CreatedAt, Start: nil,
	}

	j, _, err := b.Jobs.Create(ctx, seeded, nil, fence, seedEntries(&apply, unit))
	mustDo(t, "create the apply", err)
	reconcileJobs(t, b)

	claim := func(owner string) (durable.Operation, error) {
		return ops.Claim(ctx, durable.ClaimRequest{
			Owner: owner, Kinds: []durable.Kind{job.RunnerKind(j.Spec.Pool)}, MaxVersions: nil, Lease: time.Hour,
			TakeCanceled: false,
		}.WithLabels(j.Spec.RequiredLabels()))
	}

	files, sum, descs := PortableFiles(t, b.Store)

	mustDo(t, "retire the runner", c.ports.Members.Retire(ctx, ended.ID, now(), fence, c.entries))

	// The store of the operations does not check the owner. So this claim shows
	// that the swap releases the claims of the runner without the help of the
	// retire before it.
	held, err := claim(ended.ID)
	mustDo(t, "claim the apply", err)

	_, err = b.Store.StagePortable(ctx, PortableOpener(files), backup.WantOf(sum), descs, StageAs(t, b.Store))
	mustDo(t, "stage the portable backup", err)

	checkBothCounts(t, store, kind)
	c.checkWork(t, ended.ID, runner.ErrRetired)

	if got, getErr := b.Jobs.Get(ctx, j.ID); getErr != nil || got.State != job.StateCanceled || got.Restored == nil {
		t.Errorf(
			"apply after the restore = %s, mark %v, %v; want canceled with the mark",
			got.State,
			got.Restored,
			getErr,
		)
	}

	op, err := ops.Get(ctx, held.ID)
	mustDo(t, "read the operation of the apply", err)

	if !op.CancelRequested || op.Claim.Owner != "" {
		t.Errorf("operation after the restore: cancel %t, holder %q; want a cancel and no holder",
			op.CancelRequested, op.Claim.Owner)
	}

	if _, err = claim("another"); !errors.Is(err, durable.ErrNoWork) {
		t.Errorf("claim of another runner = %v, want %v", err, durable.ErrNoWork)
	}
}

// checkBothCounts applies the staged backup of one ended runner and one apply.
// For a restore that keeps the access tables it checks that the result holds
// the counts of both.
func checkBothCounts(t *testing.T, s RestoreStore, kind RestoreKind) {
	t.Helper()

	if !kind.KeepAccess {
		ApplyStagedAs(t, s, kind)

		return
	}

	keeper, ok := s.(backup.AccessKeepingApplier)
	if !ok {
		t.Fatal("the store cannot keep the access tables in a restore")
	}

	kept, err := keeper.ApplyStagingKeepingAccess(t.Context())
	mustDo(t, "apply the staged backup and keep the access tables", err)

	want := noChanges()
	want.Jobs.Canceled, want.Runners.RetiredRunners = 1, 1

	if len(kept.HeldUnits) == 0 {
		kept.HeldUnits = nil
	}
	if !reflect.DeepEqual(kept, want) {
		t.Errorf("counts = %+v, want %+v", kept, want)
	}
}

// applyWithJobs applies the staged backup. For a restore that keeps the access
// tables it checks the counts of the jobs and of the locks too.
func applyWithJobs(t *testing.T, b JobBackup, kind RestoreKind) {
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
	if err != nil {
		t.Fatalf("apply the staged backup and keep the access tables: %v", err)
	}

	want := backup.JobChanges{Canceled: 0, Failed: 0, LockedWorkspaces: 0}

	cases := restoredJobCases()
	for i := range cases {
		c := &cases[i]

		switch {
		case !c.ended:
		case c.want == job.StateCanceled:
			want.Canceled++
		default:
			want.Failed++
		}

		if c.locked {
			want.LockedWorkspaces++
		}
	}

	if kept.Jobs != want {
		t.Errorf("counts = %+v, want %+v", kept.Jobs, want)
	}
}

// oldLock is the lock that each fourth workspace of the backup holds, as when
// the backup was made during the apply.
func oldLock() workspace.Lock {
	return workspace.Lock{
		LockedAt: time.UnixMilli(1_700_000_000_000).UTC(), ID: "lock-old", Holder: "alice", Reason: "apply",
		TokenID: "tok-1", JobID: "",
	}
}

// checkRestoreLocks checks the lock of each workspace and its inventory entry.
// A workspace whose change began holds the lock of the restore, and each other
// one is free. It returns the lock IDs by the name of the case.
func checkRestoreLocks(t *testing.T, b JobBackup, jobs []seededJob) map[string]string {
	t.Helper()

	store, ok := b.Store.(jobEndStore)
	if !ok {
		t.Fatal("the store has no workspaces")
	}

	out := map[string]string{}

	for i := range jobs {
		c := &jobs[i]

		w, err := store.GetWorkspaceByID(t.Context(), workspace.ID(c.unit))
		if err != nil {
			t.Fatalf("read the workspace of %s: %v", c.name, err)
		}

		if w.Lock.Locked() != c.locked || w.Lock.SetByRestore() != c.locked {
			t.Errorf("%s: lock %+v; want the lock of a restore: %t", c.name, w.Lock, c.locked)
		}

		entry, err := store.GetUnit(t.Context(), c.unit)
		if err != nil {
			t.Fatalf("read the inventory entry of %s: %v", c.name, err)
		}

		assertWorkspaceLock(t, entry.Lock, w.Lock)

		if !c.locked {
			continue
		}

		if !newLockOfJob(w.Lock, c.id) {
			t.Errorf("%s: lock %+v; want a new ID, no job, and a reason with the job %s", c.name, w.Lock, c.id)
		}

		out[c.name] = w.Lock.ID
	}

	return out
}

// newLockOfJob reports whether l has a new ID, stores no job and no token, and
// names the job id in its reason.
func newLockOfJob(l workspace.Lock, id job.ID) bool {
	return l.ID != "" && l.ID != oldLock().ID && l.JobID == "" && l.TokenID == "" &&
		strings.Contains(l.Reason, string(id))
}

// seededJob is one case with the ID and the namespace of its job.
type seededJob struct {
	restoredJobCase

	id job.ID
	ns namespace.Name
	// unit is the ID of the workspace.
	unit string
	// labels are the labels that a runner needs for the job.
	labels map[string]string
}

func seedRestoredJobs(t *testing.T, b JobBackup) []seededJob {
	t.Helper()

	ctx := t.Context()
	cases := restoredJobCases()
	out := make([]seededJob, 0, len(cases))

	for i := range cases {
		c := cases[i]
		ns := namespace.Name(fmt.Sprintf("case-%02d", i))

		fence, err := b.Domain.CreateNamespace(ctx, ns)
		if err != nil {
			t.Fatalf("create namespace: %v", err)
		}

		unit, err := b.Domain.CreateUnit(ctx, fence, "opentofu", "network")
		if err != nil {
			t.Fatalf("create unit: %v", err)
		}

		j, _, err := b.Jobs.Create(ctx, c.job(t, unit), nil, fence, seedEntries(&c, unit))
		if err != nil {
			t.Fatalf("create %s: %v", c.name, err)
		}

		if c.ended {
			seedApplyClaim(t, b, unit.UnitID(), j.ID, fence)
		}

		if err = b.Domain.SetJobStates(ctx, ns, c.state); err != nil {
			t.Fatalf("set the state of %s: %v", c.name, err)
		}

		// Every fourth workspace has a lock in the backup. Of the two cases whose
		// change began, one has it.
		if i%4 == 0 {
			lockSeeded(t, b, unit.UnitID(), fence)
		}

		out = append(
			out,
			seededJob{restoredJobCase: c, id: j.ID, ns: ns, unit: unit.UnitID(), labels: j.Spec.RequiredLabels()},
		)
	}

	return out
}

// restoreCanceler is the person who canceled the canceling jobs of the backup.
const restoreCanceler = "carol"

// seedEntries returns the audit entries of the job of c: its start, and its
// cancel for a job that is canceling in the backup.
func seedEntries(c *restoredJobCase, unit identity.Object) []audit.Entry {
	out := []audit.Entry{restoreEntry(unit)}

	if c.state == job.StateCanceling {
		cancel := restoreEntry(unit)
		cancel.Action, cancel.Subject = string(job.ActionJobCancel), restoreCanceler
		out = append(out, cancel)
	}

	return out
}

// checkCancelerStays checks that the log of the namespace still names the
// person who canceled the job of c before the backup.
func checkCancelerStays(t *testing.T, store jobEndStore, c *seededJob) {
	t.Helper()

	listing, err := store.List(t.Context(), c.ns, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the entries of %s: %v", c.name, err)
	}

	for i := range listing.Entries {
		if e := &listing.Entries[i]; e.Action == string(job.ActionJobCancel) && e.Subject == restoreCanceler {
			return
		}
	}

	t.Errorf("%s: no entry of the cancel by %s; want it kept", c.name, restoreCanceler)
}

// seedApplyClaim stores an accepted apply claim of the job id on the workspace
// ws, as the runner of the job makes it before the apply.
func seedApplyClaim(t *testing.T, b JobBackup, ws string, id job.ID, fence namespace.Fence) {
	t.Helper()

	store, ok := b.Store.(jobEndStore)
	if !ok {
		t.Fatal("the store keeps no apply claims")
	}

	err := store.WithClaims(t.Context(), workspace.ID(ws), fence, func(tx workspace.ClaimTx) error {
		return tx.Insert(t.Context(), workspace.Claim{
			NoState:          false,
			LastClientSerial: nil,
			ID:               ident.NewID(workspace.ClaimIDPrefix), WorkspaceID: workspace.ID(ws), Base: "sv-1",
			Addresses: []string{"aws_instance.a"}, Principal: "al", JobID: string(id), Trigger: "",
			StrictCase: workspace.StrictDataSourceUnproven, RefusalCase: workspace.StrictNone, PlanID: "",
			State: workspace.ClaimAccepted, BlockerID: "", OverlapAddress: "",
			StartedAt: time.Now().UTC().Truncate(time.Millisecond), EndedAt: time.Time{}, LeaseEndsAt: time.Time{},
			RenewedAt: time.Time{},
		}, workspacetest.AcceptEntry(fence))
	})
	if err != nil {
		t.Fatalf("store the apply claim of %s: %v", id, err)
	}
}

// lockSeeded gives the workspace id the lock of a run in the backup.
func lockSeeded(t *testing.T, b JobBackup, id string, fence namespace.Fence) {
	t.Helper()

	store, ok := b.Store.(jobEndStore)
	if !ok {
		t.Fatal("the store has no workspaces")
	}

	w, err := store.GetWorkspaceByID(t.Context(), workspace.ID(id))
	if err != nil {
		t.Fatalf("read the workspace: %v", err)
	}

	next := w
	next.Lock, next.Revision = oldLock(), w.Revision+1

	if err = store.SaveWorkspace(t.Context(), next, fence); err != nil {
		t.Fatalf("lock the workspace: %v", err)
	}
}

// job returns the job of c for unit, at the phase after its plan.
func (c *restoredJobCase) job(t *testing.T, unit identity.Object) job.Job {
	t.Helper()

	j := restoreJob(unit, nil)
	j.Spec.Operation, j.Spec.Purpose, j.Spec.Executor = c.operation, c.purpose, c.executor

	kinds, err := job.DefaultPhases(c.executor, c.operation)
	if err != nil {
		t.Fatalf("phases of %s: %v", c.name, err)
	}

	if c.purpose == job.PurposeDriftCheck {
		kinds = []job.PhaseKind{job.PhasePlan}
	}

	template := j.Phases[0]
	j.Phases = make([]job.Phase, len(kinds))

	for i, k := range kinds {
		j.Phases[i] = template
		j.Phases[i].Kind = k
	}

	j.Current = len(kinds) - 1

	if c.executor == job.ExecutorWriteBack {
		j.Spec.Steps, j.Spec.Delivery = nil, c.delivery
	}

	if c.claimed {
		j.Phases[j.Current].Claims, j.Phases[j.Current].Executor = 1, "server"
		j.Phases[j.Current].StartedAt = time.Now().UTC().Truncate(time.Millisecond)
		j.Intent = &job.DeliveryIntent{Branch: "opendustpan/network", Changes: "abc123"}
	}

	if c.began {
		if len(j.Spec.Steps) == 0 {
			t.Fatalf("%s: the job has no step that can begin", c.name)
		}

		at := time.Now().UTC().Truncate(time.Millisecond)
		j.Phases[j.Current].StartedAt = at
		j.Phases[j.Current].Steps = []job.StepRecord{{
			Name: j.Spec.Steps[0].Name, Token: 1, ExitCode: 0, StartedAt: at, FinishedAt: time.Time{},
			Log: nil, Earlier: nil, CleanupMode: "", RunAs: nil,
		}}
	}

	if c.proxied() {
		j.Phases[j.Current].ProxyLogs = openProxyLogs()
	}

	if c.gates != noGates {
		decideByWarn(&j, c.gates)
	}

	return j
}

// decideByWarn stores a plan and a warn of the gates for it in the queued job j.
// After warnedAndStarted a person started the apply. After warned the job waits.
func decideByWarn(j *job.Job, answer gateAnswer) {
	at := time.Now().UTC().Truncate(time.Millisecond)
	plan := &job.PlanRef{
		ID: "pln-1", ItemKey: "ik-1", StateVersion: "", Parts: nil,
		CreatedAt: at, ExpiresAt: time.Time{}, RedactedAt: time.Time{},
	}
	d := &job.PlanDecision{
		Record: gate.NewRecordID(), Result: gate.ResultWarn, Plan: plan.Binding(), At: at, Start: nil,
	}
	j.Phases[0].Plan, j.Phases[j.Current].Decision = plan, d

	if answer == warnedAndStarted {
		d.Start = &job.PlanStart{Decision: d.Record, Subject: "alice", PrincipalID: "prn-alice", At: at}

		return
	}

	j.Wait, j.WaitsFor = job.WaitPlanGates, string(job.PlanHolderStarter)
}

// proxied reports whether a runner had the job of c in the backup, so its phase
// has open proxy logs.
func (c *restoredJobCase) proxied() bool {
	return c.executor == job.ExecutorRunner && (c.state == job.StateRunning || c.state == job.StateCanceling)
}

// openProxyLogs returns two proxy logs of a phase that runs: one with a log
// version, and one with no record.
func openProxyLogs() []job.ProxyLog {
	logs := backedUpProxyLogs()
	for i := range logs {
		logs[i].EndedAt = time.Time{}

		if logs[i].Log != nil {
			logs[i].Log.ClosedAt = time.Time{}
		}
	}

	return logs
}

// checkProxyLogs checks that the restore ended each proxy log of the job of c at
// the time of its end, and wrote one entry for the phase.
func checkProxyLogs(t *testing.T, store jobEndStore, c *seededJob, got *job.Job) {
	t.Helper()

	want := 0
	if c.proxied() {
		want = 1
	}

	logs := got.Phases[got.Current].ProxyLogs
	if (len(logs) != 0) != c.proxied() {
		t.Errorf("%s: %d proxy logs, want some: %t", c.name, len(logs), c.proxied())
	}

	for i := range logs {
		l := &logs[i]
		if !l.EndedAt.Equal(got.StateChangedAt) || l.Log != nil && !l.Log.ClosedAt.Equal(got.StateChangedAt) {
			t.Errorf("%s: proxy log %+v, version %+v; want both ended at %s", c.name, l, l.Log, got.StateChangedAt)
		}

		// A log whose phase a claim ended takes late records. This one takes none.
		if l.EndedPhase {
			t.Errorf("%s: proxy log %+v takes late records after the restore, want none", c.name, l)
		}
	}

	listing, err := store.List(t.Context(), c.ns, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the entries of %s: %v", c.name, err)
	}

	entries := 0

	for i := range listing.Entries {
		if listing.Entries[i].Reason == "proxy-phase-ended" {
			entries++
		}
	}

	if entries != want {
		t.Errorf("%s: %d entries of the end of the proxy logs, want %d", c.name, entries, want)
	}
}

// checkJobsEndedByRestore checks the state, the reason, the mark and the audit entry
// of each job of the restored store b.
func checkJobsEndedByRestore(t *testing.T, b JobBackup, jobs []seededJob) {
	t.Helper()

	store, ok := b.Store.(jobEndStore)
	if !ok {
		t.Fatal("the store has no audit entries or no durable operations")
	}

	for i := range jobs {
		c := &jobs[i]

		checkEndEntry(t, store, c)

		// The claim that the job had before the restore lets no apply start.
		if claims, err := store.ListClaims(t.Context(), workspace.ID(c.unit)); err != nil || len(claims) != 0 {
			t.Errorf("%s: claims %+v, %v; want none", c.name, claims, err)
		}

		got, err := b.Jobs.Get(t.Context(), c.id)
		if err != nil {
			t.Fatalf("read %s: %v", c.name, err)
		}

		if got.State != c.want || !strings.Contains(got.Reason, c.reason) {
			t.Errorf("%s: %s, reason %q; want %s, reason %q", c.name, got.State, got.Reason, c.want, c.reason)
		}

		if c.ended && (got.Wait != job.WaitNone || got.WaitsFor != "") {
			t.Errorf("%s: waits for %q %q after the restore, want no wait", c.name, got.Wait, got.WaitsFor)
		}

		checkRestoreMark(t, c, got.Restored)
		checkCleanup(t, store, c, got.StateChangedAt)
		checkProxyLogs(t, store, c, &got)
	}
}

// checkCleanup checks that the store holds an open operation for the cleanup of
// c, with the time of the end in its key, when the restore must start one. The
// cancel of the operations of the job must not end it.
func checkCleanup(t *testing.T, store jobEndStore, c *seededJob, ended time.Time) {
	t.Helper()

	ops, err := store.DurableOperationsPort().List(
		t.Context(), durable.Filter{Kind: job.KindAbandon, States: []durable.State{durable.StatePending}, Limit: 200},
	)
	if err != nil {
		t.Fatalf("list the cleanups: %v", err)
	}

	var found bool

	for i := range ops {
		id, ok := job.AbandonedJob(ops[i].Key)
		if !ok || id != c.id {
			continue
		}

		if ops[i].Key == job.AbandonKey(c.id, ended) && !ops[i].CancelRequested {
			found = true
		}
	}

	if found != c.cleaned {
		t.Errorf("%s: open cleanup %t, want %t", c.name, found, c.cleaned)
	}
}

// checkEndEntry checks that the last audit entry of the namespace of c is the
// entry of the end of its job, or is no such entry when the restore keeps the
// job.
func checkEndEntry(t *testing.T, store jobEndStore, c *seededJob) {
	t.Helper()

	last, _, err := store.LastEntry(t.Context(), c.ns)
	if err != nil {
		t.Fatalf("read the last entry of %s: %v", c.name, err)
	}

	logged := last.Action == restoreEndAction && last.JobID == string(c.id)
	if logged != c.ended || c.ended && !strings.Contains(last.Reason, c.reason) {
		t.Errorf("%s: last entry = %s, job %q, reason %q; want the entry of its end: %t",
			c.name, last.Action, last.JobID, last.Reason, c.ended)
	}

	if c.state == job.StateCanceling {
		checkCancelerStays(t, store, c)
	}
}

// checkRestoreMark checks the mark of the restore on the job of c. A job that
// ended before the backup has none.
func checkRestoreMark(t *testing.T, c *seededJob, mark *job.RestoreMark) {
	t.Helper()

	if c.state.Terminal() {
		if mark != nil {
			t.Errorf("%s: mark %+v; want none on a job that ended before the backup", c.name, mark)
		}

		return
	}

	if mark == nil || mark.State != c.state || mark.At.IsZero() {
		t.Errorf("%s: mark %+v; want the state %s and a time", c.name, mark, c.state)
	}
}

// reconcileJobs runs one reconcile that allows each dispatch.
func reconcileJobs(t *testing.T, b JobBackup) {
	t.Helper()

	r, err := job.NewReconciler(job.ReconcilerConfig{
		Recheck: func(context.Context, *job.Job) (job.Decision, error) {
			return job.Decision{Allow: true, Reason: "", PolicyVersion: "", Gates: nil}, nil
		},
		Store: b.Jobs, Principal: reconcilePrincipal(t), Authorizer: allowEveryAction{},
		Namespaces: b.Namespaces, QueueTimeout: 0, DispatchTimeout: 0, StateTimeout: 0,
		MaxPlanAge: 0, Approvers: gate.ApproverPolicy{Production: false, IsDev: nil}, FreshGuard: freshstep.Guard{},
		Batch: 0, Now: nil, Log: nil, Reviews: nil, DecidePlan: nil,
	})
	if err != nil {
		t.Fatalf("new reconciler: %v", err)
	}

	if _, err = r.Reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
}

// checkNoClaimOfEndedJob claims each operation that a runner can claim, and
// fails the test when one belongs to a job that the restore ended. It also
// fails when no kept job gives an operation, because the check then proves
// nothing.
func checkNoClaimOfEndedJob(t *testing.T, b JobBackup, jobs []seededJob) {
	t.Helper()

	store, ok := b.Store.(jobEndStore)
	if !ok {
		t.Fatal("the store has no durable operations")
	}

	var kept int

	kinds := []durable.Kind{job.RunnerKind("rpl-default"), job.KindWriteBack}

	for {
		op, err := store.DurableOperationsPort().Claim(t.Context(), durable.ClaimRequest{
			Owner: "runner", Kinds: kinds, MaxVersions: nil, Lease: time.Minute, TakeCanceled: false,
		}.WithLabels(jobs[0].labels))
		if errors.Is(err, durable.ErrNoWork) {
			break
		}

		if err != nil {
			t.Fatalf("claim: %v", err)
		}

		if keptJobOf(t, op.Key, jobs) {
			kept++
		}
	}

	if kept == 0 {
		t.Error("no kept job gives an operation; want the queued plan and the queued refresh")
	}
}

// keptJobOf reports whether the operation key belongs to a job that the restore
// keeps. It fails the test for a job that the restore ended.
func keptJobOf(t *testing.T, key string, jobs []seededJob) bool {
	t.Helper()

	for i := range jobs {
		if !strings.HasPrefix(key, string(jobs[i].id)+"/") {
			continue
		}

		if jobs[i].ended {
			t.Errorf("a runner claims the operation %s of %s; want no claim after the restore", key, jobs[i].name)
		}

		return !jobs[i].ended
	}

	return false
}
