package postgres

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/selfservicestore"
	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// pastHoldLimit is a pause that is longer than the limit.
const pastHoldLimit = auditlock.HoldLimit + 2*time.Second

// pause waits for d or for the end of ctx.
func pause(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// stalledWrite is a write that stops after its first change. run gives its queries to
// stall, and returns the error of the write.
type stalledWrite struct {
	run  func(ctx context.Context, s *Store, f namespace.Fence, stall func(q *db.Queries) error) error
	name string
}

func stalledWrites() []stalledWrite {
	return []stalledWrite{
		{name: "shared", run: func(
			ctx context.Context, s *Store, f namespace.Fence, stall func(q *db.Queries) error,
		) error {
			return s.inFencedTx(ctx, f, stall)
		}},
		{name: "shared with an append", run: func(
			ctx context.Context, s *Store, f namespace.Fence, stall func(q *db.Queries) error,
		) error {
			return s.inSharedAppendTx(ctx, f, func(tx auditlock.Tx) error { return stall(tx.Queries()) })
		}},
		{name: "exclusive", run: func(
			ctx context.Context, s *Store, f namespace.Fence, stall func(q *db.Queries) error,
		) error {
			return s.inFencedUpdateTx(ctx, f, func(tx auditlock.Tx) error { return stall(tx.Queries()) })
		}},
		{name: "a job", run: func(
			ctx context.Context, s *Store, f namespace.Fence, stall func(q *db.Queries) error,
		) error {
			return jobRunner{s: s}.Write(ctx, f, func(tx jobstore.Tx) error {
				write, ok := tx.(*jobTx)
				if !ok {
					return fmt.Errorf("%w: %T", errPlain, tx)
				}

				return stall(write.q)
			})
		}},
		{name: "a self-service request", run: func(
			ctx context.Context, s *Store, f namespace.Fence, stall func(q *db.Queries) error,
		) error {
			return selfServiceRunner{s: s, units: nil}.Write(ctx, f, func(tx selfservicestore.RequestTx) error {
				write, ok := tx.(*selfServiceTx)
				if !ok {
					return fmt.Errorf("%w: %T", errPlain, tx)
				}

				return stall(write.q)
			})
		}},
		afterStatement("with a larger value of the operator",
			"SELECT set_config('transaction_timeout', '40s', true)"),
		afterStatement("with a preset end of the hold",
			"SELECT set_config('opendustpan.hold_end', '9999999999999', true)"),
		{name: "with a longer deadline of an item key", run: func(
			ctx context.Context, s *Store, f namespace.Fence, stall func(q *db.Queries) error,
		) error {
			attempt := s.newAttempt(ctx)

			err := s.inFencedTx(ctx, f, func(q *db.Queries) error {
				pause(ctx, 2*time.Second)

				if err := attempt.arm(ctx, q); err != nil {
					return err
				}

				return stall(q)
			})

			return attempt.attemptError(err)
		}},
	}
}

// afterStatement returns an exclusive write that runs before in its transaction, before it
// takes the queue.
func afterStatement(name, before string) stalledWrite {
	return stalledWrite{name: name, run: func(
		ctx context.Context, s *Store, f namespace.Fence, stall func(q *db.Queries) error,
	) error {
		return s.runTxHandle(ctx, func(_ pgx.Tx, q *db.Queries) error {
			if _, err := auditlock.Fence(ctx, auditlock.NewOpen(q), f); err != nil {
				return err
			}

			return stall(q)
		}, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, before); err != nil {
				return fmt.Errorf("run the statement before the queue: %w", err)
			}

			return nil
		})
	}}
}

// TestStalledWriteLeavesTheNamespace lets a write stop while it holds a namespace.
// PostgreSQL ends it at the limit. The caller gets an error that means "try again",
// nothing of the write is stored, the log names the operation, and the next write runs.
//
// Real time: it proves that PostgreSQL ends the transaction.
func TestStalledWriteLeavesTheNamespace(t *testing.T) {
	t.Parallel()

	for _, w := range stalledWrites() {
		t.Run(w.name, func(t *testing.T) {
			t.Parallel()

			checkStalledWrite(t, w)
		})
	}
}

// checkStalledWrite runs w past the limit and checks what stays.
func checkStalledWrite(t *testing.T, w stalledWrite) {
	t.Helper()

	var logs bytes.Buffer

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	f := fx.MakeNamespace(t, "acme")
	fx.logger = slog.New(slog.NewTextHandler(&logs, nil))

	err := w.run(t.Context(), fx.Store, f, func(q *db.Queries) error {
		if err := settle(t.Context(), q, 7); err != nil {
			return err
		}

		pause(t.Context(), pastHoldLimit)

		return settle(t.Context(), q, 8)
	})
	wantTransactionTimeout(t, err)

	// The operation is the first function of the package on the stack. Here it is the
	// test.
	const operation = "operation=postgres.TestStalledWriteLeavesTheNamespace"

	if got := logs.String(); !strings.Contains(got, operation) {
		t.Errorf("the log %q does not hold %q", got, operation)
	}

	var stored int

	err = fx.pool.QueryRow(t.Context(), "SELECT count(*) FROM quota_keys").Scan(&stored)
	if err != nil || stored != 0 {
		t.Errorf("the stalled write left %d rows, %v; want none", stored, err)
	}

	err = fx.inFencedUpdateTx(t.Context(), f, func(tx auditlock.Tx) error {
		return settle(t.Context(), tx.Queries(), 1)
	})
	if err != nil {
		t.Errorf("the next write of the namespace: %v", err)
	}
}

// wantTransactionTimeout fails the test unless err says that the limit ended the write,
// and that the caller can try again.
func wantTransactionTimeout(t *testing.T, err error) {
	t.Helper()

	var failed *storeerr.Error
	if !errors.As(err, &failed) || failed.Class() != storeerr.TransactionTimeout {
		t.Fatalf("the write = %v, want the class %q", err, storeerr.TransactionTimeout)
	}

	if !errors.Is(err, namespace.ErrUnavailable) || errors.Is(err, namespace.ErrUnreachable) {
		t.Errorf("the write = %v, want an error to try again, for a database that answers", err)
	}
}

// settle writes one row in the namespace acme.
func settle(ctx context.Context, q *db.Queries, count int64) error {
	return q.SetQuotaSettled(ctx, db.SetQuotaSettledParams{
		Namespace: "acme", Blueprint: "", Kind: "units", Scope: "hold", SettledCount: count,
	})
}

// TestSecondNamespaceDoesNotStartTheLimitAgain lets a write take a second namespace in
// the middle of its time. The time of both together is the limit of one write.
//
// Real time: it proves that PostgreSQL ends the transaction.
func TestSecondNamespaceDoesNotStartTheLimitAgain(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	first, second := fx.MakeNamespace(t, "acme"), fx.MakeNamespace(t, "beta")

	err := openTx(t.Context(), fx.inTx, func(open auditlock.Open) error {
		open = open.WithServerLock()

		if _, err := auditlock.Fence(t.Context(), open, first); err != nil {
			return err
		}

		pause(t.Context(), pastHoldLimit/2)

		if _, err := auditlock.Fence(t.Context(), open, second); err != nil {
			t.Errorf("the second namespace, inside the limit: %v", err)

			return err
		}

		pause(t.Context(), pastHoldLimit/2)

		return settle(t.Context(), open.Queries(), 1)
	})

	wantTransactionTimeout(t, err)
}

// TestHoldLimitOfATransaction reads the limit that each statement of the queue leaves in
// its transaction. A smaller value of the operator stays, and a larger one does not.
func TestHoldLimitOfATransaction(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	f := fx.MakeNamespace(t, "acme")

	queues := map[string]func(ctx context.Context, tx pgx.Tx) error{
		"the first round trip": func(ctx context.Context, tx pgx.Tx) error {
			_, err := statementOf(auditlock.SharedQueueSQL).exec(ctx, tx, "acme")

			return err
		},
		"the shared form": func(ctx context.Context, tx pgx.Tx) error {
			_, err := auditlock.LockShared(ctx, auditlock.NewOpen(fx.queries.WithTx(tx)), f.Namespace)

			return err
		},
		"the exclusive form": func(ctx context.Context, tx pgx.Tx) error {
			_, err := auditlock.Fence(ctx, auditlock.NewOpen(fx.queries.WithTx(tx)), f)

			return err
		},
	}
	limits := map[string]string{"0": "20s", "1h": "20s", "20001ms": "20s", "15s": "15s", "1500ms": "1500ms"}

	for name, queue := range queues {
		for before, want := range limits {
			got, err := limitAfter(t, fx.Store, before, queue)
			if err != nil || got != want {
				t.Errorf("%s after the value %s leaves the limit %q, %v; want %s", name, before, got, err, want)
			}
		}
	}

	if got := auditlock.HoldLimit.String(); got != "20s" {
		t.Errorf("the limit that the settings show is %s, and the statements set 20s", got)
	}
}

// limitAfter returns the limit of a transaction that starts with the value before and
// then runs queue.
func limitAfter(
	t *testing.T, s *Store, before string, queue func(ctx context.Context, tx pgx.Tx) error,
) (string, error) {
	t.Helper()

	tx, err := s.pool.Begin(t.Context())
	if err != nil {
		return "", fmt.Errorf("begin: %w", err)
	}

	defer rollbackTestTx(t, tx)

	if _, err = tx.Exec(t.Context(), "SELECT set_config('transaction_timeout', $1, true)", before); err != nil {
		return "", fmt.Errorf("set the value before: %w", err)
	}

	if queueErr := queue(t.Context(), tx); queueErr != nil {
		return "", queueErr
	}

	var got string

	err = tx.QueryRow(t.Context(), "SELECT current_setting('transaction_timeout')").Scan(&got)
	if err != nil {
		return "", fmt.Errorf("read the limit: %w", err)
	}

	return got, nil
}

// TestHoldEndStaysInTheTransaction uses one connection for two transactions. Neither the
// limit nor the end of the hold of the first one is in the second one.
func TestHoldEndStaysInTheTransaction(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	f := fx.MakeNamespace(t, "acme")

	conn, err := fx.pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}

	defer conn.Release()

	queues := map[string]func(q *db.Queries) error{
		"shared": func(q *db.Queries) error {
			_, lockErr := auditlock.LockShared(t.Context(), auditlock.NewOpen(q), f.Namespace)

			return lockErr
		},
		"exclusive": func(q *db.Queries) error {
			_, lockErr := auditlock.Fence(t.Context(), auditlock.NewOpen(q), f)

			return lockErr
		},
	}

	for name, queue := range queues {
		err = pgx.BeginFunc(t.Context(), conn, func(tx pgx.Tx) error { return queue(db.New(tx)) })
		if err != nil {
			t.Fatalf("the %s form: %v", name, err)
		}

		var limit, end string

		err = conn.QueryRow(t.Context(), `SELECT current_setting('transaction_timeout'),
			COALESCE(current_setting('opendustpan.hold_end', true), '')`).Scan(&limit, &end)
		if err != nil || limit != "0" || end != "" {
			t.Errorf("after the %s form: limit %q, end %q, %v; want 0 and nothing", name, limit, end, err)
		}
	}
}

// TestSecondQueueKeepsTheEndOfTheHold begins a transaction that waits before its first
// queue. A second queue leaves the end of the hold as the first one recorded it. An end
// that counts from the begin of the transaction would be too early.
func TestSecondQueueKeepsTheEndOfTheHold(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	first, second := fx.MakeNamespace(t, "acme"), fx.MakeNamespace(t, "beta")
	tx := beginTestTx(t, fx.Store)

	defer rollbackTestTx(t, tx)

	pause(t.Context(), 100*time.Millisecond)

	open := auditlock.NewOpen(db.New(tx)).WithServerLock()

	var ends [2]string

	for i, f := range []namespace.Fence{first, second} {
		if _, err := auditlock.Fence(t.Context(), open, f); err != nil {
			t.Fatalf("queue %d: %v", i+1, err)
		}

		err := tx.QueryRow(t.Context(), "SELECT current_setting('opendustpan.hold_end')").Scan(&ends[i])
		if err != nil {
			t.Fatalf("read the end %d: %v", i+1, err)
		}
	}

	if ends[0] == "" || ends[0] != ends[1] {
		t.Errorf("the end after the first queue is %q, after the second one %q", ends[0], ends[1])
	}
}

// TestItemKeyDeadlineIsCapped sets a deadline of one hour with different ends of the hold.
// An end that is far away stands for a clock that went back. An end that another
// transaction recorded, or that is no number, does not count.
func TestItemKeyDeadlineIsCapped(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	start := "(extract(epoch FROM transaction_timestamp()) * 1000000)::bigint::text || ':' || "

	for name, end := range map[string]string{
		"no end":                     "''",
		"a clock that went back":     start + "'9999999999999'",
		"an end with no transaction": "'1'",
		"an end that is no number":   "'garbage:x'",
	} {
		tx := beginTestTx(t, fx.Store)

		if _, err := tx.Exec(t.Context(), "SELECT set_config('opendustpan.hold_end', "+end+", true)"); err != nil {
			t.Fatalf("%s: set the end: %v", name, err)
		}

		got, err := db.New(tx).SetTransactionTimeout(t.Context(), time.Hour.Milliseconds())
		if err != nil || got != auditlock.HoldLimit.Milliseconds() {
			t.Errorf("%s: the deadline = %d ms, %v; want %d", name, got, err, auditlock.HoldLimit.Milliseconds())
		}

		rollbackTestTx(t, tx)
	}
}
