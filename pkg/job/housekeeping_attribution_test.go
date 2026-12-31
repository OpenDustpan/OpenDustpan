//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package job_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/principal"
)

// deletingSweepSetup is a sweep case where no row names the two blobs, so a
// run that the authorizer allows deletes both.
func deletingSweepSetup() sweepSetup {
	return sweepSetup{
		names: sweepNames{names: job.ArtifactNames{Plans: nil, Parts: nil, ChunkKeys: nil}, err: nil},
		ahead: sweepAhead, instance: 0, step: 0, wrap: nil, jobs: nil, ops: nil, at: time.Time{}, guard: nil,
		wait: nil,
	}
}

// TestEachSweepIsAttributed checks that the audit entry of a run of the artifact
// sweep and the audit entry of a change of the reconcile name the housekeeping
// principal of their purpose, and never @server. Layer: the housekeeping
// service. Put history.ServerSubject back in the entry and this test fails.
func TestEachSweepIsAttributed(t *testing.T) {
	t.Parallel()

	t.Run("artifact sweep", checkArtifactSweepAttribution)
	t.Run("reconcile", checkReconcileAttribution)
}

func checkArtifactSweepAttribution(t *testing.T) {
	t.Parallel()

	w := newHousekeepingWorld(t, nil)
	r := newSweepRigWith(t, deletingSweepSetup(), principal.Housekeeping(artifactSweepPurpose()), w.authz)

	res, err := r.s.Sweep(t.Context())
	if err != nil || res.Deleted != 2 {
		t.Fatalf("Sweep = %+v, %v; want two deleted blobs", res, err)
	}

	if res.Principal != "housekeeping:artifact-sweep" {
		t.Errorf("run record principal = %q, want housekeeping:artifact-sweep", res.Principal)
	}

	e := r.audit.only(t)
	if e.Subject != "housekeeping:artifact-sweep" || e.Subject == history.ServerSubject {
		t.Errorf("audit subject = %q, want housekeeping:artifact-sweep, not the server", e.Subject)
	}

	if e.Outcome != audit.OutcomeSuccess || e.PrincipalKind != audit.PrincipalKindService {
		t.Errorf("audit entry = %+v, want a successful change of a service principal", e)
	}
}

func checkReconcileAttribution(t *testing.T) {
	t.Parallel()

	w := newHousekeepingWorld(t, nil, "acme")

	store, res, err := reconcileOnce(t, "acme", principal.Housekeeping(reconcilePurpose()), w.authz)
	if err != nil || res.Dispatched != 1 {
		t.Fatalf("Reconcile = %+v, %v; want one dispatch", res, err)
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	if len(store.entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(store.entries))
	}

	if got := store.entries[0].Subject; got != "housekeeping:job-reconcile" || got == history.ServerSubject {
		t.Errorf("audit subject = %q, want housekeeping:job-reconcile, not the server", got)
	}
}
