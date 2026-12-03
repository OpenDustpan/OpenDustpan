package jobstore_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// freezeTx is a jobstore.Tx that answers the read of the active freeze. Only
// ActiveFreeze runs: checkFreeze reads no other row.
type freezeTx struct {
	jobstore.Tx

	id     string
	active bool
	err    error
}

// ActiveFreeze implements jobstore.Tx.
func (f *freezeTx) ActiveFreeze(context.Context, namespace.Name, time.Time) (string, bool, error) {
	return f.id, f.active, f.err
}

// rowsTx is a jobstore.Tx that answers the read of the freeze list with rows.
type rowsTx struct {
	jobstore.Tx

	rows []jobstore.FreezeRow
}

// Freezes implements jobstore.Tx.
func (r *rowsTx) Freezes(
	context.Context, namespace.Name, int64, jobstore.FreezeAfter, int,
) ([]jobstore.FreezeRow, error) {
	return r.rows, nil
}

var errRowsRunnerWrite = errors.New("rowsRunner writes nothing")

// rowsRunner is a jobstore.Runner whose read transaction is a rowsTx.
type rowsRunner struct {
	tx *rowsTx
}

// Write implements jobstore.Runner. The list reads only.
func (rowsRunner) Write(context.Context, namespace.Fence, func(jobstore.Tx) error) error {
	return errRowsRunnerWrite
}

// Read implements jobstore.Runner.
func (r rowsRunner) Read(_ context.Context, fn func(jobstore.Tx) error) error {
	return fn(r.tx)
}

// Logger implements jobstore.Runner: nil, so the store logs nothing.
func (rowsRunner) Logger() *slog.Logger { return nil }

// Layer: the store list. A row with an empty ID is a damaged freeze: no cursor
// can follow it, so the list refuses it and never gives it out. Remove the
// empty-ID check of ListFreezes and this test fails.
func TestListFreezesRefusesARowWithAnEmptyID(t *testing.T) {
	t.Parallel()

	good := jobstore.FreezeRow{
		ID: "frz-1", Namespace: "acme", Reason: "release week", StartsMs: 1, EndsMs: 0, CreatedBy: "bo", EndedBy: "",
	}
	damaged := good
	damaged.ID = ""

	store := jobstore.New(rowsRunner{tx: &rowsTx{Tx: nil, rows: []jobstore.FreezeRow{good, damaged}}},
		idempotency.JobStartRetention())
	page := job.FreezePage{After: job.FreezeCursor{StartsAt: time.Time{}, ID: ""}, Limit: job.MaxFreezePage}

	got, err := store.ListFreezes(t.Context(), "acme", time.Time{}, page)
	if !errors.Is(err, job.ErrFreezeDamaged) || len(got) != 0 {
		t.Fatalf("ListFreezes = %v, %v; want no freeze and ErrFreezeDamaged", got, err)
	}
}

// Layer: the freeze rule of a dispatch. A read of the active freeze that
// fails, such as a damaged freeze row, refuses the dispatch: it never counts
// as "no freeze". Remove the error check of checkFreeze and the damaged case
// dispatches.
func TestCheckFreezeFailsClosed(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatalf("UnitObject = %v", err)
	}

	var j job.Job

	j.Spec.Unit = unit
	now := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name string
		tx   *freezeTx
		want error
	}{
		{"no active freeze", &freezeTx{Tx: nil, id: "", active: false, err: nil}, nil},
		{"an active freeze", &freezeTx{Tx: nil, id: "frz-1", active: true, err: nil}, job.ErrFrozen},
		{
			"a damaged freeze row",
			&freezeTx{Tx: nil, id: "", active: false, err: job.ErrFreezeDamaged},
			job.ErrFreezeDamaged,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := jobstore.CheckJobFreeze(t.Context(), tc.tx, &j, now)
			if tc.want == nil && got != nil || tc.want != nil && !errors.Is(got, tc.want) {
				t.Fatalf("checkFreeze = %v, want %v", got, tc.want)
			}
		})
	}
}
