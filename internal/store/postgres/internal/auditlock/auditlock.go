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

// Tx is a transaction that holds the row of one namespace FOR UPDATE. The zero
// value holds no lock, and Check refuses it.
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

// lockColumn is the column of a SELECT that locks the row of the namespace $1 FOR
// UPDATE and returns its failover version, or NULL for a missing namespace.
const lockColumn = `(SELECT failover_version FROM namespaces WHERE name = $1 FOR UPDATE)`

// FenceWith is Fence for a transaction whose first statement also reads other
// values, so the lock costs no round trip of its own. The function read runs one
// SELECT with the given column for the namespace ns in the transaction of q,
// and returns the value of that column.
func FenceWith(
	ctx context.Context, q *db.Queries, fence namespace.Fence,
	read func(ctx context.Context, column string, ns namespace.Name) (*int64, error),
) (Tx, error) {
	var none Tx

	version, err := read(ctx, lockColumn, fence.Namespace)
	if err != nil {
		return none, err
	}

	if version == nil {
		return none, namespace.ErrNotFound
	}

	if *version != fence.FailoverVersion {
		return none, namespace.ErrFenced
	}

	return Tx{q: q, ns: fence.Namespace}, nil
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
