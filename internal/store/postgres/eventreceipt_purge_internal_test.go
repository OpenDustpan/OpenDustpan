package postgres

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
)

// purgePlan is one of the two concurrent purges of the lock order test: the
// bound of the purge and the settings that fix the plan of its statement.
type purgePlan struct {
	name  string
	bound int64
	gucs  []string
}

// purgeRounds is the number of races of the lock order test. One race finds a
// deadlock in some runs only, so the test repeats the race with a new seed.
const purgeRounds = 5

// TestPurgeEventReceiptsTakeRowLocksInOneOrder runs two purges of overlapping
// row sets at the same time. The heap order of the rows is the reverse of
// their time order, and the index on the time follows the time order. One
// transaction scans the index, and the other scans the heap, so a purge that
// locks the rows in scan order locks them in opposite orders and the two
// purges deadlock (SQLSTATE 40P01). The purge locks the rows in heap order
// with an explicit sort, so each purge must succeed with any plan. The test
// has no retry on purpose: a retry would hide a regression of the lock order.
// It repeats the race purgeRounds times, each time with a new seed, and fails
// on the first deadlock.
func TestPurgeEventReceiptsTakeRowLocksInOneOrder(t *testing.T) {
	t.Parallel()

	s := openAt(t, membershipURL(t), "")

	for round := range purgeRounds {
		runPurgeRound(t, s, round)
	}
}

// runPurgeRound seeds the receipts and runs one race of two purges. The seed
// is the number of the round: it sets the number of rows and the prefix of
// the delivery IDs, so that each round has its own data and its own timing.
func runPurgeRound(t *testing.T, s *Store, round int) {
	t.Helper()

	// A step that is prime to the range gives a different size in each round.
	rows := int64(4000 + (round*1237)%2000)

	seedReversedReceipts(t, s, rows, fmt.Sprintf("round-%d-", round))

	// Both purges take every row. The index scan locks the oldest row first
	// and the heap scan locks the newest row first, so the two meet in the
	// middle.
	plans := []purgePlan{
		{name: "index scan", bound: rows + 1, gucs: []string{
			"SET LOCAL enable_seqscan = off", "SET LOCAL enable_bitmapscan = off",
			"SET LOCAL enable_hashjoin = off", "SET LOCAL enable_mergejoin = off", "SET LOCAL enable_tidscan = off",
		}},
		{name: "seq scan", bound: rows + 1, gucs: []string{
			"SET LOCAL enable_indexscan = off", "SET LOCAL enable_bitmapscan = off",
		}},
	}

	txs := make([]pgx.Tx, len(plans))
	for i, p := range plans {
		txs[i] = beginPlanTx(t, s, p)
	}

	// Both purges start when the barrier opens, so that neither one ends
	// before the other one starts.
	start := make(chan struct{})
	errs := make([]error, len(plans))

	var wg sync.WaitGroup

	for i, p := range plans {
		wg.Go(func() {
			<-start

			errs[i] = purgeInTx(t.Context(), txs[i], p)
		})
	}

	close(start)
	wg.Wait()

	for _, err := range errs {
		if err == nil {
			continue
		}

		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
			t.Fatalf("round %d (%d rows): deadlock between the purges: %v", round, rows, err)
		}

		t.Fatalf("round %d (%d rows): concurrent purge: %v", round, rows, err)
	}

	var left int
	if err := s.pool.QueryRow(t.Context(), "SELECT count(*) FROM git_host_event_receipts").Scan(&left); err != nil ||
		left != 0 {
		t.Fatalf("round %d: receipts after both purges = %d, %v; want 0", round, left, err)
	}
}

// seedReversedReceipts inserts rows receipts, the newest first, so that the
// heap order is the reverse of the time order. The time of a receipt is its
// number. The delivery ID of a receipt starts with prefix.
func seedReversedReceipts(t *testing.T, s *Store, rows int64, prefix string) {
	t.Helper()

	_, err := s.pool.Exec(t.Context(), `INSERT INTO git_host_event_receipts
		(kind, delivery_id, body_digest, installation_id, event_kind, repo, review_id, received_at_ms)
		SELECT 'github', $2::text || n, 'digest-' || $2::text || n, '1', 'push', 'acme/web', '', n
		FROM generate_series($1::bigint, 1, -1) AS n`, rows, prefix)
	if err != nil {
		t.Fatalf("seed the receipts: %v", err)
	}

	if _, err = s.pool.Exec(t.Context(), "ANALYZE git_host_event_receipts"); err != nil {
		t.Fatalf("analyze the receipts: %v", err)
	}
}

// beginPlanTx starts a transaction on its own connection with the plan
// settings of p. The test rolls the transaction back at its end.
func beginPlanTx(t *testing.T, s *Store, p purgePlan) pgx.Tx {
	t.Helper()

	tx, err := s.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction of the %s: %v", p.name, err)
	}

	t.Cleanup(func() {
		// The commit ends the transaction, so a closed transaction is not an
		// error here, and the test checks the commit.
		rbErr := tx.Rollback(context.WithoutCancel(t.Context()))
		if rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
			t.Errorf("roll back the transaction of the %s: %v", p.name, rbErr)
		}
	})

	for _, guc := range p.gucs {
		if _, err = tx.Exec(t.Context(), guc); err != nil {
			t.Fatalf("%s for the %s: %v", guc, p.name, err)
		}
	}

	return tx
}

// purgeInTx runs the purge of p in tx and commits tx.
func purgeInTx(ctx context.Context, tx pgx.Tx, p purgePlan) error {
	if _, err := db.New(tx).PurgeGitHostEventReceipts(ctx, p.bound); err != nil {
		return fmt.Errorf("purge with the %s: %w", p.name, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the %s: %w", p.name, err)
	}

	return nil
}
