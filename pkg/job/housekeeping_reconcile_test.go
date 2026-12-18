package job_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// requireDeniedReconcile checks that a run of the reconcile changed no job and
// wrote one denial entry of job:reconcile that names the principal.
func requireDeniedReconcile(t *testing.T, store *entryStore, subject string) {
	t.Helper()

	if got := store.changes(); got != 0 {
		t.Fatalf("changes = %d, want 0", got)
	}

	checkDeniedCount(t, store.queuedStore, 1)

	e := store.denied[0]
	if e.Outcome != audit.OutcomeDenied || e.Subject != subject || e.Action != string(identity.ActionJobReconcile) {
		t.Errorf("denial entry = %+v, want a denied job:reconcile entry of %q", e, subject)
	}

	if !strings.Contains(e.Reason, subject) || !strings.Contains(e.Reason, string(identity.ActionJobReconcile)) {
		t.Errorf("denial reason = %q, want the principal and the action", e.Reason)
	}

	if err := e.Validate(); err != nil {
		t.Errorf("denial entry does not validate: %v", err)
	}
}

// TestReconcileHoldsNoStartAction checks that the principal of job-reconcile,
// with only its role, holds no action that starts or cancels a job: the
// authorizer denies each of them on a unit. A reconcile with the grant of
// job:reconcile revoked, and a reconcile whose authorizer fails, change no job.
// Layer: the reconcile and the authorizer. Remove the authorize call of apply
// and the last cases fail.
func TestReconcileHoldsNoStartAction(t *testing.T) {
	t.Parallel()

	t.Run("no start action on a unit", checkNoStartAction)
	t.Run("the grant of job:reconcile is revoked", checkRevokedReconcile)
	t.Run("the grant of another purpose", checkOtherPurposeReconcile)
	t.Run("an authorizer that fails", checkFailingAuthorizerReconcile)
	t.Run("a denial entry that cannot be written", checkFailedDenialEntryReconcile)
	t.Run("a fence that cannot be read for the denial entry", checkFailedDenialFenceReconcile)
}

// errFenceGone is the failure of a namespace reader that cannot read the fence.
var errFenceGone = errors.New("namespace store is gone")

// goneNamespaces is a job.NamespaceReader whose every read fails.
type goneNamespaces struct{}

func (goneNamespaces) GetNamespace(context.Context, namespace.Name) (namespace.Namespace, error) {
	return namespace.Namespace{}, errFenceGone
}

// checkFailedDenialFenceReconcile checks that a refused change whose denial
// entry cannot get the fence of its namespace is not a silent refusal:
// Reconcile returns the read error with the refusal, and changes no job.
// Layer: the reconcile. Restore the skip of denyReconcile and this case fails.
func checkFailedDenialFenceReconcile(t *testing.T) {
	t.Parallel()

	reconciler := principal.Housekeeping(reconcilePurpose())

	for name, authz := range map[string]identity.Authorizer{
		"an authorizer that fails":  failingAuthorizer{},
		"an authorizer that denies": denyingAuthorizer{},
	} {
		in := rigInput{ns: "acme", denyErr: nil, namespaces: goneNamespaces{}}
		store, r := newReconcileRigOver(t, reconciler, authz, in)

		_, err := r.Reconcile(t.Context())
		if !errors.Is(err, errFenceGone) || !errors.Is(err, identity.ErrDenied) {
			t.Errorf("%s: Reconcile = %v, want the refusal with the error of the fence read", name, err)
		}

		if got := store.changes(); got != 0 {
			t.Errorf("%s: changes = %d, want none", name, got)
		}
	}
}

// checkFailedDenialEntryReconcile checks that a refused change whose denial
// entry cannot be written is not a silent refusal: Reconcile returns the write
// error with the refusal, and the job stays as it is. Layer: the reconcile.
// Remove the returned error of denyReconcile and this case fails.
func checkFailedDenialEntryReconcile(t *testing.T) {
	t.Parallel()

	reconciler := principal.Housekeeping(reconcilePurpose())

	for name, authz := range map[string]identity.Authorizer{
		"an authorizer that fails":  failingAuthorizer{},
		"an authorizer that denies": denyingAuthorizer{},
	} {
		_, r := newReconcileRig(t, "acme", reconciler, authz, errDenialWrite)

		if _, err := r.Reconcile(t.Context()); !errors.Is(err, errDenialWrite) {
			t.Errorf("%s: Reconcile = %v, want the error of the denial write", name, err)
		}
	}
}

func checkNoStartAction(t *testing.T) {
	t.Parallel()

	w := newHousekeepingWorld(t, nil, "acme")
	reconciler := principal.Housekeeping(reconcilePurpose())

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	if err := w.authz.Authorize(t.Context(), reconciler, identity.ActionJobReconcile, unit); err != nil {
		t.Fatalf("job:reconcile on the unit = %v, want allowed", err)
	}

	for _, action := range []identity.Action{
		identity.ActionUnitRunPlan, identity.ActionUnitRunApply, identity.ActionUnitRunDestroy,
		identity.ActionUnitWriteBack, identity.ActionJobCancel,
	} {
		if err := w.authz.Authorize(t.Context(), reconciler, action, unit); !errors.Is(err, identity.ErrDenied) {
			t.Errorf("%s on the unit = %v, want ErrDenied", action, err)
		}
	}
}

func checkRevokedReconcile(t *testing.T) {
	t.Parallel()

	w := newHousekeepingWorld(t, nil, "acme")
	w.revoke(t, identity.NamespaceObject("acme"), access.RoleHousekeepingJobReconcile)

	reconciler := principal.Housekeeping(reconcilePurpose())

	store, res, err := reconcileOnce(t, "acme", reconciler, w.authz)
	if err != nil || res.Dispatched != 0 {
		t.Fatalf("Reconcile = %+v, %v; want no dispatch", res, err)
	}

	requireDeniedReconcile(t, store, reconciler.Subject)
}

func checkOtherPurposeReconcile(t *testing.T) {
	t.Parallel()

	w := newHousekeepingWorld(t, nil, "acme")

	other, ok := principal.HousekeepingPurposeNamed("history-retention")
	if !ok {
		t.Fatal("no housekeeping purpose history-retention")
	}

	p := principal.Housekeeping(other)

	store, _, err := reconcileOnce(t, "acme", p, w.authz)
	if err != nil {
		t.Fatalf("Reconcile = %v", err)
	}

	requireDeniedReconcile(t, store, p.Subject)
}

func checkFailingAuthorizerReconcile(t *testing.T) {
	t.Parallel()

	reconciler := principal.Housekeeping(reconcilePurpose())

	store, _, err := reconcileOnce(t, "acme", reconciler, failingAuthorizer{})
	if err != nil {
		t.Fatalf("Reconcile = %v", err)
	}

	requireDeniedReconcile(t, store, reconciler.Subject)
}
