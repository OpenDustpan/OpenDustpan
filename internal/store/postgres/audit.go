package postgres

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/store/auditbatch"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

var (
	_ audit.Store               = (*Store)(nil)
	_ audit.MultiAppender       = (*Store)(nil)
	_ audit.ServerStore         = (*Store)(nil)
	_ audit.ConditionalAppender = (*Store)(nil)
	_ audit.NamespaceRecorder   = (*Store)(nil)
)

// Append implements audit.Store: it reads the last hash of the namespace of
// fence and writes the entry in one transaction with the fence check, so the
// appends of one namespace form one sequence. It returns the stored entry
// with its sequence, previous hash and hash.
// An entry records what happened, for example a refusal or a sign-in, so
// this append has no installation state check: maintenance mode must never
// drop it. The change that an entry describes keeps its own check.
func (s *Store) Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if err := e.Validate(); err != nil {
		return audit.Entry{}, err
	}

	if e.Namespace != fence.Namespace {
		return audit.Entry{}, fmt.Errorf("%w: entry names %q, fence names %q",
			audit.ErrInvalidEntry, e.Namespace, fence.Namespace)
	}

	var stored audit.Entry

	txErr := s.inControlFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		var err error

		stored, err = appendAuditEntry(ctx, locked, e)

		return err
	})
	if txErr != nil {
		return audit.Entry{}, txErr
	}

	return stored, nil
}

// AppendAll holds the namespace fence for the entire batch.
func (s *Store) AppendAll(ctx context.Context, fence namespace.Fence, entries []audit.Entry) ([]audit.Entry, error) {
	if fence.Namespace == audit.ServerScope {
		return nil, audit.ErrInvalidEntry
	}
	if err := auditbatch.Validate(fence.Namespace, entries); err != nil {
		return nil, err
	}

	stored := slices.Clone(entries)
	err := s.inControlFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		return auditbatch.Write(ctx, locked, stored, appendAuditEntry)
	})

	return auditbatch.Result(stored, err)
}

// AppendServerAll holds the server audit lock for the entire batch.
func (s *Store) AppendServerAll(ctx context.Context, entries []audit.Entry) ([]audit.Entry, error) {
	if err := auditbatch.Validate(audit.ServerScope, entries); err != nil {
		return nil, err
	}

	stored := slices.Clone(entries)
	err := runServerAuditTx(ctx, s.inControlTx, func(tx serverAuditTx) error {
		return auditbatch.Write(ctx, tx, stored, appendServerEntry)
	})

	return auditbatch.Result(stored, err)
}

// AppendIfNewestDiffers implements audit.ConditionalAppender: it reads the
// newest entry of the action of e in the scope of fence and appends e only
// when differs returns true. It holds the namespace row FOR UPDATE and the
// audit lock of the scope in one transaction. It returns ErrInvalidEntry if e
// fails validation, differs is nil, or e names another namespace than fence,
// namespace.ErrNotFound if the fence names a missing namespace, and
// namespace.ErrFenced if the fence carries a stale failover version.
func (s *Store) AppendIfNewestDiffers(
	ctx context.Context, fence namespace.Fence, e audit.Entry, differs func(newest audit.Entry, found bool) bool,
) (audit.Entry, bool, error) {
	if err := checkFencedEntry(fence, e); err != nil {
		return audit.Entry{}, false, err
	}
	// This is an early return before the transaction opens. The check in
	// appendConditionalAuditEntry is the layer that refuses a nil differs.
	if differs == nil {
		return audit.Entry{}, false, fmt.Errorf("%w: differs is nil", audit.ErrInvalidEntry)
	}

	var (
		stored   audit.Entry
		appended bool
	)

	txErr := s.inControlFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		var err error
		stored, appended, err = appendConditionalAuditEntry(ctx, locked, audit.Conditional{Entry: e, Differs: differs})
		return err
	})
	if txErr != nil {
		return audit.Entry{}, false, txErr
	}

	return stored, appended, nil
}

// AppendServer implements audit.ServerStore: it reads the last hash of
// audit.ServerScope and writes the entry in one transaction, so the appends
// of the scope form one sequence. The transaction takes the advisory lock of
// the scope first, as every transaction that appends an entry of @server
// does, and that lock orders appends that run at the same time.
// An entry records what happened, for example a refusal or a sign-in, so
// this append has no installation state check: maintenance mode must never
// drop it. The change that an entry describes keeps its own check.
func (s *Store) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	if err := validServerEntry(e); err != nil {
		return audit.Entry{}, err
	}

	var stored audit.Entry

	txErr := runServerAuditTx(ctx, s.inControlTx, func(tx serverAuditTx) error {
		var err error

		stored, err = appendServerEntry(ctx, tx, e)

		return err
	})
	if txErr != nil {
		return audit.Entry{}, txErr
	}

	return stored, nil
}

// serverAuditTx holds the queries of a transaction that took the advisory
// lock of the scope @server as its first statement. Only runServerAuditTx
// makes one, so an append of an entry of @server that needs one cannot run
// outside such a transaction.
type serverAuditTx struct {
	q *db.Queries
	// open lets the transaction lock namespaces alone, after the lock of @server.
	open auditlock.Open
}

// onQueries returns fn as a step of a transaction that holds the lock of @server.
func onQueries(fn func(q *db.Queries) error) func(tx serverAuditTx) error {
	return func(tx serverAuditTx) error { return fn(tx.q) }
}

// Queries implements lockedTx.
func (t serverAuditTx) Queries() *db.Queries { return t.q }

// Check implements lockedTx. The transaction orders the entries of the scope
// @server only.
func (t serverAuditTx) Check(scope namespace.Name) error {
	if t.q == nil || scope != audit.ServerScope {
		return fmt.Errorf("%w %q", auditlock.ErrNotLocked, scope)
	}

	return nil
}

// lockedTx is a transaction that holds the lock of the entries of one scope:
// serverAuditTx for the scope @server, and auditlock.Tx for a namespace. Check
// returns auditlock.ErrNotLocked for any other scope. Every insert of an entry
// takes one, so a write that holds no lock cannot append.
type lockedTx interface {
	Queries() *db.Queries
	Check(scope namespace.Name) error
}

// errNoServerAuditLock reports a connection with no search path. The lock of the
// scope @server has no key there.
var errNoServerAuditLock = errors.New("the connection has no search path, so the lock has no key")

// takeServerAuditLock takes the advisory lock of the scope @server. It fails when
// the statement took no lock, so no write continues without it.
func takeServerAuditLock(ctx context.Context, q *db.Queries) error {
	locks, err := q.LockServerAuditScope(ctx)
	if err != nil {
		return fmt.Errorf("lock server audit scope: %w", err)
	}

	if locks != 1 {
		return fmt.Errorf("lock server audit scope: %w", errNoServerAuditLock)
	}

	return nil
}

// runServerAuditTx opens a transaction with run and, as its first statement,
// takes the advisory lock of the scope @server, before fn runs and before
// the transaction writes any other row. run opens a new transaction, for
// example s.inTx, s.inControlTx or s.inMinimumTx, so no caller can take a
// row before the lock. fn receives the locked transaction.
//
// Only this function makes a serverAuditTx. appendServerEntry needs one, so
// an append of an entry of @server that runs without the lock does not
// compile.
func runServerAuditTx(ctx context.Context, run txRunner, fn func(tx serverAuditTx) error) error {
	return openTx(ctx, run, func(open auditlock.Open) error {
		q := open.Queries()

		if err := takeServerAuditLock(ctx, q); err != nil {
			return err
		}

		return fn(serverAuditTx{q: q, open: open.WithServerLock()})
	})
}

// inServerAuditTx runs fn in a write transaction of the store that takes the
// advisory lock of the scope @server first. A writer of an entry of @server
// uses it. A writer that must run on another transaction kind passes its
// runner to runServerAuditTx directly.
func (s *Store) inServerAuditTx(ctx context.Context, fn func(tx serverAuditTx) error) error {
	return runServerAuditTx(ctx, s.inTx, fn)
}

// inServerAuditTxHandle is inServerAuditTx with the driver transaction, for a
// caller that runs statements of its own, such as a savepoint, in it.
func (s *Store) inServerAuditTxHandle(
	ctx context.Context, fn func(tx pgx.Tx, stx serverAuditTx) error,
) error {
	return s.runTxHandle(ctx, func(tx pgx.Tx, q *db.Queries) error {
		if err := takeServerAuditLock(ctx, q); err != nil {
			return err
		}

		return fn(tx, serverAuditTx{q: q, open: auditlock.NewOpen(q).WithServerLock()})
	}, func(tx pgx.Tx) error {
		_, err := readWritable(ctx, tx, readStateSQL, nil, s.binaryVersion)

		return err
	})
}

// inAuditedTx runs fn and appends e in the scope @server in one
// transaction: the change and its audit entry commit together, or neither
// does (ADR 60, fail closed). An entry that fails validation changes
// nothing. The transaction takes the advisory lock of the scope first, so
// the appends form one sequence and no lock order can deadlock.
func (s *Store) inAuditedTx(ctx context.Context, e audit.Entry, fn func(q *db.Queries) error) error {
	return s.inAuditedTxOf(ctx, &e, func(tx serverAuditTx) error { return fn(tx.q) })
}

// inAuditedTxOf is inAuditedTx with an entry that fn may change before the
// append, for example to add changes that only the transaction can read, and
// with the locked transaction that fn can hand to a helper that appends more
// than one entry of @server. It checks the entry again after fn.
func (s *Store) inAuditedTxOf(ctx context.Context, e *audit.Entry, fn func(tx serverAuditTx) error) error {
	return s.inAuditedTxThen(ctx, e, fn, noLastStep)
}

// noLastStep is the last step of a transaction that ends with its audit entry.
func noLastStep(*db.Queries) error { return nil }

// inAuditedTxThen is inAuditedTxOf with a last step. last runs after the append, as the last step
// of the transaction, for example to store the answer of a keyed request.
func (s *Store) inAuditedTxThen(
	ctx context.Context, e *audit.Entry, fn func(tx serverAuditTx) error, last func(q *db.Queries) error,
) error {
	if err := validServerEntry(*e); err != nil {
		return err
	}

	// The lock of the scope @server comes before fn on purpose. It also
	// serializes the writes that count other rows in the same transaction:
	// the delete of a principal checks the last site administrator and the
	// last enabled break-glass account. Under READ COMMITTED, two such
	// writes without it both pass the check. runServerAuditTx takes it as
	// the first statement of the transaction, before fn. Do not move it
	// after fn.
	return runServerAuditTx(ctx, s.inTx, func(tx serverAuditTx) error {
		if err := fn(tx); err != nil {
			return err
		}

		if err := validServerEntry(*e); err != nil {
			return err
		}

		if _, err := appendServerEntry(ctx, tx, *e); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}

		return last(tx.q)
	})
}

// inFencedAuditedTx runs fn and appends e to the chain of the namespace of
// fence in one fenced transaction: the change and its audit entry commit
// together, or neither does (ADR 60, fail closed). An entry that fails
// validation or names another namespace changes nothing. fn may set fields
// of e that only the transaction knows, such as the object ID, before the
// append. The transaction holds the
// namespace row FOR UPDATE, as Append does, so the appends form one sequence.
//
// The checks run in this order: the entry, then its namespace against the
// fence, then the fence in the transaction, then fn, then the append. An
// invalid entry therefore answers audit.ErrInvalidEntry even when the fence is
// stale, and an error of fn (for example an invalid object) never hides a
// stale fence.
func (s *Store) inFencedAuditedTx(
	ctx context.Context, fence namespace.Fence, e *audit.Entry, fn func(q *db.Queries) error,
) error {
	return s.inFencedAuditedTxWith(ctx, fence, e, func(locked auditlock.Tx) error { return fn(locked.Queries()) })
}

// inFencedAuditedTxWith is inFencedAuditedTx for an fn that appends more
// entries: fn gets the transaction that holds the audit lock.
func (s *Store) inFencedAuditedTxWith(
	ctx context.Context, fence namespace.Fence, e *audit.Entry, fn func(locked auditlock.Tx) error,
) error {
	return s.inFencedAuditedTxWithThen(ctx, fence, e, fn, noLastStep)
}

// inFencedAuditedTxWithThen is inFencedAuditedTxWith with a last step. last runs
// after the append, as the last step of the transaction, for example to store
// the answer of a keyed request.
func (s *Store) inFencedAuditedTxWithThen(
	ctx context.Context, fence namespace.Fence, e *audit.Entry,
	fn func(locked auditlock.Tx) error, last func(q *db.Queries) error,
) error {
	if err := checkFencedEntry(fence, *e); err != nil {
		return err
	}

	return s.inFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		if err := fn(locked); err != nil {
			return err
		}

		if _, err := appendAuditEntry(ctx, locked, *e); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}

		return last(locked.Queries())
	})
}

// inLockedFencedAuditedTx is inFencedAuditedTx that takes the advisory lock
// of the scope @server first, then the namespace row of fence. A write that
// must be ordered with the writes of the installation (a grant inside a
// namespace, against the delete of its subject or its role) uses it. No
// transaction takes the lock after a namespace row, so the lock order
// cannot deadlock.
func (s *Store) inLockedFencedAuditedTx(
	ctx context.Context, fence namespace.Fence, e audit.Entry, fn func(q *db.Queries) error,
) error {
	return s.inLockedFencedAuditedTxOf(ctx, fence, &e, fn)
}

// inLockedFencedAuditedTxOf is inLockedFencedAuditedTx with an entry that fn
// may change before the append, as inFencedAuditedTx allows. It takes the same
// locks in the same order and appends the entry that e points to after fn. A
// writer that sets the object ID or the changes inside fn uses it: the value
// form would append the entry as it was before fn.
func (s *Store) inLockedFencedAuditedTxOf(
	ctx context.Context, fence namespace.Fence, e *audit.Entry, fn func(q *db.Queries) error,
) error {
	return s.inLockedFencedAuditedTxThen(ctx, fence, e, fn, noLastStep)
}

// inLockedFencedAuditedTxThen is inLockedFencedAuditedTxOf with a last step.
// last runs after the append, as the last step of the transaction, for example
// to store the answer of a keyed request.
func (s *Store) inLockedFencedAuditedTxThen(
	ctx context.Context, fence namespace.Fence, e *audit.Entry, fn, last func(q *db.Queries) error,
) error {
	return s.inLockedFencedAuditedTxOfEntry(
		ctx,
		fence,
		e,
		fn,
		func(q *db.Queries, _ audit.Entry) error { return last(q) },
	)
}

// inLockedFencedAuditedTxOfEntry is inLockedFencedAuditedTxThen whose last step also gets
// the stored entry, with its hash.
func (s *Store) inLockedFencedAuditedTxOfEntry(
	ctx context.Context, fence namespace.Fence, e *audit.Entry, fn func(q *db.Queries) error,
	last func(q *db.Queries, written audit.Entry) error,
) error {
	return s.inLockedAuditedTx(ctx, fence, e, func(locked auditlock.Tx) error { return fn(locked.Queries()) }, last)
}

// inLockedFencedAuditedTxWith is inLockedFencedAuditedTxOf for an fn that
// appends more entries: fn gets the transaction that holds the audit lock.
func (s *Store) inLockedFencedAuditedTxWith(
	ctx context.Context, fence namespace.Fence, e *audit.Entry, fn func(locked auditlock.Tx) error,
) error {
	return s.inLockedAuditedTx(ctx, fence, e, fn, nil)
}

// inLockedAuditedTx takes the locks of inLockedFencedAuditedTx. It runs fn, appends
// the entry that e points to, and runs then if set.
func (s *Store) inLockedAuditedTx(
	ctx context.Context, fence namespace.Fence, e *audit.Entry,
	fn func(locked auditlock.Tx) error, then func(q *db.Queries, written audit.Entry) error,
) error {
	if err := checkFencedEntry(fence, *e); err != nil {
		return err
	}

	return runServerAuditTx(ctx, s.inTx, func(tx serverAuditTx) error {
		locked, fenceErr := auditlock.Fence(ctx, tx.open, fence)
		if fenceErr != nil {
			return fenceErr
		}

		if err := fn(locked); err != nil {
			return err
		}

		written, entryErr := appendAuditEntry(ctx, locked, *e)
		if entryErr != nil {
			return fmt.Errorf("append audit entry: %w", entryErr)
		}

		if then == nil {
			return nil
		}

		return then(tx.q, written)
	})
}

// checkFencedEntry returns audit.ErrInvalidEntry when e fails validation or
// names another namespace than fence.
func checkFencedEntry(fence namespace.Fence, e audit.Entry) error {
	if err := e.Validate(); err != nil {
		return fmt.Errorf("audit entry: %w", err)
	}

	if e.Namespace != fence.Namespace {
		return fmt.Errorf("%w: entry names %q, fence names %q",
			audit.ErrInvalidEntry, e.Namespace, fence.Namespace)
	}

	return nil
}

// validServerEntry returns audit.ErrInvalidEntry when e fails validation or
// names a scope other than @server.
func validServerEntry(e audit.Entry) error {
	if err := e.Validate(); err != nil {
		return fmt.Errorf("audit entry: %w", err)
	}

	if e.Namespace != audit.ServerScope {
		return fmt.Errorf("%w: entry names %q, want the scope %q",
			audit.ErrInvalidEntry, e.Namespace, audit.ServerScope)
	}

	return nil
}

// appendAuditEntry appends an entry of a namespace: it refuses an entry of
// the scope @server with audit.ErrInvalidEntry and stores nothing. An entry
// of @server goes through appendServerEntry, which needs the locked
// transaction. The refusal is a defense-in-depth layer: the type
// serverAuditTx is the first layer, because only a locked transaction has
// one. This check stays so that a new caller that passes a *db.Queries
// cannot skip the lock.
func appendAuditEntry(ctx context.Context, tx auditlock.Tx, e audit.Entry) (audit.Entry, error) {
	if e.Namespace == audit.ServerScope {
		return audit.Entry{}, fmt.Errorf(
			"%w: an entry of the scope %q goes through appendServerEntry",
			audit.ErrInvalidEntry, audit.ServerScope,
		)
	}

	return appendEntry(ctx, tx, e)
}

// appendServerEntry appends an entry of the scope @server in the locked
// transaction tx. It refuses an entry of another scope with
// audit.ErrInvalidEntry and stores nothing.
func appendServerEntry(ctx context.Context, tx serverAuditTx, e audit.Entry) (audit.Entry, error) {
	if err := validServerEntry(e); err != nil {
		return audit.Entry{}, err
	}

	return appendEntry(ctx, tx, e)
}

// appendAnyEntry appends e in the transaction srv, which holds the lock of
// the audit scope @server, or in locked when srv is nil. A caller that names
// the scope of its entry only at run time passes the lock that it holds. A nil
// srv sends the entry to appendAuditEntry, which refuses an entry of the scope
// @server, so an entry of that scope reaches the log only through the locked
// transaction.
func appendAnyEntry(
	ctx context.Context, locked auditlock.Tx, srv *serverAuditTx, e audit.Entry,
) (audit.Entry, error) {
	if srv == nil {
		return appendAuditEntry(ctx, locked, e)
	}

	return appendServerEntry(ctx, *srv, e)
}

// appendEntry reads the stored chain state and the last entry of the scope
// of e in the same transaction, then inserts e as the next one, with its
// sequence, previous hash and hash. An entry with no ObjectID gets the
// stable ID of the live unit that its Object names. It returns
// auditlock.ErrNotLocked when tx does not hold the lock of the scope.
//
// An append computes the hash (hashLink) only when the chain of its scope is
// open. The chain is open when the stored state is on. No row also counts as
// on. The scope has no entries, or its last entry holds a hash and is not an
// end entry (Action == audit.ActionEndChain). Otherwise the append writes no
// hash (hashNone). An append in a scope whose chain is closed stays unhashed
// until a start entry. The digest of the start entry covers it.
func appendEntry(ctx context.Context, tx lockedTx, e audit.Entry) (audit.Entry, error) {
	if err := tx.Check(e.Namespace); err != nil {
		return audit.Entry{}, fmt.Errorf("append audit entry: %w", err)
	}

	q := tx.Queries()

	rec, err := readChainRecord(ctx, q)
	if err != nil {
		return audit.Entry{}, err
	}

	placed, err := placeAuditEntry(ctx, q, e)
	if err != nil {
		return audit.Entry{}, err
	}

	mode := hashNone
	if rec.State == audit.ChainStateOn && audit.LastAgrees(placed.last, audit.ChainStateOn) {
		mode = hashLink
	}

	return insertPlacedEntry(ctx, q, placed.entry, placed.prevHash, mode)
}

// appendConditionalAuditEntry reads the newest entry of rec.Entry.Action in
// the scope and appends rec.Entry only when rec.Differs returns true. The
// caller holds the audit lock of the scope in a transaction.
func appendConditionalAuditEntry(
	ctx context.Context,
	locked auditlock.Tx,
	rec audit.Conditional,
) (audit.Entry, bool, error) {
	q := locked.Queries()

	var zero audit.Entry
	// Defense in depth: AppendIfNewestDiffers returns early on a nil differs and
	// does not rely on this check. This check stays because it is the only nil
	// check on the two create paths. The rollback cases test it alone.
	if rec.Differs == nil {
		return zero, false, fmt.Errorf("%w: differs is nil", audit.ErrInvalidEntry)
	}

	row, err := q.LastAuditEntryOfAction(ctx, db.LastAuditEntryOfActionParams{
		Namespace: rec.Entry.Namespace.String(),
		Action:    rec.Entry.Action,
	})
	var (
		newest audit.Entry
		found  bool
	)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return zero, false, fmt.Errorf("read last audit entry of action: %w", err)
	default:
		newest, err = fromAuditRow(&row)
		if err != nil {
			return zero, false, err
		}
		found = true
	}

	if !rec.Differs(newest, found) {
		return zero, false, nil
	}

	stored, err := appendAuditEntry(ctx, locked, rec.Entry)
	if err != nil {
		return zero, false, err
	}

	return stored, true, nil
}

// hashMode is how insertAuditEntry hashes an entry: not at all, linked to
// the hash of the entry before it, or as the start of a chain with an empty
// previous hash.
type hashMode int

// Hash modes.
const (
	hashNone hashMode = iota
	hashLink
	hashStart
)

// placedEntry is an entry with the fields that the transaction knows,
// plus the last entry of its scope, or nil when the scope holds none.
type placedEntry struct {
	entry    audit.Entry
	prevHash string
	last     *audit.Entry
}

// placeAuditEntry fills the fields of e that the transaction knows: the
// object ID, the failover version of the namespace, the sequence and a time
// that never goes back along the scope. It answers the entry with those
// fields, the hash of the entry before it, or "" for the first entry of the
// scope, and the last entry of the scope, or nil when the scope holds none.
func placeAuditEntry(ctx context.Context, q *db.Queries, e audit.Entry) (placedEntry, error) {
	if e.ObjectID == "" {
		id, err := auditObjectID(ctx, q, e.Object)
		if err != nil {
			return placedEntry{}, err
		}

		e.ObjectID = id
	}

	fenceVersion, err := auditFenceVersion(ctx, q, e.Namespace)
	if err != nil {
		return placedEntry{}, err
	}

	e.FenceVersion = fenceVersion

	var prevHash string

	var last *audit.Entry

	var seq int64 = 1

	row, err := q.LastAuditEntry(ctx, e.Namespace.String())
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return placedEntry{}, fmt.Errorf("read last audit entry: %w", err)
	default:
		prevHash = row.Hash
		seq = row.Sequence + 1

		// Callers take the time before the transaction, and the sequence
		// comes inside it, so two appends to one scope can commit out of
		// time order. The time never goes back along the sequence of a
		// scope: an entry earlier than the last one takes its time.
		if codec.Millis(e.At) < row.AtMs {
			e.At = codec.FromMillis(row.AtMs)
		}

		stored, err := fromAuditRow(&row)
		if err != nil {
			return placedEntry{}, err
		}
		last = &stored
	}

	e.Sequence = seq

	return placedEntry{entry: e, prevHash: prevHash, last: last}, nil
}

// insertAuditEntry inserts e as the next entry of its scope, hashed as mode
// says. It returns auditlock.ErrNotLocked when tx does not hold the lock of the
// scope.
func insertAuditEntry(
	ctx context.Context, tx lockedTx, e audit.Entry, mode hashMode,
) error {
	if err := tx.Check(e.Namespace); err != nil {
		return fmt.Errorf("insert audit entry: %w", err)
	}

	q := tx.Queries()

	placed, err := placeAuditEntry(ctx, q, e)
	if err != nil {
		return err
	}

	_, err = insertPlacedEntry(ctx, q, placed.entry, placed.prevHash, mode)

	return err
}

// chainEntry returns e with the hashes that mode says.
func chainEntry(e audit.Entry, prevHash string, mode hashMode) audit.Entry {
	e.PrevHash, e.Hash = "", ""

	// With the chain off, the entry holds no hash. A start entry begins a
	// chain with an empty previous hash.
	if mode == hashLink {
		e.PrevHash = prevHash
		e.Hash = audit.ComputeHash(e, prevHash)
	}

	if mode == hashStart {
		e.Hash = audit.ComputeHash(e, "")
	}

	return e
}

// insertPlacedEntry hashes placed as mode says and inserts it as the next
// entry of its scope. placed already holds the sequence and the other fields
// that the transaction knows, and prevHash is the hash of the entry before
// it.
func insertPlacedEntry(
	ctx context.Context, q *db.Queries, e audit.Entry, prevHash string, mode hashMode,
) (audit.Entry, error) {
	if err := auditbatch.CheckInsert(e); err != nil {
		return audit.Entry{}, err
	}

	e, err := nameAuditSubject(ctx, q, e)
	if err != nil {
		return audit.Entry{}, err
	}

	e, err = access.NameEntryPrincipal(e, func(id string) (string, namespace.Name, error) {
		return auditServiceName(ctx, q, id)
	})
	if err != nil {
		return audit.Entry{}, err
	}

	e = chainEntry(e, prevHash, mode)

	// A nil origin writes the empty value in the seven columns.
	origin := e.Origin

	insertErr := q.InsertAuditEntry(ctx, db.InsertAuditEntryParams{
		Namespace:     e.Namespace.String(),
		Sequence:      e.Sequence,
		Subject:       e.Subject,
		IdpSubject:    e.IDPSubject,
		TokenID:       e.TokenID,
		Action:        e.Action,
		Object:        e.Object,
		Version:       e.Version,
		ValuePath:     e.ValuePath,
		AtMs:          e.AtMs(),
		SourceIp:      e.SourceIP,
		UserAgent:     e.UserAgent,
		Channel:       string(e.Channel),
		AgentRun:      origin.Run(),
		AgentSession:  origin.Session(),
		ArgsDigest:    origin.ArgsDigest(),
		BreakGlass:    origin.BreakGlass(),
		DelegationID:  origin.DelegationID(),
		SecretStage:   origin.SecretStage(),
		Tool:          origin.Tool(),
		Kind:          string(e.Kind),
		Outcome:       string(e.Outcome),
		RequestID:     e.RequestID,
		PrevHash:      e.PrevHash,
		Hash:          e.Hash,
		ValueCount:    toInt8(e.ValueCount),
		Changes:       toChangesText(e.Changes),
		ObjectID:      e.ObjectID,
		FenceVersion:  e.FenceVersion,
		PrincipalKind: e.PrincipalKind,
		JobID:         e.JobID,
		Reason:        e.Reason,

		SubjectName:      e.SubjectName(),
		SubjectNamespace: e.SubjectNamespace().String(),
	})
	if insertErr != nil {
		return audit.Entry{}, fmt.Errorf("insert audit entry: %w", insertErr)
	}

	return e, nil
}

// inFencedUpdateTx runs fn in a transaction that first checks fence, holding
// the namespace row FOR UPDATE for the whole transaction. Audit appends use
// it instead of inFencedTx: FOR SHARE lets two appends read the same last
// entry and collide on the sequence, while FOR UPDATE makes the second wait
// until the first commits, so it reads the new last entry. A write that must not
// wait for the writes with no entry uses inSharedAppendTx. A promotion (an
// UPDATE of the namespace row) still waits the same way, so the fence still
// holds.
func (s *Store) inFencedUpdateTx(
	ctx context.Context, fence namespace.Fence, fn func(tx auditlock.Tx) error,
) error {
	return openTx(ctx, s.inTx, func(open auditlock.Open) error {
		tx, err := auditlock.Fence(ctx, open, fence)
		if err != nil {
			return err
		}

		return fn(tx)
	})
}

// inControlFencedUpdateTx runs fn as inFencedUpdateTx does, with no
// installation state check. The audit chain markers of a chain change use it:
// the change holds maintenance mode while it runs.
func (s *Store) inControlFencedUpdateTx(
	ctx context.Context, fence namespace.Fence, fn func(tx auditlock.Tx) error,
) error {
	return openTx(ctx, s.inControlTx, func(open auditlock.Open) error {
		tx, err := auditlock.Fence(ctx, open, fence)
		if err != nil {
			return err
		}

		return fn(tx)
	})
}

// inMinimumFencedUpdateTx runs fn as inControlFencedUpdateTx does, and refuses
// a binary below the minimum binary version of the schema, as inMinimumTx
// does. The chain markers and the sink cursor of a namespace use it: they run
// work, and an old binary must not run it.
func (s *Store) inMinimumFencedUpdateTx(
	ctx context.Context, fence namespace.Fence, fn func(tx auditlock.Tx) error,
) error {
	return openTx(ctx, s.inMinimumTx, func(open auditlock.Open) error {
		tx, err := auditlock.Fence(ctx, open, fence)
		if err != nil {
			return err
		}

		return fn(tx)
	})
}

// nameAuditSubject returns e with the short name and the namespace of its
// subject, as the principal row holds them in the transaction of the append.
// The hash covers them. It replaces each value that the caller set, so no
// caller chooses them. An entry of another subject, or of a subject with no
// row, has none.
func nameAuditSubject(ctx context.Context, q *db.Queries, e audit.Entry) (audit.Entry, error) {
	e = e.WithSubjectName("", "")

	id, ok := strings.CutPrefix(e.Subject, principal.NamespaceSubjectPrefix)
	if !ok {
		return e, nil
	}

	name, ns, err := auditServiceName(ctx, q, id)
	if err != nil {
		return audit.Entry{}, err
	}

	return e.WithSubjectName(name, ns), nil
}

// auditServiceName returns the short name and the namespace of the service
// principal of a namespace with the ID id, as its row holds them in the
// transaction of the append. A deleted principal keeps its name. Each other
// principal, and an ID with no row, has none.
func auditServiceName(ctx context.Context, q *db.Queries, id string) (string, namespace.Name, error) {
	row, err := q.GetAuditSubjectName(ctx, db.GetAuditSubjectNameParams{
		ID: id, Subject: principal.NamespaceSubjectPrefix + id,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}

	if err != nil {
		return "", "", fmt.Errorf("read the name of principal %q: %w", id, err)
	}

	return row.Name, namespace.Name(row.Namespace), nil
}

// auditFenceVersion answers the failover version of the namespace scope in
// q, read in the transaction of the append, so the hash of the entry covers
// the fence it was written under. ServerScope, and a scope without a
// namespace row, answer 0.
func auditFenceVersion(ctx context.Context, q *db.Queries, scope namespace.Name) (int64, error) {
	if scope == audit.ServerScope {
		return 0, nil
	}

	row, err := q.GetNamespace(ctx, scope.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}

	if err != nil {
		return 0, fmt.Errorf("read the failover version of %s: %w", scope, err)
	}

	return row.FailoverVersion, nil
}

// List implements audit.Store: one page of the entries of ns below the
// sequence of the page, newest first. It reads one more row than the page
// holds, so More is known with no second read. A namespace with no entries
// reads as an empty listing.
func (s *Store) List(ctx context.Context, ns namespace.Name, page audit.Page) (audit.Listing, error) {
	// Defense in depth: the HTTP handler checks the page too; this call
	// stays so that no caller of the store can skip the check.
	p, err := page.Normalized()
	if err != nil {
		return audit.Listing{Entries: nil, More: false}, fmt.Errorf("list audit entries: %w", err)
	}

	before := p.Before
	if before == 0 {
		before = math.MaxInt64
	}

	rows, err := s.queries.ListAuditEntriesBefore(ctx, db.ListAuditEntriesBeforeParams{
		Namespace: ns.String(),
		Sequence:  before,
		Limit:     clampInt32(p.Size) + 1,
	})
	if err != nil {
		return audit.Listing{Entries: nil, More: false}, fmt.Errorf("select audit entries: %w", err)
	}

	return auditListing(rows, p.Size)
}

// ListObject implements audit.ObjectLister: one page of the entries of
// objectID in ns below the sequence of the page, newest first. It reads one
// more row than the page holds, as List does.
func (s *Store) ListObject(
	ctx context.Context, ns namespace.Name, objectID string, page audit.Page,
) (audit.Listing, error) {
	// Defense in depth: the HTTP handler checks the object ID too; this check
	// stays so that a new caller of the port cannot skip it.
	if err := audit.CheckObjectID(objectID); err != nil {
		return audit.Listing{Entries: nil, More: false}, fmt.Errorf("list audit entries of an object: %w", err)
	}

	// Defense in depth: the HTTP handler checks the page too; this call
	// stays so that no caller of the store can skip the check.
	p, err := page.Normalized()
	if err != nil {
		return audit.Listing{Entries: nil, More: false}, fmt.Errorf("list audit entries of an object: %w", err)
	}

	before := p.Before
	if before == 0 {
		before = math.MaxInt64
	}

	rows, err := s.queries.ListAuditEntriesOfObjectBefore(ctx, db.ListAuditEntriesOfObjectBeforeParams{
		Namespace: ns.String(),
		ObjectID:  objectID,
		Sequence:  before,
		Limit:     clampInt32(p.Size) + 1,
	})
	if err != nil {
		return audit.Listing{Entries: nil, More: false}, fmt.Errorf("select audit entries of an object: %w", err)
	}

	return auditListing(rows, p.Size)
}

// auditListing makes the page of size entries from rows, which hold one more
// row than the page when more entries exist.
func auditListing(rows []db.AuditEntry, size int) (audit.Listing, error) {
	// The extra row, if any, tells that more entries exist. It never
	// reaches the caller.
	more := len(rows) > size
	entries := make([]audit.Entry, 0, min(len(rows), size))

	for i := range rows {
		if i == size {
			break
		}

		e, err := fromAuditRow(&rows[i])
		if err != nil {
			return audit.Listing{Entries: nil, More: false}, err
		}

		entries = append(entries, e)
	}

	return audit.Listing{Entries: entries, More: more}, nil
}

// Check implements audit.Store: it walks the chain of ns oldest first in
// bounded pages and reports the first entry that does not match: a changed
// field, a broken link, a gap after a deleted entry, or an entry that does
// not fit the timeline of the chain. Each round trip reads at most
// audit.CheckPageSize entries, so a namespace with a large log never grows
// the check without a bound. A namespace with no entries checks as valid.
func (s *Store) Check(ctx context.Context, ns namespace.Name) (audit.CheckResult, error) {
	results, err := s.CheckEach(ctx, []namespace.Name{ns})
	if err != nil {
		return audit.CheckResult{}, err
	}

	if len(results) != 1 {
		return audit.CheckResult{}, fmt.Errorf("check %s: %w", ns, errCheckCount)
	}

	return results[0], nil
}

// CheckEach implements audit.ScopesChecker: it reads the record of the
// chain once and checks each scope, in one snapshot transaction, so a
// change of the log during the check gives no false failure.
func (s *Store) CheckEach(ctx context.Context, scopes []namespace.Name) ([]audit.CheckResult, error) {
	out := make([]audit.CheckResult, 0, len(scopes))

	err := s.inSnapshotTx(ctx, func(q *db.Queries) error {
		rec, err := readChainRecord(ctx, q)
		if err != nil {
			return err
		}

		for _, ns := range scopes {
			result, err := checkScope(ctx, q, ns, rec, (*audit.ChainWalk).Finish)
			if err != nil {
				return err
			}

			out = append(out, result)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// errCheckCount reports a check that answered another count of results
// than of scopes. CheckEach answers one result for each scope.
var errCheckCount = errors.New("the check answered no result")

// checkScope walks the chain of ns in q against the record rec (see
// audit.ChainWalk), from sequence 1, in pages of audit.CheckPageSize. finish
// decides after the last entry whether the scope ends as it must: the check
// of a live log uses audit.ChainWalk.Finish, and the check of a restored log
// uses audit.ChainWalk.FinishRestored.
func checkScope(
	ctx context.Context,
	q chainReader,
	ns namespace.Name,
	rec audit.ChainRecord,
	finish func(*audit.ChainWalk) bool,
) (audit.CheckResult, error) {
	lowest, err := q.MinAuditSequence(ctx, ns.String())
	if err != nil {
		return audit.CheckResult{}, fmt.Errorf("select lowest audit sequence: %w", err)
	}

	// The walk starts at sequence 1, so a row below it would never be
	// checked: it fails the scope.
	if lowest < 1 {
		return audit.CheckResult{Checked: 0, BadSequence: lowest, Unchained: 0, Valid: false}, nil
	}

	start, err := q.LastAuditChainStartSequence(ctx, ns.String())
	if err != nil {
		return audit.CheckResult{}, fmt.Errorf("select audit chain start: %w", err)
	}

	walk := audit.NewChainWalk(audit.ChainScope{Record: rec, Start: start})

	var (
		checked int64
		bad     int64
	)

	err = walkScope(ctx, q, ns, func(row db.AuditEntry) error {
		if bad != 0 {
			return nil
		}

		checked++

		entry, rowErr := fromAuditRow(&row)
		if rowErr != nil {
			return rowErr
		}

		if !walk.StepStored(entry, row.Changes.String) {
			bad = row.Sequence
		}

		return nil
	})
	if err != nil {
		return audit.CheckResult{}, err
	}

	if bad == 0 && !finish(walk) {
		bad = checked
	}

	return audit.CheckResult{Checked: checked, BadSequence: bad, Unchained: walk.Unchained(), Valid: bad == 0}, nil
}

// fromAuditRow converts a row into a domain entry. The namespace reads back
// without validation: it was validated on write and the foreign key holds.
// A NULL value count reads as nil: only a decrypt call stores a count. A
// NULL changes column reads as nil. The changes decode leniently, for
// display: a text that does not decode reads as nil, so a list always
// answers the entry, and only the chain check reports the changed text.
// All seven agent columns empty read as a nil Origin. A row with a partial
// set is refused: the write path validates the origin, so such a row names
// a database that another writer changed by hand.
func fromAuditRow(row *db.AuditEntry) (audit.Entry, error) {
	ns := namespace.Name(row.Namespace)

	changes, err := audit.DecodeChanges(row.Changes.String)
	if err != nil {
		changes = nil
	}

	origin, err := audit.NewOrigin(audit.OriginArgs{
		Run:          row.AgentRun,
		Session:      row.AgentSession,
		Tool:         row.Tool,
		ArgsDigest:   row.ArgsDigest,
		BreakGlass:   row.BreakGlass,
		DelegationID: row.DelegationID,
		SecretStage:  row.SecretStage,
	})
	if err != nil {
		return audit.Entry{}, fmt.Errorf("audit entry at sequence %d: %w", row.Sequence, err)
	}

	return audit.Entry{
		At:            codec.FromMillis(row.AtMs),
		Namespace:     ns,
		Subject:       row.Subject,
		IDPSubject:    row.IdpSubject,
		TokenID:       row.TokenID,
		Action:        row.Action,
		Object:        row.Object,
		Version:       row.Version,
		ValuePath:     row.ValuePath,
		Changes:       changes,
		ValueCount:    fromInt8(row.ValueCount),
		ObjectID:      row.ObjectID,
		SourceIP:      row.SourceIp,
		UserAgent:     row.UserAgent,
		Channel:       audit.Channel(row.Channel),
		Origin:        origin,
		Kind:          audit.Kind(row.Kind),
		Outcome:       audit.Outcome(row.Outcome),
		RequestID:     row.RequestID,
		PrevHash:      row.PrevHash,
		Hash:          row.Hash,
		Sequence:      row.Sequence,
		FenceVersion:  row.FenceVersion,
		PrincipalKind: row.PrincipalKind,
		JobID:         row.JobID,
		Reason:        row.Reason,
	}.WithSubjectName(row.SubjectName, namespace.Name(row.SubjectNamespace)), nil
}

// toInt8 maps a nil count to NULL: only a decrypt call stores a count.
func toInt8(count *int64) pgtype.Int8 {
	if count == nil {
		return pgtype.Int8{Int64: 0, Valid: false}
	}

	return pgtype.Int8{Int64: *count, Valid: true}
}

// fromInt8 maps a NULL count to nil.
func fromInt8(count pgtype.Int8) *int64 {
	if !count.Valid {
		return nil
	}

	out := count.Int64

	return &out
}

// toChangesText maps the changes of an entry to their canonical JSON, and
// no changes to NULL.
func toChangesText(changes []audit.Change) pgtype.Text {
	text := audit.EncodeChanges(changes)

	return pgtype.Text{String: text, Valid: text != ""}
}

// updateServerSetting reads the one row of an installation setting with
// read, calls update with it, and writes the new value with write and the
// audit entry of @server that update returns, in one transaction: both
// commit, or neither. An error of update ends the transaction with no
// change, and updateServerSetting returns it as it is. The transaction
// takes the advisory lock of @server first, as every audited change does.
func updateServerSetting[T any](
	ctx context.Context,
	s *Store,
	read func(*db.Queries) (T, error),
	update func(T) (T, audit.Entry, error),
	write func(*db.Queries, T) error,
) (T, error) {
	var stored T

	err := runServerAuditTx(ctx, s.inTx, func(tx serverAuditTx) error {
		old, err := read(tx.q)
		if err != nil {
			return err
		}

		value, e, err := update(old)
		if err != nil {
			return err
		}

		if err := validServerEntry(e); err != nil {
			return err
		}

		if err := write(tx.q, value); err != nil {
			return err
		}

		if _, err := appendServerEntry(ctx, tx, e); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}

		stored = value

		return nil
	})
	if err != nil {
		var zero T

		return zero, err
	}

	return stored, nil
}
