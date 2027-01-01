package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// queueForm is one of the two statements that take the write queue and the row.
type queueForm struct {
	take func(ctx context.Context, q *db.Queries, ns namespace.Name) (int64, error)
	name string
	// refused is a row lock that conflicts with the row lock of the form, and with no
	// weaker one.
	refused string
}

func queueForms() []queueForm {
	return []queueForm{
		{
			name: "shared", refused: "FOR NO KEY UPDATE",
			take: func(ctx context.Context, q *db.Queries, ns namespace.Name) (int64, error) {
				return auditlock.LockShared(ctx, auditlock.NewOpen(q), ns)
			},
		},
		{
			name: "exclusive", refused: "FOR KEY SHARE",
			take: func(ctx context.Context, q *db.Queries, ns namespace.Name) (int64, error) {
				return q.LockNamespaceQueueExclusive(ctx, ns.String())
			},
		},
	}
}

// TestQueueStatementLocksTheRow takes each form of the queue, and then asks for a row
// lock that conflicts with it from another transaction.
func TestQueueStatementLocksTheRow(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	f := fx.MakeNamespace(t, "acme")

	for _, form := range queueForms() {
		holder := beginTestTx(t, fx.Store)

		if _, err := form.take(t.Context(), db.New(holder), f.Namespace); err != nil {
			t.Fatalf("the %s form: %v", form.name, err)
		}

		other := beginTestTx(t, fx.Store)
		_, err := other.Exec(t.Context(),
			"SELECT id FROM namespaces WHERE name = $1 "+form.refused+" NOWAIT", f.Namespace.String())

		if !isLockTimeout(err) {
			t.Errorf("row lock %s during the %s form = %v, want SQLSTATE 55P03", form.refused, form.name, err)
		}

		rollbackTestTx(t, other)
		rollbackTestTx(t, holder)
	}
}

// TestQueueOfAMissingNamespace checks that both forms refuse a namespace that does not
// exist.
func TestQueueOfAMissingNamespace(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	tx := beginTestTx(t, fx.Store)

	defer rollbackTestTx(t, tx)

	_, err := auditlock.LockShared(t.Context(), auditlock.NewOpen(db.New(tx)), "missing")
	if !errors.Is(err, namespace.ErrNotFound) {
		t.Errorf("the shared form = %v, want ErrNotFound", err)
	}

	_, err = auditlock.Existing(t.Context(), auditlock.NewOpen(db.New(tx)), "missing")
	if !errors.Is(err, namespace.ErrNotFound) {
		t.Errorf("the exclusive form = %v, want ErrNotFound", err)
	}
}

// TestQueueReadsTheVersionOfAPromotion commits a new failover version while each form
// waits: one time in the queue, and one time at the row only. The form must return the
// new version, so that the fence check refuses the write.
func TestQueueReadsTheVersionOfAPromotion(t *testing.T) {
	t.Parallel()

	// before runs in the transaction of the promotion, before it changes the row.
	places := map[string]func(ctx context.Context, q *db.Queries, ns namespace.Name) error{
		"in the queue": func(ctx context.Context, q *db.Queries, ns namespace.Name) error {
			_, err := q.LockNamespaceQueueExclusive(ctx, ns.String())

			return err
		},
		"at the row": func(context.Context, *db.Queries, namespace.Name) error { return nil },
	}

	for _, form := range queueForms() {
		for place, before := range places {
			t.Run(form.name+" "+place, func(t *testing.T) {
				t.Parallel()

				checkPromotionDuringWait(t, form, before)
			})
		}
	}
}

func checkPromotionDuringWait(
	t *testing.T, form queueForm, before func(ctx context.Context, q *db.Queries, ns namespace.Name) error,
) {
	t.Helper()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	f := fx.MakeNamespace(t, "acme")
	promotion := beginTestTx(t, fx.Store)

	if err := before(t.Context(), db.New(promotion), f.Namespace); err != nil {
		t.Fatalf("the lock of the promotion: %v", err)
	}

	_, err := promotion.Exec(t.Context(),
		"UPDATE namespaces SET failover_version = failover_version + 1 WHERE name = $1", f.Namespace.String())
	if err != nil {
		t.Fatalf("promote: %v", err)
	}

	waiter := beginTestTx(t, fx.Store)

	defer rollbackTestTx(t, waiter)

	pid := waiter.Conn().PgConn().PID()

	type answer struct {
		err     error
		version int64
	}

	got := make(chan answer, 1)

	go func() {
		version, err := form.take(t.Context(), db.New(waiter), f.Namespace)
		got <- answer{err: err, version: version}
	}()

	waitForLockWait(t, fx.Store, pid)

	if err := promotion.Commit(t.Context()); err != nil {
		t.Fatalf("commit the promotion: %v", err)
	}

	if a := <-got; a.err != nil || a.version != f.FailoverVersion+1 {
		t.Errorf("the version after the wait = %d, %v; want %d", a.version, a.err, f.FailoverVersion+1)
	}
}

// waitForLockWait returns when the server process pid waits for a lock.
func waitForLockWait(t *testing.T, s *Store, pid uint32) {
	t.Helper()

	const tries = 1000

	for range tries {
		var waits bool

		err := s.pool.QueryRow(t.Context(),
			"SELECT COALESCE(wait_event_type = 'Lock', false) FROM pg_stat_activity WHERE pid = $1", int64(pid),
		).Scan(&waits)
		if err != nil {
			t.Fatalf("read the wait: %v", err)
		}

		if waits {
			return
		}

		pause(t.Context(), 10*time.Millisecond)
	}

	t.Fatalf("the server process %d does not wait for a lock", pid)
}

func beginTestTx(t *testing.T, s *Store) pgx.Tx {
	t.Helper()

	tx, err := s.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	return tx
}
