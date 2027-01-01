package auditlock

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// HoldLimit is the longest time that a transaction keeps a namespace. PostgreSQL counts
// it from the moment that the write has its place at the head of the queue, and then
// ends the transaction and its connection (transaction_timeout). Nothing of the write
// is stored.
//
// The first queue of the transaction starts the limit and records its end. A later one,
// of another namespace, finds that record and does not start the limit again. The
// attempt deadline of an item key can only end the transaction earlier. A smaller value
// of the database or the role stays, and a larger one does not.
const HoldLimit = 20 * time.Second

// SharedQueueSQL takes the write queue of the namespace $1 next to other shared
// writes, as the query LockNamespaceQueueShared does, but it does not lock the row. A
// fenced write sends it in its first round trip, before it reads the row of the
// namespace FOR SHARE.
//
// PostgreSQL gives a new shared row lock at once, also when a writer waits for the
// exclusive one. So constant shared writes can hold up an exclusive writer until it
// times out. An advisory lock has a queue: a shared request that comes after an
// exclusive one waits behind it. Each write takes the queue before the row, in the form
// of its row lock, so an exclusive writer gets its turn.
//
// A hash that two namespaces share costs a wait and no deadlock. A transaction takes
// the queue of one namespace, or it holds the lock of @server (see Open).
//
// The statement that takes the queue also starts HoldLimit, after the lock. The text of
// the lock is empty, and it is a part of the value, so PostgreSQL cannot start the limit
// before the write has the queue.
const SharedQueueSQL = `WITH held AS MATERIALIZED (
    SELECT pg_advisory_xact_lock_shared(k.key)::text AS lock
    FROM (
        SELECT hashtextextended(NULLIF(current_setting('search_path'), '') || ':namespace write queue:' || $1::text, 0) AS key
    ) AS k
    WHERE k.key IS NOT NULL
)
SELECT (CASE
    WHEN starts_with(current_setting('opendustpan.hold_end', true),
        (extract(epoch FROM transaction_timestamp()) * 1000000)::bigint::text || ':')
    THEN current_setting('opendustpan.hold_end')
    WHEN current_setting('transaction_timeout')::interval > '0'
        AND current_setting('transaction_timeout')::interval <= '20s'
    THEN set_config('opendustpan.hold_end', held.lock
        || (extract(epoch FROM transaction_timestamp()) * 1000000)::bigint::text || ':'
        || (extract(epoch FROM
        transaction_timestamp() + current_setting('transaction_timeout')::interval) * 1000)::bigint::text, true)
    ELSE left(set_config('transaction_timeout',
        held.lock || left(set_config('transaction_timeout', '0', true), 0) || '20s', true), 0)
        || set_config('opendustpan.hold_end',
            held.lock || (extract(epoch FROM transaction_timestamp()) * 1000000)::bigint::text || ':'
                || (extract(epoch FROM clock_timestamp()) * 1000 + 20000)::bigint::text, true)
END)::text AS hold_limit
FROM held`

// ErrNoQueue reports a connection with no search path. The write queue of a namespace
// has no key there.
var ErrNoQueue = errors.New(
	"the connection has no search path, so the write has no place in the queue of its namespace",
)

// ErrNotOpen is the error of an exclusive lock of a namespace in a transaction that
// cannot take it: the transaction has no Open, it already holds a namespace in the
// shared form, or it holds another namespace and not the lock of @server.
var ErrNotOpen = errors.New("the transaction cannot lock this namespace alone")

// Open is a write transaction that began with no lock of a namespace, so it can take
// one alone. Fence, Existing, Namespace and LockShared need it.
//
// A change from the shared form to the exclusive one can deadlock with another write
// that does the same. A write that takes the shared form in its first round trip has only
// its queries, so an exclusive lock in it does not compile. LockShared marks the Open,
// and each exclusive lock after it is refused. The zero value is refused.
type Open struct {
	q     *db.Queries
	state *openState
}

// openState is what the copies of one Open share.
type openState struct {
	first  namespace.Name
	server bool
	shared bool
}

// NewOpen returns the Open of the transaction of q. Only the code that begins a
// transaction calls it, before any statement that locks a namespace.
func NewOpen(q *db.Queries) Open {
	return Open{q: q, state: &openState{first: "", server: false, shared: false}}
}

// Queries returns the queries of the transaction.
func (o Open) Queries() *db.Queries { return o.q }

// WithServerLock records that the transaction holds the advisory lock of the scope
// @server. Such transactions run one after the other. So they can lock more than one
// namespace, in any order, with no deadlock between them.
func (o Open) WithServerLock() Open {
	if o.state != nil {
		o.state.server = true
	}

	return o
}

// lock takes the write queue of ns alone, and then its row FOR UPDATE. It returns the
// failover version of the row, and namespace.ErrNotFound for a missing namespace. The
// transaction then still holds the queue.
func (o Open) lock(ctx context.Context, ns namespace.Name) (int64, error) {
	if err := o.claim(ns); err != nil {
		return 0, err
	}

	if o.state.shared {
		return 0, fmt.Errorf("%w: %q is held in the shared form", ErrNotOpen, ns)
	}

	return lockedVersion(o.q.LockNamespaceQueueExclusive(ctx, ns.String()))
}

// claim records ns as a namespace of the transaction. It refuses the zero value, and a
// second namespace without the lock of @server.
func (o Open) claim(ns namespace.Name) error {
	if o.q == nil || o.state == nil {
		return fmt.Errorf("%w: %q", ErrNotOpen, ns)
	}

	if !o.state.server && o.state.first != "" && o.state.first != ns {
		return fmt.Errorf("%w: %q after %q", ErrNotOpen, ns, o.state.first)
	}

	o.state.first = ns

	return nil
}

// LockShared takes the write queue of ns next to other shared writes, and then its row
// FOR SHARE, for a transaction that does not take them in its first round trip. It
// returns the failover version of the row, and namespace.ErrNotFound for a missing
// namespace. No exclusive lock can follow it in the transaction.
func LockShared(ctx context.Context, open Open, ns namespace.Name) (int64, error) {
	if err := open.claim(ns); err != nil {
		return 0, err
	}

	open.state.shared = true

	return lockedVersion(open.q.LockNamespaceQueueShared(ctx, ns.String()))
}

// Restored locks the row of ns FOR UPDATE for the swap of a restore. It returns
// namespace.ErrNotFound for a missing namespace. It takes no place in the write queue
// and does not start HoldLimit, because a swap can take longer than that limit. No write
// waits for the swap in the queue meanwhile: the installation is in maintenance mode, and
// no other transaction sees the restored rows before the commit.
//
// It refuses an Open without the lock of @server, which each swap takes first. So a
// write of one namespace cannot use it to skip the queue.
func Restored(ctx context.Context, open Open, ns namespace.Name) (Tx, error) {
	var none Tx

	if open.q == nil || open.state == nil || !open.state.server {
		return none, fmt.Errorf("%w: %q without the lock of @server", ErrNotOpen, ns)
	}

	_, err := open.q.LockRestoredNamespace(ctx, ns.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return none, namespace.ErrNotFound
	}

	if err != nil {
		return none, fmt.Errorf("lock the restored namespace %q: %w", ns, err)
	}

	return Tx{q: open.q, ns: ns}, nil
}

// missingVersion is the answer of a queue statement for a namespace that does not exist.
const missingVersion = -1

// lockedVersion reads the answer of a statement that takes the queue and the row. No
// answer means that the statement took no lock.
func lockedVersion(version int64, err error) (int64, error) {
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, ErrNoQueue
	case err != nil:
		return 0, fmt.Errorf("wait in the write queue of the namespace: %w", err)
	case version == missingVersion:
		return 0, namespace.ErrNotFound
	default:
		return version, nil
	}
}
