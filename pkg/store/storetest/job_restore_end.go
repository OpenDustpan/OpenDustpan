package storetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// restoreEndAction is the action of the audit entry of each job that a restore
// ends.
const restoreEndAction = "restore:end-job"

// jobEndStore is the part of a store that the case of the restored jobs reads.
type jobEndStore interface {
	audit.EntryReader
	DurableOperationsPort() durable.Store
}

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
}

const (
	reasonStartAgain = "a restore ended this job: start a new job to make a new plan"
	reasonNotKnown   = "the result is not known"
)

// restoredJobCases returns a job of each open state, for each kind of job that
// a restore must end and for each kind that it keeps.
func restoredJobCases() []restoredJobCase {
	apply := func(name string, state job.State, began bool, want job.State, reason string) restoredJobCase {
		return restoredJobCase{
			name: name, operation: job.OperationApply, purpose: "", executor: job.ExecutorRunner,
			state: state, began: began, want: want, ended: true, reason: reason,
		}
	}

	cases := []restoredJobCase{
		apply("a queued apply", job.StateQueued, false, job.StateCanceled, reasonStartAgain),
		apply("an apply that waits for approval", job.StateAwaitingApproval, false, job.StateCanceled, reasonStartAgain),
		apply("a dispatched apply", job.StateDispatched, false, job.StateCanceled, reasonStartAgain),
		apply("a running apply before its change", job.StateRunning, false, job.StateFailed, reasonStartAgain),
		apply("a running apply after the start of its change", job.StateRunning, true, job.StateFailed, reasonNotKnown),
		apply("a canceled apply before its change", job.StateCanceling, false, job.StateCanceled, reasonStartAgain),
		apply("a canceled apply after the start of its change", job.StateCanceling, true, job.StateFailed, reasonNotKnown),
	}

	destroy := cases[0]
	destroy.name, destroy.operation = "a queued destroy", job.OperationDestroy

	writeBack := cases[0]
	writeBack.name, writeBack.executor = "a queued write-back", job.ExecutorWriteBack

	cases = append(cases, destroy, writeBack)

	keep := func(name string, op job.Operation, purpose job.Purpose, state job.State) restoredJobCase {
		return restoredJobCase{
			name: name, operation: op, purpose: purpose, executor: job.ExecutorRunner, state: state,
			began: false, want: state, ended: false, reason: "",
		}
	}

	waiting := keep("a write-back that waits for its state", job.OperationApply, "", job.StateAwaitingState)
	waiting.executor = job.ExecutorWriteBack

	return append(cases,
		keep("a queued plan", job.OperationPlan, "", job.StateQueued),
		keep("a queued refresh", job.OperationRefresh, "", job.StateQueued),
		keep("a queued drift check", job.OperationRefresh, job.PurposeDriftCheck, job.StateQueued),
		keep("an apply that ended", job.OperationApply, "", job.StateSucceeded),
		waiting,
	)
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

				src := open(t)
				jobs := seedRestoredJobs(t, src)
				files, sum, descs := PortableFiles(t, src.Store)

				dst := src
				if same {
					reconcileJobs(t, src)
				} else {
					dst = open(t)
				}

				_, err := dst.Store.StagePortable(
					t.Context(), PortableOpener(files), sum, descs, StageAs(t, dst.Store),
				)
				if err != nil {
					t.Fatalf("stage the portable backup: %v", err)
				}

				ApplyStagedAs(t, dst.Store, kind)
				checkRestoredJobs(t, dst, jobs)

				// The reconcile dispatches what it finds queued.
				reconcileJobs(t, dst)
				checkNoClaimOfEndedJob(t, dst, jobs)
			})
		}
	})
}

// seededJob is one case with the ID and the namespace of its job.
type seededJob struct {
	restoredJobCase

	id job.ID
	ns namespace.Name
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

		j, _, err := b.Jobs.Create(ctx, c.job(t, unit), nil, fence, []audit.Entry{restoreEntry(unit)})
		if err != nil {
			t.Fatalf("create %s: %v", c.name, err)
		}

		if err = b.Domain.SetJobStates(ctx, ns, c.state); err != nil {
			t.Fatalf("set the state of %s: %v", c.name, err)
		}

		out = append(out, seededJob{restoredJobCase: c, id: j.ID, ns: ns, labels: j.Spec.RequiredLabels()})
	}

	return out
}

// job returns the job of c for unit, at the phase after its plan.
func (c *restoredJobCase) job(t *testing.T, unit identity.Object) job.Job {
	t.Helper()

	j := restoreJob(unit)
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
		j.Spec.Steps, j.Spec.Delivery = nil, job.DeliveryDirectPush
	}

	if c.began {
		at := time.Now().UTC().Truncate(time.Millisecond)
		j.Phases[j.Current].StartedAt = at
		j.Phases[j.Current].Steps = []job.StepRecord{{
			Name: j.Spec.Steps[0].Name, Token: 1, ExitCode: 0, StartedAt: at, FinishedAt: time.Time{},
			Log: nil, Earlier: nil, CleanupMode: "", RunAs: nil,
		}}
	}

	return j
}

// checkRestoredJobs checks the state, the reason, the mark and the audit entry
// of each job of the restored store b.
func checkRestoredJobs(t *testing.T, b JobBackup, jobs []seededJob) {
	t.Helper()

	store, ok := b.Store.(jobEndStore)
	if !ok {
		t.Fatal("the store has no audit entries or no durable operations")
	}

	for i := range jobs {
		c := &jobs[i]

		last, _, err := store.LastEntry(t.Context(), c.ns)
		if err != nil {
			t.Fatalf("read the last entry of %s: %v", c.name, err)
		}

		logged := last.Action == restoreEndAction && last.JobID == string(c.id)
		if logged != c.ended || c.ended && !strings.Contains(last.Reason, c.reason) {
			t.Errorf("%s: last entry = %s, job %q, reason %q; want the entry of its end: %t",
				c.name, last.Action, last.JobID, last.Reason, c.ended)
		}

		got, err := b.Jobs.Get(t.Context(), c.id)
		if err != nil {
			t.Fatalf("read %s: %v", c.name, err)
		}

		if got.State != c.want || !strings.Contains(got.Reason, c.reason) {
			t.Errorf("%s: %s, reason %q; want %s, reason %q", c.name, got.State, got.Reason, c.want, c.reason)
		}

		switch {
		case c.state.Terminal():
			if got.Restored != nil {
				t.Errorf("%s: mark %+v; want none on a job that ended before the backup", c.name, got.Restored)
			}
		case got.Restored == nil || got.Restored.State != c.state || got.Restored.At.IsZero():
			t.Errorf("%s: mark %+v; want the state %s and a time", c.name, got.Restored, c.state)
		}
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
		Batch: 0, Now: nil, Log: nil,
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

		for i := range jobs {
			if !strings.HasPrefix(op.Key, string(jobs[i].id)+"/") {
				continue
			}

			if jobs[i].ended {
				t.Errorf("a runner claims the operation %s of %s; want no claim after the restore", op.Key, jobs[i].name)
			} else {
				kept++
			}
		}
	}

	if kept == 0 {
		t.Error("no kept job gives an operation; want the queued plan and the queued refresh")
	}
}
