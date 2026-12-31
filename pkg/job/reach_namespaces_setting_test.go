package job_test

import (
	"context"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/savedview"
	"opendustpan.org/opendustpan/pkg/secret"
)

// newNamespace returns a namespace with the name name.
func newNamespace(name namespace.Name) namespace.Namespace {
	return namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.UnixMilli(1_700_000_000_000).UTC(), Name: name,
		PrimaryInstallation: "", Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 1,
	}
}

// keptRedactions is a history.Redactor and a history.DenialLog that keep
// what they get.
type keptRedactions struct {
	redactions []history.Redaction
	denied     []audit.Entry
}

func (k *keptRedactions) Redact(
	_ context.Context, r history.Redaction, _ []string, _ audit.Entry, _ namespace.Fence,
) (history.Redaction, error) {
	k.redactions = append(k.redactions, r)

	return r, nil
}

func (k *keptRedactions) Append(_ context.Context, _ namespace.Fence, e audit.Entry) (audit.Entry, error) {
	k.denied = append(k.denied, e)

	return e, nil
}

// purposeOf returns the housekeeping principal of the purpose name.
func purposeOf(t *testing.T, name string) identity.Principal {
	t.Helper()

	purpose, ok := principal.HousekeepingPurposeNamed(name)
	if !ok {
		t.Fatalf("no housekeeping purpose named %q", name)
	}

	return principal.Housekeeping(purpose)
}

// runReconcileIn runs the reconcile over one queued job of namespace acme.
func runReconcileIn(t *testing.T, w *housekeepingWorld) {
	t.Helper()

	store, res, err := reconcileOnce(t, "acme", principal.Housekeeping(reconcilePurpose()), w.authz)
	if err != nil || res.Dispatched != 1 || store.changes() != 1 {
		t.Fatalf("Reconcile = %+v, %v with %d changes; want one dispatch", res, err, store.changes())
	}
}

// runRetentionIn expires one item of a unit of namespace acme with the
// history.Expirer, as the principal of history-retention.
func runRetentionIn(t *testing.T, w *housekeepingWorld) {
	t.Helper()

	named, err := identity.UnitObject("pulumi", "acme", "web")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	// The object carries the stable ID of the unit of the item: the expiry
	// refuses a name-only object.
	unit := named.WithUnitID("stk-web")

	kept := &keptRedactions{redactions: nil, denied: nil}

	x, err := history.NewExpirer(history.ExpirerConfig{
		Redactor: kept, Housekeeping: purposeOf(t, "history-retention"), Authorizer: w.authz, Denials: kept, Now: nil,
	})
	if err != nil {
		t.Fatalf("new expirer: %v", err)
	}

	r := history.Redaction{
		At: time.Time{}, Item: history.ItemRef{
			Unit: history.Unit{Namespace: "acme", Tool: "pulumi", ID: "stk-web"},
			Kind: secret.ItemKind("plan"), Item: "plan-1",
		},
		ID: history.NewRedactionID(), By: history.Actor{Subject: "", TokenID: "", JobID: ""},
		Reason: "", Cause: history.CauseRetention, ItemKey: "", AuditHash: "", Blobs: nil, KeyBlobs: nil, Targets: nil,
	}

	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}

	if _, err := x.Expire(t.Context(), unit, r, nil, fence); err != nil {
		t.Fatalf("expire = %v, want the redaction", err)
	}

	if len(kept.redactions) != 1 || len(kept.denied) != 0 {
		t.Fatalf("redactions %d, denials %d; want 1 and 0", len(kept.redactions), len(kept.denied))
	}
}

// runSavedViewCleanupIn runs the cleanup of the saved views of one owner with
// savedview.Service, as the principal of saved-view-cleanup. The service
// checks view:delete on the namespace acme before it deletes, so a missing
// grant gives a denial and fails the run.
func runSavedViewCleanupIn(t *testing.T, w *housekeepingWorld) {
	t.Helper()

	svc, err := savedview.NewService(savedview.Config{
		Store: w.store.SavedViews(), Namespaces: w.store, Housekeeping: purposeOf(t, "saved-view-cleanup"),
		Authorizer: w.authz, Denials: w.store, Now: nil,
	})
	if err != nil {
		t.Fatalf("saved view service: %v", err)
	}

	if removed, err := svc.RemoveOwner(t.Context(), "prn-anaanaanaanaanaana1"); err != nil || removed != 0 {
		t.Fatalf("RemoveOwner = %d, %v; want 0 views and no error through the stored grant", removed, err)
	}
}

// allowsOnAcme returns a run that asks the authorizer of w whether the
// principal of purpose may do action on namespace acme. It is the check that
// the service of the purpose makes: the cleanup of saved views checks view:delete
// on the namespace of the views, and the issuer rotation checks
// namespace:manage-issuer on its namespace.
func allowsOnAcme(purpose string, action identity.Action) func(t *testing.T, w *housekeepingWorld) {
	return func(t *testing.T, w *housekeepingWorld) {
		t.Helper()

		err := w.authz.Authorize(t.Context(), purposeOf(t, purpose), action, identity.NamespaceObject("acme"))
		if err != nil {
			t.Fatalf("authorize %s for %s on acme = %v, want an allow", action, purpose, err)
		}
	}
}

// TestReachNamespacesSettingNamespacePurposes checks the purposes that act
// inside namespaces with the setting access.SettingInstallationGrantsReachNamespaces
// true and false, set through the settings port: the retention of history, the
// issuer rotation, the reconcile of jobs and the cleanup of saved views each
// work on a new namespace through the stored grant that its creation writes.
// The reconcile, the retention and the cleanup of saved views run their
// services. The issuer rotation is checked at the authorizer, on the object
// that its service checks.
func TestReachNamespacesSettingNamespacePurposes(t *testing.T) {
	t.Parallel()

	settings := []struct {
		name    string
		reaches bool
	}{
		{name: "the setting is true", reaches: true},
		{name: "the setting is false", reaches: false},
	}

	purposes := []struct {
		name string
		run  func(t *testing.T, w *housekeepingWorld)
	}{
		{name: "history retention", run: runRetentionIn},
		{name: "issuer rotation", run: allowsOnAcme("issuer-rotation", identity.ActionNamespaceManageIssuer)},
		{name: "job reconcile", run: runReconcileIn},
		{name: "saved view cleanup", run: runSavedViewCleanupIn},
	}

	for _, setting := range settings {
		for _, purpose := range purposes {
			t.Run(setting.name+"/"+purpose.name, func(t *testing.T) {
				t.Parallel()

				w := newHousekeepingWorld(t, access.FixedSettings(setting.reaches))

				ns := newNamespace("acme")
				opts := access.CreateOptions{DefaultPlacement: false}

				if _, err := w.svc.CreateNamespace(t.Context(), grantEntry(), bootstrapAdmin(), ns, opts); err != nil {
					t.Fatalf("create namespace: %v", err)
				}

				purpose.run(t, w)
			})
		}
	}
}
