package dustpan

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// queuedApply makes a job of the live workspace "network" that waits in the
// queue at its apply phase.
func queuedApply(t *testing.T, env *artifactEnv) job.Job {
	t.Helper()

	return queuedApplyWith(t, env, func(*job.Job) {})
}

// queuedApplyWith is queuedApply with a job that change edits before the store
// gets it.
func queuedApplyWith(t *testing.T, env *artifactEnv, change func(*job.Job)) job.Job {
	t.Helper()

	env.cfg.authorizer = allowAllAuthorizer{}
	env.cfg.durableStore = env.store.DurableOperations()

	unit := seedUnit(t, env.store, env.ns, "opentofu", "network")

	live, err := (jobUnits{facts: newInventoryFacts(env.cfg)}).Unit(t.Context(), unit)
	if err != nil {
		t.Fatalf("read the unit: %v", err)
	}

	var (
		logRef job.LogRef
		phase  job.Phase
	)

	phase.Kind = job.PhaseApply

	j := artifactRouteJobValue(t, env.ns.Name, logRef)
	j.Spec.Operation, j.Spec.Unit, j.Current = job.OperationApply, live, 1
	j.Phases = append(j.Phases, phase)
	j.StartedWith = identity.CredentialAccessToken
	change(&j)

	created, _, err := env.cfg.jobStore.Create(t.Context(), j, nil, env.ns.Fence(), nil)
	if err != nil {
		t.Fatalf("create the job: %v", err)
	}

	env.cfg.now = func() time.Time { return created.CreatedAt }

	return created
}

// TestReconcileEndsAnApplyOfADeletedUnit proves that a job that waits at its
// apply phase ends when its workspace is deleted. The approval defaults are read
// before the dispatch, so the dispatch does not see this job.
//
// Removal test: return ErrNotFound for a missing unit in queuedMembership, or
// remove the case of ErrUnitGone in recheck.
func TestReconcileEndsAnApplyOfADeletedUnit(t *testing.T) {
	t.Parallel()

	env := artifactWiring(t)
	j := queuedApply(t, &env)

	name, err := workspace.ParseName("network")
	if err != nil {
		t.Fatalf("parse the name: %v", err)
	}

	entry := nsChange(env.ns.CreatedAt, env.ns.Name, "delete")

	err = workspacetest.ForceDelete(
		t.Context(),
		env.store,
		workspace.Ref{Namespace: env.ns.Name, Name: name},
		env.ns.Fence(),
		inventory.Deletion{Entry: entry, PurgeAfter: env.ns.CreatedAt.Add(time.Hour)},
	)
	if err != nil {
		t.Fatalf("delete the workspace: %v", err)
	}

	r, err := newJobReconciler(env.svc, env.cfg)
	if err != nil || r == nil {
		t.Fatalf("newJobReconciler = %v, %v, want a reconciler", r, err)
	}

	res, err := r.Reconcile(t.Context())
	if err != nil || res.Ended != 1 || res.Waiting != 0 {
		t.Fatalf("Reconcile = %+v, %v, want one job that ended", res, err)
	}

	got, err := env.cfg.jobStore.Get(t.Context(), j.ID)
	if err != nil || got.State != job.StateFailed || got.Reason != job.ReasonUnitGone {
		t.Fatalf("job = %s, %q, %v, want failed with the reason of a deleted unit", got.State, got.Reason, err)
	}
}

// errorInventory gives its error for each unit.
type errorInventory struct {
	inventory.Reader

	err error
}

func (f errorInventory) GetUnit(context.Context, string) (inventory.Entry, error) {
	return inventory.Entry{}, f.err
}

// TestQueuedMembershipEndsNoLiveUnit proves that only a missing unit counts as
// gone. A failed read must not end a job, and a renamed unit is a live unit.
//
// Removal test: return ErrUnitGone for each refusal of Collection.
func TestQueuedMembershipEndsNoLiveUnit(t *testing.T) {
	t.Parallel()

	unit := jobTestUnit(t, "acme", "web").WithUnitID("unt-abc")

	var renamed wrongEntryInventory

	renamed.entry = inventoryEntry("renamed", "unt-abc")

	for name, tt := range map[string]struct {
		reader inventory.Reader
		unit   identity.Object
		gone   bool
	}{
		"missing":       {errorInventory{Reader: nil, err: inventory.ErrUnitNotFound}, unit, true},
		"failed read":   {errorInventory{Reader: nil, err: errJobStoreDown}, unit, false},
		"renamed":       {renamed, unit, false},
		"no ID in unit": {errorInventory{Reader: nil, err: inventory.ErrUnitNotFound}, jobTestUnit(t, "acme", "web"), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := queuedMembership{reader: tt.reader}.Collection(t.Context(), tt.unit)
			if err == nil || errors.Is(err, job.ErrUnitGone) != tt.gone {
				t.Fatalf("Collection = %v, want ErrUnitGone = %v", err, tt.gone)
			}

			if errors.Is(err, gate.ErrNotFound) != (name == "renamed") {
				t.Fatalf("Collection = %v, want only the renamed unit read as a unit with no collection", err)
			}
		})
	}
}
