package runnertest

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

// sweepLease is the lease of the sweep claims of the case.
const sweepLease = time.Minute

// sweepClaim returns a claim request for the owner that names one sweep kind.
func sweepClaim(owner string, kind durable.Kind) durable.ClaimRequest {
	return durable.ClaimRequest{
		Owner: owner, Kinds: []durable.Kind{kind}, MaxVersions: nil, Lease: sweepLease, TakeCanceled: false,
	}
}

// startSweep starts the operation of the sweep key of kind and returns its ID.
func startSweep(t *testing.T, h Harness, kind durable.Kind, key string) durable.ID {
	t.Helper()

	id, err := h.SweepStarter.StartOperation(t.Context(), kind, key)
	if err != nil {
		t.Fatalf("StartOperation %s: %v", key, err)
	}

	return id
}

// sweepAuditCount returns the number of the audit entries of the namespace
// of the pool of f.
func sweepAuditCount(t *testing.T, f fixture) int {
	t.Helper()

	got, err := f.h.Domain.AuditEntries(t.Context(), f.pool.Namespace)
	if err != nil {
		t.Fatalf("AuditEntries: %v", err)
	}

	return len(got)
}

// testSweepClaimPurposeOrFenceChanges proves that ClaimSweep reads the stored
// purpose of the pool and checks the fence inside its claim: the purpose or
// the fence changed between the read of the caller and the claim, so the
// stored pool runs jobs or the fence moved, and the store claims nothing and
// appends nothing.
func testSweepClaimPurposeOrFenceChanges(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	kind := runner.SweepKind(f.pool.ID)

	// The purpose of a pool never changes through the ports, so the case
	// holds the state that a change leaves behind: a stored pool that runs
	// jobs, while a claim of its sweep kind arrives. The claim transaction
	// reads the stored purpose and refuses the claim.
	startSweep(t, h, kind, "sw-changed")

	before := sweepAuditCount(t, f)

	_, err := h.Sweeps.ClaimSweep(t.Context(), f.pool.ID, sweepClaim("rn-1", kind), f.fence)
	wantErr(t, "ClaimSweep of a pool that runs jobs", err, runner.ErrInvalid)

	if got := sweepAuditCount(t, f); got != before {
		t.Fatalf("audit entries %d after a refused claim, want %d", got, before)
	}

	sweeps, err := h.Pools.CreatePool(
		t.Context(), newPool("acme", "sweep", runner.PurposeSweeps), f.fence, entries(f.fence),
	)
	if err != nil {
		t.Fatalf("CreatePool sweep: %v", err)
	}

	// A claim of the sweep kind of another pool claims nothing of the pool
	// that it names, and an unknown pool is not found.
	_, err = h.Sweeps.ClaimSweep(t.Context(), sweeps.ID, sweepClaim("rn-1", kind), f.fence)
	wantErr(t, "ClaimSweep with the kind of another pool", err, runner.ErrInvalid)

	_, err = h.Sweeps.ClaimSweep(t.Context(), "rp-none", sweepClaim("rn-1", kind), f.fence)
	wantErr(t, "ClaimSweep of an unknown pool", err, runner.ErrNotFound)

	// The fence moved between the read and the claim: a claim under the
	// stale fence claims nothing, and the sweep stays queued for the claim
	// under the fresh fence.
	fresh, err := h.Domain.BumpFence(t.Context(), f.fence)
	if err != nil {
		t.Fatalf("BumpFence: %v", err)
	}

	sweepKind := runner.SweepKind(sweeps.ID)
	wantID := startSweep(t, h, sweepKind, "sw-fenced")

	_, err = h.Sweeps.ClaimSweep(t.Context(), sweeps.ID, sweepClaim("rn-2", sweepKind), f.fence)
	wantErr(t, "ClaimSweep with a stale fence", err, namespace.ErrFenced)

	op, err := h.Sweeps.ClaimSweep(t.Context(), sweeps.ID, sweepClaim("rn-2", sweepKind), fresh)
	if err != nil {
		t.Fatalf("ClaimSweep with the fresh fence: %v", err)
	}

	if op.ID != wantID || op.Key != "sw-fenced" || op.Claim.Owner != "rn-2" || op.Claim.Token == 0 {
		t.Fatalf("ClaimSweep = %+v, want the queued sweep with a claim for rn-2", op)
	}
}
