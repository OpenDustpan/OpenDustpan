package storetest

import (
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/stack"
)

// testPulumiCancelHolds starts the update before the hold so the start guard
// cannot hide a missing guard at cancel.
func testPulumiCancelHolds(t *testing.T, newWorld ChangeHoldFactory) {
	t.Helper()

	for _, h := range holdStates() {
		t.Run("Pulumi cancel/"+h.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			f := newFixture(t, w.Updates)
			u := f.run(t, f.ref, "u1", mutating())
			id := mustStackID(t, f.s, f.ref)
			w.Exec(t, fmt.Sprintf(h.row, id.String(), lostJob))

			ctx := changehold.WithPulumiCancel(t.Context())
			err := f.s.SaveUpdate(ctx, ended(u, stack.StatusCanceled), f.fence)
			if !errors.Is(err, h.want) {
				t.Fatalf("cancel = %v, want %v", err, h.want)
			}
			if h.want != nil {
				checkCancelRefused(t, f, u)
			}
		})
	}

	t.Run("Pulumi cancel/live phase", func(t *testing.T) {
		t.Parallel()

		w := newWorld(t)
		f := newFixture(t, w.Updates)
		u := f.run(t, f.ref, "u1", mutating())
		id := mustStackID(t, f.s, f.ref)
		for _, sql := range liveHoldStatements(id.String(), lostJob, w.EmptyBytes, 1) {
			w.Exec(t, sql)
		}

		ctx := changehold.WithPulumiCancel(t.Context())
		if err := f.s.SaveUpdate(ctx, ended(u, stack.StatusCanceled), f.fence); err != nil {
			t.Fatalf("cancel before the hold opens: %v", err)
		}
	})

	t.Run("Pulumi cancel/journal", func(t *testing.T) {
		t.Parallel()

		testCancelJournalUnderHold(t, newWorld(t))
	})
}

// checkCancelRefused checks that the update keeps its lease and the hold
// affects neither a different stack nor the server's cleanup.
func checkCancelRefused(t *testing.T, f fixture, u stack.Update) {
	t.Helper()

	got, err := f.s.ActiveUpdate(t.Context(), f.ref)
	if err != nil || !sameUpdate(got, u) {
		t.Fatalf("active update after refusal = %s, %v, want the unchanged update", got.ID, err)
	}

	other := f.run(t, f.other(t), "u2", mutating())
	ctx := changehold.WithPulumiCancel(t.Context())
	if err := f.s.SaveUpdate(ctx, ended(other, stack.StatusCanceled), f.fence); err != nil {
		t.Fatalf("cancel another stack: %v", err)
	}

	f.end(t, u, stack.StatusCanceled)
}

// testCancelJournalUnderHold checks the earlier transaction of a cancel,
// which would publish a built checkpoint and remove the journal.
func testCancelJournalUnderHold(t *testing.T, w ChangeHoldWorld) {
	t.Helper()

	f := newFixture(t, w.Updates)
	u := f.runJournaled(t, f.ref, "u1")
	id := mustStackID(t, f.s, f.ref)
	row := journalRow(t, f.s, u, 1, 1)
	if _, err := f.s.PutJournalRow(t.Context(), row, f.fence); err != nil {
		t.Fatalf("journal batch: %v", err)
	}
	w.Exec(t, OpenHoldStatement(id.String()))

	ctx := changehold.WithPulumiCancel(t.Context())
	cp := f.checkpoint(t, u, 0, "{}")
	if _, err := f.s.PutBuiltCheckpoint(ctx, cp, f.fence); !errors.Is(err, changehold.ErrHeld) {
		t.Fatalf("cancel build = %v, want a change hold refusal", err)
	}

	got, err := f.s.JournalBatches(t.Context(), id, u.ID)
	if err != nil || len(got) != 1 || got[0].Key != row.BlobKey {
		t.Fatalf("journal after refusal has %d batches, %v, want the original batch", len(got), err)
	}
}
