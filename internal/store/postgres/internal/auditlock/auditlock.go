// Package auditlock takes the lock that orders the audit entries of a namespace
// on PostgreSQL, and gives the transaction that holds it.
//
// An append reads the last entry of the namespace and adds one to its sequence.
// Two appends at the same time would take one sequence. So an append needs a Tx,
// and only a function of this package that takes the lock makes one.
package auditlock

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ErrNotLocked is the error of an append with a Tx that does not hold the lock of
// the namespace of its entry.
var ErrNotLocked = errors.New("the transaction does not hold the audit lock of the namespace")

// Tx is a transaction that orders its appends to one namespace. It holds the row of
// the namespace FOR UPDATE, or the advisory lock of orderSQL and the row FOR SHARE.
// Two of them cannot be open for one namespace at the same time: the two row locks
// exclude each other, and so do two advisory locks. The zero value holds no lock, and
// Check refuses it.
type Tx struct {
	q  *db.Queries
	ns namespace.Name
}

// Queries returns the queries of the transaction.
func (t Tx) Queries() *db.Queries { return t.q }

// Check returns ErrNotLocked when t does not hold the lock of ns.
func (t Tx) Check(ns namespace.Name) error {
	if t.q == nil || t.ns != ns {
		return fmt.Errorf("%w %q", ErrNotLocked, ns)
	}

	return nil
}

// Fence locks the row of the namespace of fence. It returns
// namespace.ErrNotFound for a missing namespace and namespace.ErrFenced for
// another failover version. A write takes this lock before it reads or locks
// another row of the namespace. A shared lock that becomes exclusive later can
// deadlock with another write that does the same.
func Fence(ctx context.Context, q *db.Queries, fence namespace.Fence) (Tx, error) {
	var none Tx

	version, err := q.GetFailoverVersionForUpdate(ctx, fence.Namespace.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return none, namespace.ErrNotFound
	}

	if err != nil {
		return none, fmt.Errorf("read failover version: %w", err)
	}

	if version != fence.FailoverVersion {
		return none, namespace.ErrFenced
	}

	return Tx{q: q, ns: fence.Namespace}, nil
}

// orderSQL takes the advisory lock that orders the appends of the transactions that
// hold the row of the namespace $1 FOR SHARE. PostgreSQL gives a new shared row lock
// at once, also when a writer waits for the exclusive one, so constant shared writes
// can hold up an exclusive writer without end. The advisory lock has a queue, and a
// write that appends nothing does not take it.
//
// The lock comes before the row of the namespace. So only the append at the head of
// the queue holds the row. In the other order, each append in the queue holds the row
// FOR SHARE, and a steady queue holds up each exclusive writer and a promotion. An
// exclusive writer never takes this lock, so the two cannot deadlock.
//
// The key holds the search path, as the key of the scope @server does. An empty path
// gives no key and no row, and the caller refuses the write.
const orderSQL = `SELECT pg_advisory_xact_lock(k.key)
FROM (
    SELECT hashtextextended(NULLIF(current_setting('search_path'), '') || ':namespace audit scope:' || $1::text, 0) AS key
) AS k
WHERE k.key IS NOT NULL`

// Shared returns the Tx of a transaction that holds the lock of orderSQL and the row
// of the namespace of fence FOR SHARE. The function lock takes both for ns, in this
// order, with order as the statement of the first one. It fails when that statement
// gives no row. It returns the failover version of the row, or nil for a missing
// namespace.
func Shared(
	ctx context.Context, tx pgx.Tx, fence namespace.Fence,
	lock func(ctx context.Context, tx pgx.Tx, ns namespace.Name, order string) (*int64, error),
) (Tx, error) {
	var none Tx

	version, err := lock(ctx, tx, fence.Namespace, orderSQL)
	if err != nil {
		return none, err
	}

	if version == nil {
		return none, namespace.ErrNotFound
	}

	if *version != fence.FailoverVersion {
		return none, namespace.ErrFenced
	}

	return Tx{q: db.New(tx), ns: fence.Namespace}, nil
}

// Existing locks the row of the namespace ns and compares no version, for a
// write that has no fence of ns. It returns namespace.ErrNotFound for a missing
// namespace.
func Existing(ctx context.Context, q *db.Queries, ns namespace.Name) (Tx, error) {
	var none Tx

	_, err := q.GetFailoverVersionForUpdate(ctx, ns.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return none, namespace.ErrNotFound
	}

	if err != nil {
		return none, fmt.Errorf("read failover version of %q: %w", ns, err)
	}

	return Tx{q: q, ns: ns}, nil
}

// Namespace is Existing for a write whose caller checks the fence itself. A
// missing row is not an error: an audit log can stay after its namespace.
func Namespace(ctx context.Context, q *db.Queries, ns namespace.Name) (Tx, error) {
	tx, err := Existing(ctx, q, ns)
	if errors.Is(err, namespace.ErrNotFound) {
		return Tx{q: q, ns: ns}, nil
	}

	return tx, err
}
