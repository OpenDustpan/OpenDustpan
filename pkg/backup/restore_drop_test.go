package backup_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
)

func TestDropOldLiveSchemaRetriesOnHeldLock(t *testing.T) {
	t.Parallel()

	setup := newRestoreServiceSetup(t)
	id := backup.MintRestoreID()
	ctx := t.Context()
	setup.live.cleanupErr = backup.ErrRestoreBusy

	if err := setup.service.Start(ctx, id, startRequestOf(setup.id)); err != nil {
		t.Fatalf("start restore: %v", err)
	}

	for attempt := range durable.DefaultMaxAttempts + 1 {
		if err := setup.service.RunOnce(ctx); !errors.Is(err, durable.ErrDeferred) {
			t.Fatalf("attempt %d with old schema locked: got %v, want deferred", attempt+1, err)
		}

		row, err := setup.live.GetRestore(ctx, id)
		if err != nil || row.State != backup.RestoreApplying {
			t.Fatalf("restore while locked: state %q, error %v, want applying", row.State, err)
		}
	}

	setup.live.cleanupErr = nil
	if err := setup.service.RunOnce(ctx); err != nil {
		t.Fatalf("retry after unlock: %v", err)
	}

	row, err := setup.live.GetRestore(ctx, id)
	if err != nil || row.State != backup.RestoreSucceeded {
		t.Fatalf("restore after unlock: state %q, error %v, want succeeded", row.State, err)
	}

	if got := setup.live.counts().applied; got != 1 {
		t.Fatalf("applied %d times, want one swap", got)
	}
}
