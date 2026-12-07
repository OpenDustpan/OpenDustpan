package job_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestNamespacePurposesWorkWithoutInstallationReach checks that the reconcile of
// jobs, a purpose that acts inside namespaces, runs on a new namespace when the
// grants on the installation do not reach namespaces. Its grant is stored on
// the namespace, so no read of the setting decides. A purpose that holds a role
// on the installation only does not reach the namespace. Layer: the authorizer
// and the reconcile.
func TestNamespacePurposesWorkWithoutInstallationReach(t *testing.T) {
	t.Parallel()

	w := newHousekeepingWorld(t, access.FixedSettings(false), "acme")

	// A namespace that a later call makes gets its grants at its creation.
	gamma, opts := newNamespace("gamma"), access.CreateOptions{DefaultPlacement: false}

	if _, err := w.svc.CreateNamespace(t.Context(), grantEntry(), bootstrapAdmin(), gamma, opts); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	reconciler := principal.Housekeeping(reconcilePurpose())

	for _, ns := range []string{"acme", "gamma"} {
		store, res, err := reconcileOnce(t, ns, reconciler, w.authz)
		if err != nil || res.Dispatched != 1 || store.changes() != 1 {
			t.Errorf("Reconcile in %s = %+v, %v with %d changes; want one dispatch", ns, res, err, store.changes())
		}
	}

	// The sweep of artifacts holds a role on the installation only: with no
	// reach it holds no action inside a namespace.
	unit, err := identity.UnitObject("opentofu", "gamma", "network")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	sweeper := principal.Housekeeping(artifactSweepPurpose())
	err = w.authz.Authorize(t.Context(), sweeper, identity.ActionJobReconcile, unit)
	if !errors.Is(err, identity.ErrDenied) {
		t.Errorf("job:reconcile of the artifact sweep = %v, want ErrDenied", err)
	}
}
