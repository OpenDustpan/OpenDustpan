package job_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/principal"
)

// requireDeniedSweep checks that a run of the sweep was denied, deleted nothing,
// and wrote one denial entry that names the principal.
func requireDeniedSweep(t *testing.T, r *sweepRig, subject string) {
	t.Helper()

	res, err := r.s.Sweep(t.Context())
	if !errors.Is(err, identity.ErrDenied) || res.Deleted != 0 || res.Jobs != 0 {
		t.Fatalf("Sweep = %+v, %v; want ErrDenied and nothing swept", res, err)
	}

	requireStored(t, r.store, chunkKey, planPart)

	if got := r.store.Calls("Delete"); got != 0 {
		t.Errorf("blob deletes = %d, want 0", got)
	}

	e := r.audit.only(t)
	if e.Outcome != audit.OutcomeDenied || e.Subject != subject {
		t.Errorf("audit entry = %+v, want a denied entry of %q", e, subject)
	}

	action := string(identity.ActionServerSweepArtifacts)
	if !strings.Contains(e.Reason, action) || !strings.Contains(e.Reason, subject) {
		t.Errorf("audit reason = %q, want the principal and the action", e.Reason)
	}

	if res.Principal != subject {
		t.Errorf("run record principal = %q, want %q", res.Principal, subject)
	}
}

// TestSweepJobDenialWritesAnEntry checks that SweepJob, a public entry point
// that does not go through Sweep, refuses a principal with no grant, deletes
// nothing and writes its own denied entry that names the principal and the
// action. Remove the append of SweepJob and this test fails.
func TestSweepJobDenialWritesAnEntry(t *testing.T) {
	t.Parallel()

	sweeper := principal.Housekeeping(artifactSweepPurpose())

	cases := []struct {
		name  string
		authz identity.Authorizer
	}{
		{name: "the grant is revoked", authz: nil},
		{name: "an authorizer that fails", authz: failingAuthorizer{}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			authz := tc.authz
			if authz == nil {
				w := newHousekeepingWorld(t, nil)
				w.revoke(t, identity.ServerObject(), access.RoleHousekeepingArtifactSweep)
				authz = w.authz
			}

			r := newSweepRigWith(t, deletingSweepSetup(), sweeper, authz)

			res, err := r.s.SweepJob(t.Context(), &r.jobs.j)
			if !errors.Is(err, identity.ErrDenied) || res.Deleted != 0 {
				t.Fatalf("SweepJob = %+v, %v; want ErrDenied and nothing deleted", res, err)
			}

			requireStored(t, r.store, chunkKey, planPart)

			e := r.audit.only(t)
			if e.Outcome != audit.OutcomeDenied || e.Subject != sweeper.Subject ||
				!strings.Contains(e.Reason, string(identity.ActionServerSweepArtifacts)) {
				t.Errorf("audit entry = %+v, want a denied entry of %q with the action", e, sweeper.Subject)
			}
		})
	}
}

// TestRevokeStopsOnlyItsSweep checks that the revoke of the grant of the
// artifact sweep stops the artifact sweep and no other purpose: the sweep
// deletes nothing and writes a denial entry, and the reconcile still works with
// its own grant. It also checks the two denial cases of the sweep: no grant, and
// the grant of the role of another purpose. Layer: the housekeeping service.
// Remove the authorize call of Sweep and this test fails.
func TestRevokeStopsOnlyItsSweep(t *testing.T) {
	t.Parallel()

	sweeper := principal.Housekeeping(artifactSweepPurpose())

	t.Run("the grant is held", func(t *testing.T) {
		t.Parallel()

		w := newHousekeepingWorld(t, nil)
		r := newSweepRigWith(t, deletingSweepSetup(), sweeper, w.authz)

		if res, err := r.s.Sweep(t.Context()); err != nil || res.Deleted != 2 {
			t.Fatalf("Sweep = %+v, %v; want two deleted blobs", res, err)
		}
	})

	t.Run("the grant is revoked", func(t *testing.T) {
		t.Parallel()

		w := newHousekeepingWorld(t, nil, "acme")
		w.revoke(t, identity.ServerObject(), access.RoleHousekeepingArtifactSweep)

		requireDeniedSweep(t, newSweepRigWith(t, deletingSweepSetup(), sweeper, w.authz), sweeper.Subject)

		// The reconcile holds its own grant, so the revoke does not stop it.
		store, res, err := reconcileOnce(t, "acme", principal.Housekeeping(reconcilePurpose()), w.authz)
		if err != nil || res.Dispatched != 1 || store.changes() != 1 {
			t.Fatalf("Reconcile = %+v, %v with %d changes; want one dispatch", res, err, store.changes())
		}

		// The retention of history holds its own grant too: it runs as before.
		runRetentionIn(t, w)
	})

	t.Run("the revoke of the reconcile leaves the sweep", func(t *testing.T) {
		t.Parallel()

		w := newHousekeepingWorld(t, nil, "acme")
		w.revoke(t, identity.NamespaceObject("acme"), access.RoleHousekeepingJobReconcile)

		r := newSweepRigWith(t, deletingSweepSetup(), sweeper, w.authz)
		if res, err := r.s.Sweep(t.Context()); err != nil || res.Deleted != 2 {
			t.Fatalf("Sweep = %+v, %v; want two deleted blobs", res, err)
		}
	})

	t.Run("no grant at all", func(t *testing.T) {
		t.Parallel()

		w := newHousekeepingWorld(t, nil)
		nobody := identity.Principal{
			TemporaryAdministrator: false, TemporaryExpiresAt: sweeper.TemporaryExpiresAt,
			Subject: "housekeeping:no-such-purpose", DisplayName: "", Admin: false, TokenID: "",
			TokenExpiresAt: sweeper.TokenExpiresAt, Kind: identity.KindService, Credential: "", JobID: "",
		}

		requireDeniedSweep(t, newSweepRigWith(t, deletingSweepSetup(), nobody, w.authz), nobody.Subject)
	})

	t.Run("the grant of another purpose", func(t *testing.T) {
		t.Parallel()

		w := newHousekeepingWorld(t, nil)
		other, ok := principal.HousekeepingPurposeNamed("blob-sweep")
		if !ok {
			t.Fatal("no housekeeping purpose blob-sweep")
		}

		p := principal.Housekeeping(other)

		requireDeniedSweep(t, newSweepRigWith(t, deletingSweepSetup(), p, w.authz), p.Subject)
	})

	t.Run("an authorizer that fails", func(t *testing.T) {
		t.Parallel()

		requireDeniedSweep(t, newSweepRigWith(t, deletingSweepSetup(), sweeper, failingAuthorizer{}), sweeper.Subject)
	})
}

// errAuditWrite is the failure of the write of an audit entry.
var errAuditWrite = errors.New("audit log is gone")

// TestSweepDenialReportsAFailedAuditEntry checks that a denied sweep, whose
// audit entry cannot be written, returns the denial and the write error, in
// Sweep and in SweepJob, and deletes nothing. Layer: the housekeeping service.
// Remove the returned write error of the denial branch of Sweep or of SweepJob
// and the matching case fails.
func TestSweepDenialReportsAFailedAuditEntry(t *testing.T) {
	t.Parallel()

	sweeper := principal.Housekeeping(artifactSweepPurpose())

	for name, run := range map[string]func(r *sweepRig) (job.ArtifactSweepResult, error){
		"Sweep":    func(r *sweepRig) (job.ArtifactSweepResult, error) { return r.s.Sweep(t.Context()) },
		"SweepJob": func(r *sweepRig) (job.ArtifactSweepResult, error) { return r.s.SweepJob(t.Context(), &r.jobs.j) },
	} {
		r := newSweepRigWith(t, deletingSweepSetup(), sweeper, denyingAuthorizer{})
		r.audit.err = errAuditWrite

		res, err := run(r)
		if !errors.Is(err, identity.ErrDenied) || !errors.Is(err, errAuditWrite) || res.Deleted != 0 {
			t.Errorf("%s = %+v, %v; want the denial and the audit error, nothing deleted", name, res, err)
		}

		requireStored(t, r.store, chunkKey, planPart)
	}
}
