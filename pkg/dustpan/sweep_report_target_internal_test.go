package dustpan

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// targetsOnly is a sweep store that answers the read of the targets and nothing
// else. The embedded interface is nil, so a call of any other method panics.
type targetsOnly struct {
	unmanaged.ScanStore

	targets []unmanaged.Target
}

func (s targetsOnly) Targets(context.Context, namespace.Name) ([]unmanaged.Target, error) {
	return s.targets, nil
}

// TestTargetOfMatchesByStableID proves that a sweep reads the scopes of its own
// target. A target that a person deleted and made again with the same name has
// another ID, so a report of the old sweep is not bounded by its scopes.
func TestTargetOfMatchesByStableID(t *testing.T) {
	t.Parallel()

	var again unmanaged.Target

	again.ID, again.Namespace, again.Name = "utg-new", "acme", "aws"

	store := &sweepReportStore{
		blobs: nil, secrets: nil, operations: nil, pools: nil, denials: nil, log: nil,
		scans: targetsOnly{ScanStore: nil, targets: []unmanaged.Target{again}},
	}

	var old unmanaged.Scan

	old.Namespace, old.Target, old.TargetID = "acme", "aws", "utg-old"

	if _, err := store.targetOf(t.Context(), "acme", old); !errors.Is(err, unmanaged.ErrNotFound) {
		t.Fatalf("targetOf for a sweep of a deleted target = %v, want ErrNotFound", err)
	}

	own := old
	own.TargetID = "utg-new"

	got, err := store.targetOf(t.Context(), "acme", own)
	if err != nil || got.ID != "utg-new" {
		t.Fatalf("targetOf for a sweep of the live target = %+v, %v, want utg-new", got, err)
	}
}

// TestTargetOfRefusesASweepWithoutATargetID proves that a sweep with an empty
// or malformed target ID matches no target, also when a target in the store
// has the same ID. The store refuses such rows on its own; this test sends them
// to the service as if the store did not.
func TestTargetOfRefusesASweepWithoutATargetID(t *testing.T) {
	t.Parallel()

	for _, id := range []string{"", "aws", "utg-", "utg-a b"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()

			var target unmanaged.Target

			target.ID, target.Namespace, target.Name = id, "acme", "aws"

			store := &sweepReportStore{
				blobs: nil, secrets: nil, operations: nil, pools: nil, denials: nil, log: nil,
				scans: targetsOnly{ScanStore: nil, targets: []unmanaged.Target{target}},
			}

			var sweep unmanaged.Scan

			sweep.ID, sweep.Namespace, sweep.Target, sweep.TargetID = "scn-1", "acme", "aws", id

			if _, err := store.targetOf(t.Context(), "acme", sweep); !errors.Is(err, unmanaged.ErrNotFound) {
				t.Fatalf("targetOf for the target ID %q = %v, want ErrNotFound", id, err)
			}
		})
	}
}
