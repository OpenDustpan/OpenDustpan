package sqlite

// The check of the stored lease in completionClaim, alone. Through the
// exported API, endClaim checks the stored lease too, so a black-box test
// cannot show that completionClaim refuses the claim by itself.

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/pkg/durable"
)

// TestCompletionClaimRefusesAnEndedStoredLease claims the operation of a sweep
// with a short lease, waits until the stored lease ends, and then sends a copy
// of the claim with a fresh expiry to completionClaim. The check must refuse it
// with ErrClaimLost. The same call with a live lease must pass, so the refusal
// comes from the stored lease. The test fails when completionClaim does not
// compare the stored lease.
func TestCompletionClaimRefusesAnEndedStoredLease(t *testing.T) {
	t.Parallel()

	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := s.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	const key, lease = "sweep-stored-lease", 100 * time.Millisecond

	ops := s.DurableOperations()

	start := durable.StartRequest{Key: key, Kind: "sweep-stored-lease-test", Version: 0, Input: nil}

	_, _, startErr := ops.Start(t.Context(), start)
	if startErr != nil {
		t.Fatalf("start operation: %v", startErr)
	}

	op, err := ops.Claim(t.Context(), durable.ClaimRequest{
		Owner: "runner-1", Kinds: []durable.Kind{"sweep-stored-lease-test"}, MaxVersions: nil,
		Lease: time.Hour, TakeCanceled: false,
	})
	if err != nil {
		t.Fatalf("claim operation: %v", err)
	}

	completion := func(c durable.Claim) unmanaged.ScanCompletion {
		c.ExpiresAt = c.ExpiresAt.Add(time.Hour)

		return unmanaged.ScanCompletion{
			Namespace: "acme", ID: key, Claim: c, Event: unmanaged.ScanEventUploaded,
			ReportKey: "", Update: unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
		}
	}

	_, _, liveErr := completionClaim(t.Context(), s.queries, completion(op.Claim))
	if liveErr != nil {
		t.Fatalf("completionClaim with a live stored lease = %v, want nil", liveErr)
	}

	releaseErr := ops.Release(t.Context(), op.Claim)
	if releaseErr != nil {
		t.Fatalf("release operation: %v", releaseErr)
	}

	op, err = ops.Claim(t.Context(), durable.ClaimRequest{
		Owner: "runner-1", Kinds: []durable.Kind{"sweep-stored-lease-test"}, MaxVersions: nil,
		Lease: lease, TakeCanceled: false,
	})
	if err != nil {
		t.Fatalf("claim operation again: %v", err)
	}

	timer := time.NewTimer(3 * lease)
	defer timer.Stop()

	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal("the test ended while it waited for the stored lease to end")
	}

	_, _, err = completionClaim(t.Context(), s.queries, completion(op.Claim))
	if !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("completionClaim with an ended stored lease = %v, want ErrClaimLost", err)
	}
}
