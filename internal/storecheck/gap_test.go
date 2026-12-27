package storecheck_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/internal/store/storefault"
	"opendustpan.org/opendustpan/internal/storecheck"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// gapRecords answers each end write as a database that cannot be reached,
// while down is true.
type gapRecords struct {
	*memRecords

	down bool
}

func (g *gapRecords) FinishCheck(
	ctx context.Context, f durable.StepFence, id storecheck.ID, end storecheck.Finish,
) error {
	if g.down {
		return fmt.Errorf("commit: %w", namespace.ErrUnreachable)
	}

	return g.memRecords.FinishCheck(ctx, f, id, end)
}

// TestCheckWaitsOutADatabaseGap proves that a check whose end write cannot
// reach the database defers for more attempts than the runner allows, and
// finishes after the gap.
func TestCheckWaitsOutADatabaseGap(t *testing.T) {
	t.Parallel()

	records := &gapRecords{memRecords: nil, down: true}

	r := newRig(t, func(cfg *storecheck.Config) {
		rows, ok := cfg.Records.(*memRecords)
		if !ok {
			t.Fatalf("records %T, want *memRecords", cfg.Records)
		}

		records.memRecords = rows
		cfg.Records = records
	})
	id := r.start(t, "blobs")

	for attempt := range durable.DefaultMaxAttempts + 1 {
		if err := r.svc.RunOnce(t.Context()); !errors.Is(err, durable.ErrDeferred) {
			t.Fatalf("attempt %d in the gap = %v, want ErrDeferred", attempt+1, err)
		}
	}

	records.down = false

	r.runOne(t)

	if row, report := r.report(t, id); row.State != storecheck.StateSucceeded || report == nil {
		t.Fatalf("check after the gap = %+v, want succeeded with a report", row)
	}
}

// TestStuckCheckEndsFailed proves that a check whose step did not end while its
// process lived ends failed, and that its row names the step.
func TestStuckCheckEndsFailed(t *testing.T) {
	t.Parallel()

	r := newRig(t, func(cfg *storecheck.Config) {
		cfg.Operations = storefault.StuckStore{
			Store: cfg.Operations, Canceler: nil, Stuck: func(durable.Operation) bool { return true },
		}
	})
	id := r.start(t, "blobs")

	r.runOne(t)

	want := durable.StuckStepError{Step: storecheck.StepRun, Expiries: durable.StuckStepLimit}.Error()
	if row, report := r.report(t, id); row.State != storecheck.StateFailed || row.Error != want || report == nil {
		t.Fatalf("stuck check = %+v, want failed with %q and a report", row, want)
	}
}
