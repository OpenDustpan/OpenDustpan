package job_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// newNamespace returns a namespace with the name name.
func newNamespace(name namespace.Name) namespace.Namespace {
	return namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.UnixMilli(1_700_000_000_000).UTC(), Name: name,
		PrimaryInstallation: "", Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 1,
	}
}

// TestReachNamespacesSettingNamespacePurposes checks the reconcile of jobs, a
// purpose that acts inside namespaces, with the setting
// access.SettingInstallationGrantsReachNamespaces true and false, set through
// the settings port. The reconcile dispatches the queued job of a new namespace
// in both rows. Layer: the authorizer and the reconcile.
func TestReachNamespacesSettingNamespacePurposes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		reaches bool
	}{
		{name: "the setting is true", reaches: true},
		{name: "the setting is false", reaches: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newHousekeepingWorld(t, access.FixedSettings(tc.reaches))

			ns := newNamespace("acme")
			opts := access.CreateOptions{DefaultPlacement: false}

			if _, err := w.svc.CreateNamespace(t.Context(), grantEntry(), bootstrapAdmin(), ns, opts); err != nil {
				t.Fatalf("create namespace: %v", err)
			}

			store, res, err := reconcileOnce(t, "acme", principal.Housekeeping(reconcilePurpose()), w.authz)
			if err != nil || res.Dispatched != 1 || store.changes() != 1 {
				t.Fatalf("Reconcile = %+v, %v with %d changes; want one dispatch", res, err, store.changes())
			}
		})
	}
}
