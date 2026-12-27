package job_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// deletedLimits is the DeletedLimits of the tests. It forbids one action,
// or answers err, on the unit unitID.
type deletedLimits struct {
	unitID    string
	forbidden identity.Action
	err       error
}

func (l deletedLimits) check(
	_ context.Context, p identity.Principal, action identity.Action, ns namespace.Name, unitID string,
) error {
	if p.Subject == "" || ns != "acme" || unitID != l.unitID {
		return fmt.Errorf("%w: a check of %s in %s for %q", errWrongCheck, unitID, ns, p.Subject)
	}

	if l.err != nil {
		return l.err
	}

	if action == l.forbidden {
		return fmt.Errorf("%w: a limit forbids %s", identity.ErrDenied, action)
	}

	return nil
}

var (
	errWrongCheck = errors.New("the service asks for another unit")
	errLimitRead  = errors.New("the limits cannot be read")
)

// goneUnit makes UnitByID answer that no live unit has the ID.
func goneUnit(cfg *job.ServiceConfig, r *rig) {
	cfg.Units = svcUnits{
		unit:  r.unit,
		err:   fmt.Errorf("%w: %w", job.ErrNotFound, job.ErrUnitGone),
		other: nil,
		byID:  nil,
	}
}

// allowOnNamespace lets every subject of the rig do action on the namespace.
func allowOnNamespace(r *rig, actions ...identity.Action) {
	for _, action := range actions {
		r.authz.allow[string(action)+" "+identity.NamespaceObject(r.unit.Namespace()).String()] = true
	}
}

// deletedRig is a rig whose damaged row names a deleted unit. The caller holds
// job:read and job:cancel on that unit under its old name, which must never
// count, and the given actions on the namespace.
func deletedRig(t *testing.T, onNamespace ...identity.Action) *rig {
	t.Helper()

	return newRig(t, func(cfg *job.ServiceConfig, r *rig) {
		for _, action := range []identity.Action{job.ActionJobRead, job.ActionJobCancel} {
			r.authz.allow[string(action)+" "+r.unit.String()] = true
		}

		allowOnNamespace(r, onNamespace...)
		goneUnit(cfg, r)

		cfg.DeletedLimits = deletedLimits{unitID: r.unit.UnitID(), forbidden: "", err: nil}.check

		r.store.damaged = map[job.ID]damagedRow{damagedID: {
			row: job.DamagedRow{
				ID:      damagedID,
				UnitID:  r.unit.UnitID(),
				Reason:  "the body is not JSON",
				State:   job.StateRunning,
				Version: 7,
			},
			ns: r.unit.Namespace(),
		}}
	})
}

// TestServiceCancelsADamagedJobOfADeletedUnit proves that a grant on the whole
// namespace cancels the job, and that the audit entry names the namespace, the
// ID of the deleted unit, the job and the person.
func TestServiceCancelsADamagedJobOfADeletedUnit(t *testing.T) {
	t.Parallel()

	r := deletedRig(t, job.ActionJobRead, job.ActionJobCancel)

	got, err := r.svc.Cancel(t.Context(), actorOf("carol"), damagedID, "the row is damaged")
	if err != nil {
		t.Fatalf("Cancel = %v, want nil", err)
	}

	if got.ID != damagedID || got.State != job.StateCanceled || got.Spec.Unit.IsUnit() ||
		got.Spec.Unit.Namespace() != r.unit.Namespace() {
		t.Errorf("Cancel = %s in state %s on %s, want the job canceled on the namespace", got.ID, got.State,
			got.Spec.Unit)
	}

	checkDeletedUnitEntry(t, r)
}

// checkDeletedUnitEntry checks the one audit entry of the cancel.
func checkDeletedUnitEntry(t *testing.T, r *rig) {
	t.Helper()

	if len(r.store.damagedCancels) != 1 || len(r.store.damagedCancels[0].entries) != 1 {
		t.Fatalf("CancelDamaged calls = %+v, want one with one entry", r.store.damagedCancels)
	}

	e := r.store.damagedCancels[0].entries[0]
	if e.Subject != "carol" || e.Object != identity.NamespaceObject(r.unit.Namespace()).String() || e.ObjectID != "" {
		t.Errorf("entry = %+v, want carol on the namespace", e)
	}

	if !slices.ContainsFunc(e.Changes, func(c audit.Change) bool {
		return c.Key == "deletedUnit" && c.New == r.unit.UnitID()
	}) {
		t.Errorf("changes = %+v, want the ID of the deleted unit", e.Changes)
	}
}

// TestServiceCancelOfADeletedUnitNeedsTheNamespace is the hostile table of the
// service layer: each caller holds both actions on the deleted unit.
func TestServiceCancelOfADeletedUnitNeedsTheNamespace(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		holds []identity.Action
		mod   func(*rig)
		check func(*testing.T, error)
	}{
		{"nothing on the namespace", nil, nil, isErr(job.ErrNotFound)},
		{"job:cancel only on the namespace", []identity.Action{job.ActionJobCancel}, nil, isErr(job.ErrNotFound)},
		{"job:read only on the namespace", []identity.Action{job.ActionJobRead}, nil, isDenied},
		{
			"the row is of another namespace",
			[]identity.Action{job.ActionJobRead, job.ActionJobCancel},
			func(r *rig) {
				d := r.store.damaged[damagedID]
				d.ns = "other"
				r.store.damaged[damagedID] = d
			},
			isErr(job.ErrNotFound),
		},
		{
			"the row names no unit",
			[]identity.Action{job.ActionJobRead, job.ActionJobCancel},
			func(r *rig) {
				d := r.store.damaged[damagedID]
				d.row.UnitID = ""
				r.store.damaged[damagedID] = d
			},
			isErr(job.ErrNotFound),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := deletedRig(t, tc.holds...)
			if tc.mod != nil {
				tc.mod(r)
			}

			_, err := r.svc.Cancel(t.Context(), actorOf("carol"), damagedID, "the row is damaged")
			tc.check(t, err)

			if n := len(r.store.damagedCancels); n != 0 {
				t.Errorf("CancelDamaged was called %d times after a refusal, want 0", n)
			}
		})
	}
}

// TestServiceCancelOfADeletedUnitChecksItsLimits proves that a grant on the
// whole namespace does not pass an access limit of the deleted unit.
//
// Guard under test: the call of DeletedLimits in authorizeDamaged.
func TestServiceCancelOfADeletedUnitChecksItsLimits(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		limit *deletedLimits
		check func(*testing.T, error)
	}{
		{
			"a limit forbids job:cancel", &deletedLimits{unitID: "unt-web", forbidden: job.ActionJobCancel, err: nil},
			isDenied,
		},
		{
			"a limit forbids job:read", &deletedLimits{unitID: "unt-web", forbidden: job.ActionJobRead, err: nil},
			isErr(job.ErrNotFound),
		},
		{
			"the limits cannot be read", &deletedLimits{unitID: "unt-web", forbidden: "", err: errLimitRead},
			isErr(errLimitRead),
		},
		{
			"the unit is purged and a limit exists",
			&deletedLimits{unitID: "unt-web", forbidden: "", err: job.ErrLimitsUnknown}, isDenied,
		},
		{
			"the unit is live again", &deletedLimits{unitID: "unt-web", forbidden: "", err: job.ErrConflict},
			isErr(job.ErrConflict),
		},
		{"the server has no check of the limits", nil, isErr(job.ErrNotFound)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, func(cfg *job.ServiceConfig, r *rig) {
				allowOnNamespace(r, job.ActionJobRead, job.ActionJobCancel)
				goneUnit(cfg, r)

				if tc.limit != nil {
					cfg.DeletedLimits = tc.limit.check
				}

				r.store.damaged = map[job.ID]damagedRow{damagedID: {
					row: job.DamagedRow{
						ID:      damagedID,
						UnitID:  r.unit.UnitID(),
						Reason:  "the body is not JSON",
						State:   job.StateRunning,
						Version: 7,
					},
					ns: r.unit.Namespace(),
				}}
			})

			_, err := r.svc.Cancel(t.Context(), actorOf("carol"), damagedID, "the row is damaged")
			tc.check(t, err)

			if n := len(r.store.damagedCancels); n != 0 {
				t.Errorf("CancelDamaged was called %d times after a refusal, want 0", n)
			}
		})
	}
}

// TestServiceCancelKeepsAConflictOfTheLimits proves that a restore between the two
// checks of the limits is a conflict and not a refusal: the caller can try again.
//
// Guard under test: the case of ErrConflict before the denial of job:cancel.
func TestServiceCancelKeepsAConflictOfTheLimits(t *testing.T) {
	t.Parallel()

	r := deletedRig(t, job.ActionJobRead, job.ActionJobCancel)
	conflict := func(cfg *job.ServiceConfig, r *rig) {
		goneUnit(cfg, r)

		cfg.DeletedLimits = func(
			_ context.Context, _ identity.Principal, action identity.Action, _ namespace.Name, _ string,
		) error {
			if action == job.ActionJobCancel {
				return job.ErrConflict
			}

			return nil
		}
	}
	rows := r.store.damaged

	r = newRig(t, conflict)
	allowOnNamespace(r, job.ActionJobRead, job.ActionJobCancel)
	r.store.damaged = rows

	_, err := r.svc.Cancel(t.Context(), actorOf("carol"), damagedID, "the row is damaged")
	if !errors.Is(err, job.ErrConflict) || errors.Is(err, identity.ErrDenied) || len(r.store.damagedCancels) != 0 {
		t.Fatalf("Cancel = %v with %d writes, want job.ErrConflict and no write", err, len(r.store.damagedCancels))
	}
}
