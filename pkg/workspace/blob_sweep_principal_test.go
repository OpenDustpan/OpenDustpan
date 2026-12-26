package workspace_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/housekeepingtest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// errSweepAuthorizerDown reports an authorizer that cannot decide.
var errSweepAuthorizerDown = errors.New("the authorizer does not answer")

// failingSweepAuthorizer is an identity.Authorizer whose every check fails with
// an error that is not a denial.
type failingSweepAuthorizer struct{}

func (failingSweepAuthorizer) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return errSweepAuthorizerDown
}

func (failingSweepAuthorizer) ListObjects(
	context.Context, identity.Principal, identity.Action,
) (identity.Scope, error) {
	var none identity.Scope

	return none, errSweepAuthorizerDown
}

// withBlobSweep returns f with a service that has the blob sweep access
// access, over the same stores and blobs.
func (f fixture) withBlobSweep(t *testing.T, access workspace.SweepAccess) fixture {
	t.Helper()

	svc, err := workspace.NewService(workspace.Config{
		BlobSweep:          access,
		BlobGuard:          blobguardtest.None{},
		ManualLocks:        nil,
		JobWrites:          nil,
		Workspaces:         f.store,
		States:             f.store,
		Blobs:              f.blobs,
		Namespaces:         f.namespaces,
		OutOfScope:         workspacetest.NewRefusals(),
		Sealer:             f.secrets,
		Logger:             nil,
		Now:                func() time.Time { return *f.now },
		MaxStateBytes:      64,
		MaxPendingVersions: 0,
		Retention:          0,
		OnDeleteWait:       nil,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	f.svc = svc

	return f
}

// requireBlobSweepDenial checks that e is the denial of the blob sweep and
// names subject, never the installation.
func requireBlobSweepDenial(t *testing.T, e audit.Entry, subject string) {
	t.Helper()

	if e.Subject != subject || e.Subject == "@server" {
		t.Errorf("entry subject = %q, want %q", e.Subject, subject)
	}

	if e.Outcome != audit.OutcomeDenied {
		t.Errorf("entry outcome = %q, want %q", e.Outcome, audit.OutcomeDenied)
	}

	if e.Action != string(identity.ActionServerSweepBlobs) || e.Object != "@server" ||
		e.Namespace != audit.ServerScope {
		t.Errorf("entry = action %q on %q in %q, want %q on @server in @server",
			e.Action, e.Object, e.Namespace, identity.ActionServerSweepBlobs)
	}

	if e.PrincipalKind != audit.PrincipalKindService {
		t.Errorf("entry principal kind = %q, want %q", e.PrincipalKind, audit.PrincipalKindService)
	}
}

// serverSubjectOf returns p with the subject of the installation.
func serverSubjectOf(p identity.Principal) identity.Principal {
	p.Subject = "@server"

	return p
}

// TestNewServiceNeedsTheBlobSweepPrincipal proves that a service with no
// principal, no authorizer or no audit log for its blob sweep does not build.
func TestNewServiceNeedsTheBlobSweepPrincipal(t *testing.T) {
	t.Parallel()

	good := workspacetest.BlobSweep(t)

	var unsetSweepPrincipal identity.Principal

	cases := map[string]workspace.SweepAccess{
		"no access":     {Principal: unsetSweepPrincipal, Authorizer: nil, Audit: nil},
		"no principal":  {Principal: unsetSweepPrincipal, Authorizer: good.Authorizer, Audit: good.Audit},
		"no authorizer": {Principal: good.Principal, Authorizer: nil, Audit: good.Audit},
		"no audit log":  {Principal: good.Principal, Authorizer: good.Authorizer, Audit: nil},
		"a server subject": {
			Principal: serverSubjectOf(good.Principal), Authorizer: good.Authorizer, Audit: good.Audit,
		},
	}

	for name, access := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)

			_, err := workspace.NewService(workspace.Config{
				BlobSweep:          access,
				BlobGuard:          blobguardtest.None{},
				ManualLocks:        nil,
				JobWrites:          nil,
				Workspaces:         f.store,
				States:             f.store,
				Blobs:              f.blobs,
				Namespaces:         f.namespaces,
				OutOfScope:         workspacetest.NewRefusals(),
				Sealer:             f.secrets,
				Logger:             nil,
				Now:                nil,
				MaxStateBytes:      0,
				MaxPendingVersions: 0,
				Retention:          0,
				OnDeleteWait:       nil,
			})
			if !errors.Is(err, workspace.ErrMissingDependency) {
				t.Fatalf("NewService with %s: err = %v, want ErrMissingDependency", name, err)
			}
		})
	}
}

// TestBlobSweepDenialChangesNothing proves that a sweep that the authorizer
// denies deletes no blob and writes an audit entry with the outcome denied
// that names the principal of the purpose.
func TestBlobSweepDenialChangesNothing(t *testing.T) {
	t.Parallel()

	self := workspacetest.BlobSweepPrincipal(t).Subject

	cases := map[string]struct {
		newAuthz func() identity.Authorizer
		reason   string
	}{
		"no grant at all": {
			newAuthz: func() identity.Authorizer { return housekeepingtest.NewGrants() },
			reason:   "no grant of " + string(identity.ActionServerSweepBlobs),
		},
		"a grant of another purpose": {
			newAuthz: func() identity.Authorizer {
				return housekeepingtest.Allowing("housekeeping:checkpoint-sweep", identity.ActionServerSweepBlobs)
			},
			reason: "no grant of " + string(identity.ActionServerSweepBlobs),
		},
		"the action of another purpose's role": {
			newAuthz: func() identity.Authorizer {
				return housekeepingtest.Allowing(
					self, identity.ActionServerSweepCheckpoints, identity.ActionServerSweepArtifacts,
				)
			},
			reason: "no grant of " + string(identity.ActionServerSweepBlobs),
		},
		// An authorizer that cannot decide is no missing grant: the reason must not say so.
		"an authorizer that fails": {
			newAuthz: func() identity.Authorizer { return failingSweepAuthorizer{} },
			reason:   "the authorizer could not decide",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			blobs, dir := openSweepBlobs(t)
			f := newFixtureWithBlobs(t, blobs)
			stray := putOldStray(t, f, blobs, dir)
			log := housekeepingtest.NewAuditLog()

			f = f.withBlobSweep(t, workspace.SweepAccess{
				Principal: workspacetest.BlobSweepPrincipal(t), Authorizer: tc.newAuthz(), Audit: log,
			})

			declareOnce(t, f)

			if after := listBlobDir(t, dir); !slices.Contains(after, stray.String()) {
				t.Fatalf("blob dir = %v, want the old stray blob kept", after)
			}

			entries := log.Entries()
			if len(entries) == 0 {
				t.Fatal("audit entries = none, want the denial of the sweep")
			}

			for _, e := range entries {
				requireBlobSweepDenial(t, e, self)

				if !strings.HasSuffix(e.Reason, tc.reason) {
					t.Errorf("entry reason = %q, want it to end with %q", e.Reason, tc.reason)
				}
			}
		})
	}
}

// TestBlobSweepRevokeStopsTheSweep proves that the sweep follows the stored
// grant on each run: a revoked grant keeps the stray blob and writes a denial,
// and the grant that comes back lets the next declare delete the blob.
func TestBlobSweepRevokeStopsTheSweep(t *testing.T) {
	t.Parallel()

	blobs, dir := openSweepBlobs(t)
	f := newFixtureWithBlobs(t, blobs)
	stray := putOldStray(t, f, blobs, dir)
	self := workspacetest.BlobSweepPrincipal(t).Subject
	grants := housekeepingtest.Allowing(self, identity.ActionServerSweepBlobs)
	log := housekeepingtest.NewAuditLog()

	f = f.withBlobSweep(t, workspace.SweepAccess{
		Principal: workspacetest.BlobSweepPrincipal(t), Authorizer: grants, Audit: log,
	})

	grants.Revoke(self, identity.ActionServerSweepBlobs, identity.ServerObject())
	declareOnce(t, f)

	if after := listBlobDir(t, dir); !slices.Contains(after, stray.String()) {
		t.Fatalf("blob dir after the revoke = %v, want the old stray blob kept", after)
	}

	denials := len(log.Entries())
	if denials == 0 {
		t.Fatal("audit entries after the revoke = none, want a denial")
	}

	grants.Grant(self, identity.ActionServerSweepBlobs, identity.ServerObject())

	_, err := f.svc.BeginState(
		t.Context(), f.ws.ID, "alice", newState("l1", 2, "{\"v\":2}"), authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("begin with the grant back: %v", err)
	}

	if after := listBlobDir(t, dir); slices.Contains(after, stray.String()) {
		t.Fatalf("blob dir after the grant came back = %v, want the stray blob deleted", after)
	}

	if got := len(log.Entries()); got != denials {
		t.Fatalf("audit entries after the allowed sweep = %d, want the %d denials only", got, denials)
	}
}

// TestRevokedSweepKeepsExpiredContent proves the path of a declare that sweeps
// an expired pending version while the grant of the blob sweep is revoked: the
// row of the version goes, the content of the version stays in the blob store,
// and the run writes one denial entry. The delete of the expired content and
// the unreferenced pass do not each ask and record a denial. Remove the grant
// check of the expired content and the blob is deleted. Remove the stop after
// the refusal and the run writes two denials.
func TestRevokedSweepKeepsExpiredContent(t *testing.T) {
	t.Parallel()

	blobs, dir := openSweepBlobs(t)
	f := newFixtureWithBlobs(t, blobs)
	self := workspacetest.BlobSweepPrincipal(t).Subject
	log := housekeepingtest.NewAuditLog()

	f = f.withBlobSweep(t, workspace.SweepAccess{
		Principal: workspacetest.BlobSweepPrincipal(t), Authorizer: housekeepingtest.NewGrants(), Audit: log,
	})

	if _, err := f.svc.Lock(t.Context(), f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}

	pending := unknownUpload(t, f, newState("l1", 1, "{\"v\":1}"))

	before := listBlobDir(t, dir)
	if len(before) == 0 {
		t.Fatal("blob dir = empty, want the attempted content of the pending version")
	}

	// The first declare ran its own sweep, with no expired version, and wrote
	// its denial already.
	earlier := len(log.Entries())

	*f.now = f.now.Add(workspace.UploadWindow + workspace.SweepGracePeriod + time.Second)

	_, err := f.svc.BeginState(
		t.Context(), f.ws.ID, "alice", newState("l1", 2, "{\"v\":2}"), authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("begin after expiry: %v", err)
	}

	if _, getErr := f.store.GetStateVersion(t.Context(), pending.Version.ID); !errors.Is(
		getErr, workspace.ErrStateVersionNotFound,
	) {
		t.Fatalf("get expired version: %v, want ErrStateVersionNotFound", getErr)
	}

	if after := listBlobDir(t, dir); !slices.Equal(after, before) {
		t.Fatalf("blob dir = %v, want the content of the expired version kept: %v", after, before)
	}

	entries := log.Entries()[earlier:]
	if len(entries) != 1 {
		t.Fatalf("audit entries of the sweep after expiry = %d, want one denial", len(entries))
	}

	requireBlobSweepDenial(t, entries[0], self)
}
