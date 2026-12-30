package job_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// housekeepingWorld is one SQLite store with the authorizer and the access
// service over it. The authorizer decides from the stored grants only, as the
// server does: the install of the store wrote the grants of the purposes on the
// installation, and the creation of a namespace writes the grants on it.
type housekeepingWorld struct {
	store *sqlite.Store
	authz *access.Authorizer
	svc   *access.Service
}

// newHousekeepingWorld opens a store and makes the namespaces. settings is the
// port of the reach setting. A nil port reads the default, true.
func newHousekeepingWorld(t *testing.T, settings access.Settings, namespaces ...namespace.Name) *housekeepingWorld {
	t.Helper()

	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:   nil,
		Store: st, Callers: st, Collections: nil, Units: st, Principals: st,
	})
	if err != nil {
		t.Fatalf("new authorizer: %v", err)
	}

	authz = authz.WithSettingsPort(settings)

	reach := settings
	if reach == nil {
		reach = access.FixedSettings(true)
	}

	svc, err := access.NewService(access.ServiceConfig{
		Store: st, Directory: st, Namespaces: st, Authorizer: authz,
		Reach: access.ReachConfig{
			Grants: st, Roles: st, Callers: st, Principals: st, Collections: nil, Units: st, Settings: reach,
			Now: nil,
		},
		Now: nil, NewID: nil, BootstrapAdmins: []string{"admin"}, Settings: settings, LimitGroups: nil,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	w := &housekeepingWorld{store: st, authz: authz, svc: svc}

	for _, name := range namespaces {
		_, createErr := svc.CreateNamespace(t.Context(), grantEntry(), bootstrapAdmin(), namespace.Namespace{
			ID: namespace.NewID(), CreatedAt: time.UnixMilli(1_700_000_000_000).UTC(), Name: name,
			PrimaryInstallation: "", Overrides: namespace.Overrides{Forced: false, Unlocked: false},
			FailoverVersion: 1,
		}, access.CreateOptions{DefaultPlacement: false})
		if createErr != nil {
			t.Fatalf("create namespace %q: %v", name, createErr)
		}
	}

	return w
}

// bootstrapAdmin returns the caller that holds every action.
func bootstrapAdmin() identity.Principal {
	return identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Subject: "admin", DisplayName: "",
		Admin: true, TokenID: "", TokenExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}
}

// grantEntry returns the audit entry that the access service takes for a write.
func grantEntry() audit.Entry {
	return audit.Entry{
		At: time.Time{}, Namespace: "", Subject: "tester", IDPSubject: "", TokenID: "",
		Action: "server:manage-access", Object: "", Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test", Channel: audit.ChannelAPI, Kind: "", Outcome: "",
		RequestID: "", PrevHash: "", Hash: "", Sequence: 0, ObjectID: "", FenceVersion: 0, Reason: "",
		PrincipalKind: "", JobID: "", Origin: nil,
	}
}

// revoke revokes the grant of role on obj, and fails the test when no such grant
// exists: a test that revokes nothing proves nothing.
func (w *housekeepingWorld) revoke(t *testing.T, obj identity.Object, role string) {
	t.Helper()

	list, _, err := w.store.ListGrantsOn(t.Context(), obj, access.GrantQuery{
		AfterSubject: "", AfterRole: "", Subject: "", Role: role, Limit: access.MaxLimit,
	})
	if err != nil {
		t.Fatalf("list grants on %q: %v", obj.String(), err)
	}

	if len(list) != 1 {
		t.Fatalf("grants of role %q on %q = %d, want 1", role, obj.String(), len(list))
	}

	if _, err := w.svc.Revoke(t.Context(), grantEntry(), bootstrapAdmin(), obj, list[0].Grant.ID); err != nil {
		t.Fatalf("revoke the grant of role %q on %q: %v", role, obj.String(), err)
	}
}

// entryStore is a store with one queued job that accepts every change and keeps
// the audit entries of the changes.
type entryStore struct {
	freezingStore

	mu      sync.Mutex
	entries []audit.Entry
}

// Apply implements job.Store.
func (s *entryStore) Apply(
	ctx context.Context, c job.Change, f namespace.Fence, entries []audit.Entry,
) (job.Job, error) {
	s.mu.Lock()
	s.entries = append(s.entries, entries...)
	s.mu.Unlock()

	return s.freezingStore.Apply(ctx, c, f, entries)
}

// changes returns how many changes the store accepted.
func (s *entryStore) changes() int {
	if s == nil || s.queuedStore == nil {
		return 0
	}

	return int(s.applied.Load())
}

// reconcileOnce runs the reconcile with the principal p and the authorizer authz
// over one queued job on a unit of the namespace ns, with no freeze. It returns
// the store, the result and the error of the run.
func reconcileOnce(
	t *testing.T, ns string, p identity.Principal, authz identity.Authorizer,
) (*entryStore, job.ReconcileResult, error) {
	t.Helper()

	store, r := newReconcileRig(t, ns, p, authz, nil)
	res, err := r.Reconcile(t.Context())

	return store, res, err
}

// newReconcileRig returns the reconciler and its store: one queued job on a
// unit of the namespace ns. The write of a denial entry in the store fails with
// denyErr, when it is not nil.
func newReconcileRig(
	t *testing.T, ns string, p identity.Principal, authz identity.Authorizer, denyErr error,
) (*entryStore, *job.Reconciler) {
	t.Helper()

	return newReconcileRigOver(t, p, authz, rigInput{ns: ns, denyErr: denyErr, namespaces: acmeNamespaces{}})
}

// rigInput is the namespace, the error of the denial write and the namespace
// reader of newReconcileRigOver.
type rigInput struct {
	ns         string
	denyErr    error
	namespaces job.NamespaceReader
}

// newReconcileRigOver is newReconcileRig with the namespace reader of in.
func newReconcileRigOver(
	t *testing.T, p identity.Principal, authz identity.Authorizer, in rigInput,
) (*entryStore, *job.Reconciler) {
	t.Helper()

	ns, denyErr := in.ns, in.denyErr

	unit, err := identity.UnitObject("opentofu", namespace.Name(ns), "network")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	queued := &queuedStore{
		Store:   nil,
		queued:  *newFreezeJob(unit),
		applied: atomic.Int32{},
		entries: nil,
		denied:  nil,
		denyErr: denyErr,
		held:    nil,
		holds:   nil,
		holdErr: nil,
	}
	freezes := listedFreezes{FreezeStore: nil, freezes: nil, err: nil}
	inner := freezingStore{queuedStore: queued, listedFreezes: freezes}
	store := &entryStore{freezingStore: inner, mu: sync.Mutex{}, entries: nil}

	r, err := job.NewReconciler(job.ReconcilerConfig{
		Reviews: nil,
		Recheck: noDefaults,
		Store:   store, Principal: p, Authorizer: authz, Namespaces: in.namespaces,
		QueueTimeout: 0, DispatchTimeout: 0, StateTimeout: 0, MaxPlanAge: 0,
		Approvers: gate.ApproverPolicy{Production: false, IsDev: nil}, FreshGuard: freshstep.Guard{},
		Batch: 0, Now: nil, Log: nil,
		DecidePlan: nil,
	})
	if err != nil {
		t.Fatalf("NewReconciler = %v", err)
	}

	return store, r
}

// errAuthorizerGone is the failure of an authorizer that cannot read its store.
var errAuthorizerGone = errors.New("authorizer store is gone")

// errDenialWrite is the failure of the write of a denial entry.
var errDenialWrite = errors.New("denial entry store is gone")

// denyingAuthorizer is an identity.Authorizer that denies every call.
type denyingAuthorizer struct{}

// Authorize implements identity.Authorizer.
func (denyingAuthorizer) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return identity.ErrDenied
}

// ListObjects implements identity.Authorizer.
func (denyingAuthorizer) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{}, identity.ErrDenied
}

// failingAuthorizer is an identity.Authorizer that fails every call with an
// error that is no denial.
type failingAuthorizer struct{}

// Authorize implements identity.Authorizer.
func (failingAuthorizer) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return errAuthorizerGone
}

// ListObjects implements identity.Authorizer.
func (failingAuthorizer) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{}, errAuthorizerGone
}
