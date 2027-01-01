package sqlite

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// Durations of the slow swap test. The swap is held until the runner renewed
// the claim slowSwapRenewals times: longer than the whole lease, so the swap
// ends only when the renewals keep the claim. The lease is much longer than
// the time of one renewal on a loaded CI runner under -race, so a slow
// runner does not lose the claim; only a renewal that waits for the swap
// does.
const (
	slowSwapLease    = 15 * time.Second
	slowSwapRenew    = 500 * time.Millisecond
	slowSwapRenewals = int(slowSwapLease/slowSwapRenew) + 4
)

// renewCounter is a durable store that signals done after renewals
// successful renewals of a claim.
type renewCounter struct {
	durable.Store

	renewals int
	count    atomic.Int32
	done     chan struct{}
}

// Extend implements durable.Store.
func (r *renewCounter) Extend(ctx context.Context, c durable.Claim, lease time.Duration) (durable.Claim, error) {
	out, err := r.Store.Extend(ctx, c, lease)
	if err == nil && int(r.count.Add(1)) == r.renewals {
		close(r.done)
	}

	return out, err
}

// openSwapStore opens a store in a new directory of the test.
func openSwapStore(t *testing.T) *Store {
	t.Helper()

	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := s.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	return s
}

// getOperation returns the operation id of ops.
func getOperation(t *testing.T, ops durable.Store, id durable.ID) durable.Operation {
	t.Helper()

	op, err := ops.Get(t.Context(), id)
	if err != nil {
		t.Fatalf("get operation %s: %v", id, err)
	}

	return op
}

// TestSlowRestoreSwapKeepsItsClaim proves that a swap whose first pass of the
// copy of the durable operations and steps runs longer than the lease keeps
// the claim of its restore and runs once. The runner renews the claim while
// the swap is held in the transaction of the first pass, or after it, as the
// restore runner does, with a stop at the first renewal that fails. A renewal
// that waited for a write lock of the live database lost the claim, and the
// swap ran again.
func TestSlowRestoreSwapKeepsItsClaim(t *testing.T) {
	t.Parallel()

	holds := []struct {
		name string
		set  func(s *Store, hold func(ctx context.Context))
	}{
		{"in the first pass", func(s *Store, hold func(ctx context.Context)) { s.swapInFirstPassHook = hold }},
		{"after the first pass", func(s *Store, hold func(ctx context.Context)) { s.swapBeforeLockHook = hold }},
	}

	for _, h := range holds {
		t.Run(h.name, func(t *testing.T) {
			t.Parallel()
			slowSwapKeepsItsClaim(t, h.set)
		})
	}
}

// slowSwapKeepsItsClaim runs one case of TestSlowRestoreSwapKeepsItsClaim:
// set installs the hold in the swap.
func slowSwapKeepsItsClaim(t *testing.T, set func(s *Store, hold func(ctx context.Context))) {
	t.Helper()

	s := openSwapStore(t)
	staged := storetest.StageRestoreArea(t, s)
	ops := s.DurableOperationsPort()

	// The runner takes the operation with its own claim.
	if err := ops.Release(t.Context(), getOperation(t, ops, staged.Swap.Operation).Claim); err != nil {
		t.Fatalf("release the claim of the stage: %v", err)
	}

	var swaps atomic.Int32

	renews := &renewCounter{Store: ops, renewals: slowSwapRenewals, count: atomic.Int32{}, done: make(chan struct{})}

	set(s, func(ctx context.Context) {
		swaps.Add(1)

		select {
		case <-renews.done:
		case <-ctx.Done():
		}
	})

	swap := func(ctx context.Context, sc durable.StepContext) ([]byte, error) {
		_, applyErr := s.ApplyRestoreArea(ctx, sc.Fence, staged.Area, backup.PlainSwap(false))

		return nil, applyErr
	}

	runner, err := durable.NewRunner(durable.RunnerConfig{
		Store: renews,
		Owner: "instance-b",
		Kinds: []durable.KindSpec{
			{
				Kind:       backup.RestoreOperationKind,
				Version:    backup.RestoreOperationVersion,
				MinVersion: backup.RestoreOperationVersion,
				// The stage recorded the enter step, so the runner skips it.
				Steps: []durable.Step{
					{Name: backup.RestoreStepEnterMaintenance, Run: swap},
					{Name: backup.RestoreStepSwap, Run: swap},
				},
				EndStuck: nil,
			},
		},
		Lease:                slowSwapLease,
		RenewEvery:           slowSwapRenew,
		PollEvery:            0,
		MaxAttempts:          1,
		ExpiryLimit:          0,
		DeadlineReleaseLimit: 0,
		Backoff:              durable.Backoff{Base: 0, Max: 0},
		ClaimBackoff:         durable.Backoff{Base: 0, Max: 0},
		WriteTimeout:         0,
		Deferred:             nil,
		StopOnRenewalError:   true,
		Logger:               nil,
		Rand:                 nil,
	})
	if err != nil {
		t.Fatalf("new runner: %v", err)
	}

	if runErr := runner.RunOnce(t.Context()); runErr != nil {
		t.Fatalf("run the restore operation = %v, want nil", runErr)
	}

	got := getOperation(t, ops, staged.Swap.Operation)

	if got.State != durable.StateSucceeded || got.Attempt != 2 || got.Expiries != 0 || got.DeadlineReleases != 0 {
		t.Fatalf("restore operation = %s, attempt %d, expiries %d, deadline releases %d; want succeeded in the "+
			"attempt of the runner with no expiry and no release", got.State, got.Attempt, got.Expiries,
			got.DeadlineReleases)
	}

	if n := swaps.Load(); n != 1 {
		t.Fatalf("swap runs = %d, want 1", n)
	}
}

// durableRows reads the durable operations and steps of the live database of
// s, as text, sorted, without the rows of the operation skip.
func durableRows(ctx context.Context, t *testing.T, s *Store, skip durable.ID) []string {
	t.Helper()

	const query = `SELECT 'op|' || id || '|' || state || '|' || claim_token || '|' || ifnull(claim_expires_at_ms, '') ||
  '|' || hex(input) || '|' || updated_at_ms FROM durable_operations WHERE id <> ?1
UNION ALL
SELECT 'step|' || operation_id || '|' || name || '|' || seq || '|' || hex(result) || '|' || done_at_ms
FROM durable_steps WHERE operation_id <> ?1`

	rows, err := statementOf(query).query(ctx, s.conn, string(skip))
	if err != nil {
		t.Fatalf("read durable rows: %v", err)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			t.Errorf("close durable rows: %v", closeErr)
		}
	}()

	var out []string

	for rows.Next() {
		var row string
		if scanErr := rows.Scan(&row); scanErr != nil {
			t.Fatalf("scan durable row: %v", scanErr)
		}

		out = append(out, row)
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		t.Fatalf("read durable rows: %v", rowsErr)
	}

	slices.Sort(out)

	return out
}

// TestRestoreSwapCopiesTheChangesOfTheFirstPass proves the second pass of the
// copy of the durable operations and steps. The first pass runs before the
// store write lock, so the live rows can change after it: a claim renews, an
// operation ends with its steps, a new operation and a new step land. After
// the swap the live database holds the rows of the live database at the
// lock, in all columns.
func TestRestoreSwapCopiesTheChangesOfTheFirstPass(t *testing.T) {
	t.Parallel()

	s := openSwapStore(t)

	seed := []string{
		`INSERT INTO durable_operations (id, start_key, kind, input, version, state, attempt, last_error,
  claim_owner, claim_token, claim_expires_at_ms, cancel_requested, not_before_ms, created_at_ms, updated_at_ms)
VALUES ('op-gone', 'gone', 'kind-a', x'', 0, 'succeeded', 1, '', NULL, 1, NULL, 0, 0, 0, 0),
  ('op-kept', 'kept', 'kind-a', x'', 0, 'running', 1, '', 'instance-a', 1, 9999999999999, 0, 0, 0, 0)`,
		`INSERT INTO durable_steps (operation_id, name, seq, result, done_at_ms) VALUES
  ('op-gone', 'one', 1, x'', 0), ('op-kept', 'one', 1, x'01', 0)`,
	}

	for _, stmt := range seed {
		if _, err := statementOf(stmt).exec(t.Context(), s.conn); err != nil {
			t.Fatalf("seed the live database: %v", err)
		}
	}

	staged := storetest.StageRestoreArea(t, s)

	changes := []string{
		`UPDATE durable_operations SET claim_token = 2, claim_expires_at_ms = 1 WHERE id = 'op-kept'`,
		`DELETE FROM durable_operations WHERE id = 'op-gone'`,
		`INSERT INTO durable_operations (id, start_key, kind, input, version, state, attempt, last_error,
  claim_owner, claim_token, claim_expires_at_ms, cancel_requested, not_before_ms, created_at_ms, updated_at_ms)
VALUES ('op-new', 'new', 'kind-a', x'02', 0, 'pending', 0, '', NULL, 0, NULL, 0, 0, 0, 0)`,
		`INSERT INTO durable_steps (operation_id, name, seq, result, done_at_ms) VALUES
  ('op-kept', 'two', 2, x'03', 7), ('op-new', 'one', 1, x'', 0)`,
		`UPDATE durable_steps SET result = x'04' WHERE operation_id = 'op-kept' AND name = 'one'`,
	}

	var want []string

	s.swapBeforeLockHook = func(ctx context.Context) {
		for _, stmt := range changes {
			if _, err := statementOf(stmt).exec(ctx, s.conn); err != nil {
				t.Errorf("change the live database after the first pass: %v", err)
			}
		}

		want = durableRows(ctx, t, s, staged.Swap.Operation)
	}

	if _, err := s.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, backup.PlainSwap(false)); err != nil {
		t.Fatalf("swap the restore area: %v", err)
	}

	got := durableRows(t.Context(), t, s, staged.Swap.Operation)

	if !slices.Equal(got, want) || len(want) == 0 {
		t.Fatalf("durable rows after the swap = %q, want the live rows at the lock %q", got, want)
	}
}

// TestRestoreSwapFirstPassRefusesAStaleHolder proves the check of the fence
// before the first pass: a holder that lost its claim does not write the
// staged file, and the swap does not reach the store write lock.
func TestRestoreSwapFirstPassRefusesAStaleHolder(t *testing.T) {
	t.Parallel()

	s := openSwapStore(t)
	staged := storetest.StageRestoreArea(t, s)
	ops := s.DurableOperationsPort()

	if err := ops.Release(t.Context(), getOperation(t, ops, staged.Swap.Operation).Claim); err != nil {
		t.Fatalf("release the claim: %v", err)
	}

	s.swapBeforeLockHook = func(context.Context) {
		t.Error("the first pass ran for a holder that lost its claim")
	}

	_, err := s.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, backup.PlainSwap(false))
	if !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("swap by a stale holder = %v, want ErrClaimLost", err)
	}
}

// TestRestoreSwapRefusesAChangeDuringTheSwap proves the check of the fence
// under the store write lock. The claim changes after the first pass checked
// it: a cancel or a takeover that commits then stops the swap, and the live
// database stays.
func TestRestoreSwapRefusesAChangeDuringTheSwap(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		change func(ctx context.Context, ops *DurableOperations, held durable.Operation) error
		want   error
	}{
		{name: "a cancel", change: cancelSwap, want: durable.ErrCanceled},
		{name: "a takeover", change: takeSwapOver, want: durable.ErrClaimLost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openSwapStore(t)
			staged := storetest.StageRestoreArea(t, s)
			ops := s.DurableOperations()
			held := getOperation(t, ops, staged.Swap.Operation)

			// The staged file does not hold this row, so it is gone after a swap.
			mark := `INSERT INTO settings (scope_id, key, value, updated_at_ms)
  VALUES (?, 'test.live-only', 'true', 0)`
			if _, err := statementOf(mark).exec(t.Context(), s.conn, serverScopeID); err != nil {
				t.Fatalf("mark the live database: %v", err)
			}

			changed := false
			s.swapBeforeLockHook = func(ctx context.Context) {
				changed = true

				if err := tc.change(ctx, ops, held); err != nil {
					t.Errorf("change the claim during the swap: %v", err)
				}
			}

			_, err := s.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, backup.PlainSwap(false))
			if !changed || !errors.Is(err, tc.want) {
				t.Fatalf("swap after the change (made: %v) = %v, want %v", changed, err, tc.want)
			}

			mustNotSwapped(t, s, staged)
		})
	}
}

// cancelSwap cancels the operation of held before its swap step.
func cancelSwap(ctx context.Context, ops *DurableOperations, held durable.Operation) error {
	return ops.CancelBefore(ctx, held.ID, backup.RestoreStepSwap)
}

// takeSwapOver ends the claim of held and claims the operation again.
func takeSwapOver(ctx context.Context, ops *DurableOperations, held durable.Operation) error {
	if err := ops.Release(ctx, held.Claim); err != nil {
		return err
	}

	_, err := ops.Claim(ctx, durable.ClaimRequest{
		Owner: "instance-b", Kinds: []durable.Kind{backup.RestoreOperationKind}, MaxVersions: nil,
		Lease: time.Hour, TakeCanceled: false,
	})

	return err
}

// mustNotSwapped proves that a refused swap of staged changed nothing: the
// live database holds its own row, the staging area stays and no swap step is
// recorded.
func mustNotSwapped(t *testing.T, s *Store, staged storetest.StagedArea) {
	t.Helper()

	var rows int

	count := `SELECT count(*) FROM settings WHERE key = 'test.live-only'`
	if err := statementOf(count).queryRow(t.Context(), s.conn).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("rows that only the live database holds = %d, %v; want 1", rows, err)
	}

	areas, err := s.ListRestoreAreas(t.Context())
	if err != nil || !slices.Contains(areas, staged.Area) {
		t.Fatalf("restore areas = %v, %v; want %s kept", areas, err, staged.Area)
	}

	if _, ok := getOperation(t, s.DurableOperationsPort(), staged.Swap.Operation).Step(backup.RestoreStepSwap); ok {
		t.Fatal("swap step is recorded after a refused swap")
	}
}

// TestOpenFencedStagedMakesNoFile proves that the open of a staged file never
// makes a new file: a holder that opens the path after the rename of a swap
// moved the file gets an error, and the path stays free.
func TestOpenFencedStagedMakesNoFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "dustpan.db.stage-gone")

	conn, err := openFencedStaged(path, refuseWide)
	if err != nil {
		t.Fatalf("open the staged file: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close: %v", closeErr)
		}
	})

	if pingErr := conn.PingContext(t.Context()); pingErr == nil {
		t.Fatal("open of a missing staged file succeeded, want an error")
	}

	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("staged path after the open = %v, want no file", statErr)
	}
}
