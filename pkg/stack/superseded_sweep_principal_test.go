package stack_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/housekeepingtest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/stack/stacktest"
)

// errAuthorizerDown reports an authorizer that cannot decide.
var errAuthorizerDown = errors.New("the authorizer does not answer")

// failingAuthorizer is an identity.Authorizer whose every check fails with an
// error that is not a denial.
type failingAuthorizer struct{}

func (failingAuthorizer) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return errAuthorizerDown
}

func (failingAuthorizer) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	var none identity.Scope

	return none, errAuthorizerDown
}

// sweepServiceWith returns an update service over the stores of f whose
// checkpoint sweep uses access.
func sweepServiceWith(t *testing.T, f updatesFixture, access stack.SweepAccess) *stack.Updates {
	t.Helper()

	cfg := updatesConfigFor(t, f, f.blobs, f.refusals)
	cfg.CheckpointSweep = access
	cfg.Now = f.clock.Now

	svc, err := stack.NewUpdates(cfg)
	if err != nil {
		t.Fatalf("update service: %v", err)
	}

	return svc
}

// sweepAccessOf returns the access of the checkpoint sweep over authz and log.
func sweepAccessOf(t *testing.T, authz identity.Authorizer, log *housekeepingtest.AuditLog) stack.SweepAccess {
	t.Helper()

	return stack.SweepAccess{Principal: stacktest.CheckpointSweepPrincipal(t), Authorizer: authz, Audit: log}
}

// readyToSweep saves two checkpoints and ages the first, so one blob is due.
func readyToSweep(t *testing.T, f updatesFixture) blob.Key {
	t.Helper()

	_, mark := saveTwoCheckpoints(t, f)
	f.clock.Advance(2 * blob.UnnamedGracePeriod)

	return mark.Key
}

// TestNewUpdatesNeedsTheSweepPrincipal proves that a service with no principal,
// no authorizer or no audit log for its sweep does not build.
func TestNewUpdatesNeedsTheSweepPrincipal(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)
	good := stacktest.CheckpointSweep(t)

	var unsetPrincipal identity.Principal

	cases := map[string]stack.SweepAccess{
		"no access":     {Principal: unsetPrincipal, Authorizer: nil, Audit: nil},
		"no principal":  {Principal: unsetPrincipal, Authorizer: good.Authorizer, Audit: good.Audit},
		"no authorizer": {Principal: good.Principal, Authorizer: nil, Audit: good.Audit},
		"no audit log":  {Principal: good.Principal, Authorizer: good.Authorizer, Audit: nil},
	}

	for name, access := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg := updatesConfigFor(t, f, f.blobs, f.refusals)
			cfg.CheckpointSweep = access

			if _, err := stack.NewUpdates(cfg); !errors.Is(err, stack.ErrMissingDependency) {
				t.Fatalf("NewUpdates with %s: err = %v, want ErrMissingDependency", name, err)
			}
		})
	}
}

// TestSupersededSweepDenialChangesNothing proves that a sweep that the
// authorizer denies deletes no blob, drops no mark, and writes one audit entry
// with the outcome denied that names the principal of the purpose.
func TestSupersededSweepDenialChangesNothing(t *testing.T) {
	t.Parallel()

	self := stacktest.CheckpointSweepPrincipal(t).Subject

	cases := map[string]func() identity.Authorizer{
		"no grant at all": func() identity.Authorizer { return housekeepingtest.NewGrants() },
		"a grant of another purpose": func() identity.Authorizer {
			return housekeepingtest.Allowing("housekeeping:blob-sweep", identity.ActionServerSweepCheckpoints)
		},
		"the action of another purpose's role": func() identity.Authorizer {
			return housekeepingtest.Allowing(
				self, identity.ActionServerSweepBlobs, identity.ActionServerSweepArtifacts,
			)
		},
		"an authorizer that fails": func() identity.Authorizer { return failingAuthorizer{} },
	}

	for name, newAuthz := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newUpdates(t)
			key := readyToSweep(t, f)
			log := housekeepingtest.NewAuditLog()
			svc := sweepServiceWith(t, f, sweepAccessOf(t, newAuthz(), log))

			res, err := svc.SweepSuperseded(t.Context())
			if err == nil {
				t.Fatalf("sweep with %s: err = nil, want an error", name)
			}

			if res.Deleted != 0 || res.DeletedBytes != 0 || res.Kept != 0 || res.Failed != 0 {
				t.Errorf("sweep with %s = %+v, want an empty result", name, res)
			}

			requireBlobStored(t, f, key, "after the denied sweep")

			if got := len(marksOf(t, f)); got != 1 {
				t.Errorf("marks after the denied sweep = %d, want 1", got)
			}

			entries := log.Entries()
			if len(entries) != 1 {
				t.Fatalf("audit entries = %+v, want one", entries)
			}

			requireDeniedEntry(t, entries[0], self)
		})
	}
}

// errAuditDown reports an audit log that cannot write.
var errAuditDown = errors.New("the audit log does not write")

// failingAudit is an audit.ServerStore whose every write fails.
type failingAudit struct{}

func (failingAudit) AppendServer(context.Context, audit.Entry) (audit.Entry, error) {
	var none audit.Entry

	return none, errAuditDown
}

// TestSupersededSweepDenialReportsAFailedEntry proves that a denied sweep whose
// audit entry cannot be written returns the write error with the denial, so
// the denial is never silent. The sweep still deletes nothing. Layer: the
// sweep. Remove the returned write error of recordSweepDenied and this test
// fails.
func TestSupersededSweepDenialReportsAFailedEntry(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)
	key := readyToSweep(t, f)
	access := stack.SweepAccess{
		Principal:  stacktest.CheckpointSweepPrincipal(t),
		Authorizer: housekeepingtest.NewGrants(),
		Audit:      failingAudit{},
	}

	_, err := sweepServiceWith(t, f, access).SweepSuperseded(t.Context())
	if !errors.Is(err, identity.ErrDenied) || !errors.Is(err, errAuditDown) {
		t.Fatalf("sweep = %v, want the denial and the write error", err)
	}

	requireBlobStored(t, f, key, "after the denied sweep")
}

// requireDeniedEntry checks that e is the denial of the checkpoint sweep and
// names subject, never the installation.
func requireDeniedEntry(t *testing.T, e audit.Entry, subject string) {
	t.Helper()

	if e.Subject != subject || e.Subject == "@server" {
		t.Errorf("entry subject = %q, want %q", e.Subject, subject)
	}

	if e.Outcome != audit.OutcomeDenied {
		t.Errorf("entry outcome = %q, want %q", e.Outcome, audit.OutcomeDenied)
	}

	if e.Action != string(identity.ActionServerSweepCheckpoints) || e.Object != "@server" ||
		e.Namespace != audit.ServerScope {
		t.Errorf("entry = action %q on %q in %q, want %q on @server in @server",
			e.Action, e.Object, e.Namespace, identity.ActionServerSweepCheckpoints)
	}

	if e.PrincipalKind != audit.PrincipalKindService {
		t.Errorf("entry principal kind = %q, want %q", e.PrincipalKind, audit.PrincipalKindService)
	}
}

// TestSupersededSweepRevokeStopsTheSweep proves that the sweep follows the
// stored grant on each run: a revoked grant stops the run with a denial that
// the audit log keeps, and the grant that comes back lets the next run delete
// the blob. The allowed run writes no denial.
func TestSupersededSweepRevokeStopsTheSweep(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)
	key := readyToSweep(t, f)
	self := stacktest.CheckpointSweepPrincipal(t).Subject
	grants := housekeepingtest.Allowing(self, identity.ActionServerSweepCheckpoints)
	log := housekeepingtest.NewAuditLog()
	svc := sweepServiceWith(t, f, sweepAccessOf(t, grants, log))

	grants.Revoke(self, identity.ActionServerSweepCheckpoints, identity.ServerObject())

	if _, err := svc.SweepSuperseded(t.Context()); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("sweep after the revoke: err = %v, want ErrDenied", err)
	}

	requireBlobStored(t, f, key, "after the sweep that the revoke stopped")

	entries := log.Entries()
	if len(entries) != 1 {
		t.Fatalf("audit entries after the revoke = %+v, want one", entries)
	}

	requireDeniedEntry(t, entries[0], self)

	grants.Grant(self, identity.ActionServerSweepCheckpoints, identity.ServerObject())

	res, err := svc.SweepSuperseded(t.Context())
	if err != nil || res.Deleted != 1 {
		t.Fatalf("sweep with the grant back = %+v, %v; want one deleted, nil", res, err)
	}

	requireBlobGone(t, f, key, "after the allowed sweep")

	if got := len(log.Entries()); got != 1 {
		t.Fatalf("audit entries after the allowed sweep = %d, want the one denial only", got)
	}
}

// TestSupersededSweepAsksForItsActionOnTheInstallation proves the action and
// the object of the check, so a grant of another action or object does not
// pass.
func TestSupersededSweepAsksForItsActionOnTheInstallation(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)
	readyToSweep(t, f)

	self := stacktest.CheckpointSweepPrincipal(t).Subject
	grants := housekeepingtest.NewGrants()
	grants.Grant(self, identity.ActionServerSweepCheckpoints, identity.Object{})

	svc := sweepServiceWith(t, f, sweepAccessOf(t, grants, housekeepingtest.NewAuditLog()))

	if _, err := svc.SweepSuperseded(t.Context()); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("sweep with a grant on another object: err = %v, want ErrDenied", err)
	}

	if grants.Asked() != 1 {
		t.Errorf("authorizer asked %d times, want 1", grants.Asked())
	}
}
