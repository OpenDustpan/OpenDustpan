package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/durable"
)

var _ durable.Store = (*DurableOperations)(nil)

// A restore cancels through the guard of its swap step, so the store must
// have it.
var _ durable.StepCanceler = (*DurableOperations)(nil)

// DurableOperations is the store of durable operations on the database of a
// Store. It implements durable.Store. It shares the connection, the lock of
// the restore swap and the step transaction bound of its Store.
type DurableOperations struct {
	store *Store
}

// DurableOperations returns the store of durable operations on s.
func (s *Store) DurableOperations() *DurableOperations {
	return &DurableOperations{store: s}
}

// DurableOperationsPort answers the durable operations as the port, for
// store agnostic discovery. Direct callers use DurableOperations.
//
//nolint:ireturn // Store-agnostic discovery takes the port.
func (s *Store) DurableOperationsPort() durable.Store {
	return s.DurableOperations()
}

// DefaultStepTransactionBound is the longest time that a transaction which
// records a step of a durable operation can stay open. SQLite allows one
// writer at a time, so a step transaction that stalls blocks every writer of
// the database. At the bound the transaction rolls back and releases the
// write lock. The bound is below the busy timeout of the store (10 s), so a
// writer that waits for a stalled step gets the lock before its own wait
// ends.
const DefaultStepTransactionBound = 5 * time.Second

// durableIDPrefix prefixes every operation ID that the store mints.
const durableIDPrefix = "op-"

// errUnknownDurableState reports an operation row whose state the store does
// not know.
var errUnknownDurableState = errors.New("durable operation row has an unknown state")

// durableColumns selects every column of durable_operations, in the order of
// db.DurableOperation.
const durableColumns = `SELECT id, start_key, kind, input, version, state, attempt, expiries, living_expiries, deadline_releases, failures, ` +
	`last_error, claim_owner, claim_token, claim_expires_at_ms, cancel_requested, cancel_requested_at_ms, not_before_ms, created_at_ms, ` +
	`updated_at_ms, required_labels, avoid_owners, avoid_until_ms`

// ErrStepTransactionBound reports a step transaction that stayed open past
// the bound of the store and rolled back. The write of the step changed
// nothing.
var ErrStepTransactionBound = errors.New("step transaction passed its time bound and rolled back")

// WithStepTransactionBound sets the bound of a step transaction. A value
// that is not positive keeps DefaultStepTransactionBound.
func WithStepTransactionBound(bound time.Duration) Option {
	return func(s *Store) {
		if bound > 0 {
			s.stepTxBound = bound
		}
	}
}

// SubscribeStarts reports starts committed through this store handle.
func (o *DurableOperations) SubscribeStarts(kinds []durable.Kind) (<-chan struct{}, func()) {
	return o.store.starts.Subscribe(kinds)
}

// Start implements durable.Store.
func (o *DurableOperations) Start(ctx context.Context, req durable.StartRequest) (durable.Operation, bool, error) {
	s := o.store

	if err := req.Validate(); err != nil {
		return durable.Operation{}, false, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	var (
		op      durable.Operation
		created bool
	)

	err := s.inMinimumTx(ctx, func(q *db.Queries) error {
		var startErr error

		op, created, startErr = startDurable(ctx, q, req)

		return startErr
	})
	if err != nil {
		return durable.Operation{}, false, err
	}

	if created {
		s.starts.Publish(req.Kind)
	}

	return op, created, nil
}

// Get implements durable.Store.
func (o *DurableOperations) Get(ctx context.Context, id durable.ID) (durable.Operation, error) {
	s := o.store

	s.mu.RLock()
	defer s.mu.RUnlock()

	var op durable.Operation

	err := s.inReadTx(ctx, func(q *db.Queries) error {
		row, err := q.GetDurableOperation(ctx, string(id))
		if errors.Is(err, sql.ErrNoRows) {
			return durable.ErrNotFound
		}

		if err != nil {
			return fmt.Errorf("read durable operation: %w", err)
		}

		op, err = loadDurable(ctx, q, row)

		return err
	})
	if err != nil {
		return durable.Operation{}, err
	}

	return op, nil
}

// List implements durable.Store.
func (o *DurableOperations) List(ctx context.Context, f durable.Filter) ([]durable.Operation, error) {
	s := o.store

	query, args := durableListQuery(f)

	s.mu.RLock()
	defer s.mu.RUnlock()

	tx, err := s.conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelDefault, ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin read transaction: %w", err)
	}

	out, err := listDurable(ctx, tx, query, args)
	if err != nil {
		return nil, errors.Join(err, rollback(tx))
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit read transaction: %w", err)
	}

	return out, nil
}

// listDurable runs the list query in tx and loads the steps of each
// operation in the same transaction, so the list is one snapshot.
func listDurable(ctx context.Context, tx *sql.Tx, query string, args []any) ([]durable.Operation, error) {
	found, err := queryDurableRows(ctx, tx, query, args)
	if err != nil {
		return nil, err
	}

	q := db.New(tx)
	out := make([]durable.Operation, 0, len(found))

	for i := range found {
		op, err := loadDurable(ctx, q, found[i])
		if err != nil {
			return nil, err
		}

		out = append(out, op)
	}

	return out, nil
}

// durableListQuery builds the list query of f: the kind and the states that
// f names, oldest first, with the limit of f.
func durableListQuery(f durable.Filter) (string, []any) {
	var (
		where []string
		args  []any
	)

	if f.Kind != "" {
		where = append(where, "kind = ?")
		args = append(args, string(f.Kind))
	}

	if len(f.States) > 0 {
		marks := make([]string, len(f.States))
		for i, state := range f.States {
			marks[i] = "?"
			args = append(args, string(state))
		}

		where = append(where, "state IN ("+strings.Join(marks, ", ")+")")
	}

	query := durableColumns + " FROM durable_operations"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}

	query += " ORDER BY created_at_ms, id"

	if f.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, f.Limit)
	}

	return query, args
}

// CountClaimable implements durable.Store.
func (o *DurableOperations) CountClaimable(ctx context.Context, req durable.ClaimRequest, limit int) (int64, error) {
	if err := req.Validate(); err != nil {
		return 0, err
	}
	if limit < 1 {
		return 0, fmt.Errorf("%w: count limit %d is below 1", durable.ErrInvalid, limit)
	}
	labels, err := encodeLabels(req.Labels())
	if err != nil {
		return 0, err
	}

	s := o.store
	s.mu.RLock()
	defer s.mu.RUnlock()
	now, err := storeNow(ctx, db.New(s.conn))
	if err != nil {
		return 0, err
	}

	query, args := durableCountQuery(req, now, labels, limit)
	var n int64
	if err = statementOf(query).queryRow(ctx, s.conn, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count claim candidates: %w", err)
	}
	return n, nil
}

// Claim implements durable.Store. It runs in one IMMEDIATE transaction, so
// of several concurrent claims of one operation only one sees it due.
func (o *DurableOperations) Claim(ctx context.Context, req durable.ClaimRequest) (durable.Operation, error) {
	s := o.store

	if err := req.Validate(); err != nil {
		return durable.Operation{}, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	var (
		claimed durable.Operation
		found   bool
	)

	// The transaction commits also when no operation is due, so the
	// operations that claimNext ended canceled stay ended.
	err := s.inWriteTx(ctx, func(tx *sql.Tx, q *db.Queries) error {
		var claimErr error

		claimed, found, claimErr = claimNext(ctx, tx, q, req)

		return claimErr
	})
	if err != nil {
		return durable.Operation{}, err
	}

	if !found {
		return durable.Operation{}, durable.ErrNoWork
	}

	return claimed, nil
}

// claimNext claims the oldest operation that req allows and that can run
// now, in the transaction of tx, and reports false when no operation is due.
// It ends canceled each expired operation with a requested cancel that it
// finds first, unless req.TakeCanceled is true.
func claimNext(
	ctx context.Context,
	tx *sql.Tx,
	q *db.Queries,
	req durable.ClaimRequest,
) (durable.Operation, bool, error) {
	now, err := storeNow(ctx, q)
	if err != nil {
		return durable.Operation{}, false, err
	}

	labels, err := encodeLabels(req.Labels())
	if err != nil {
		return durable.Operation{}, false, err
	}

	query, args := durableClaimQuery(req, now, labels)

	for {
		rows, err := queryDurableRows(ctx, tx, query, args)
		if err != nil {
			return durable.Operation{}, false, fmt.Errorf("find durable operation to claim: %w", err)
		}

		if len(rows) == 0 {
			var none durable.Operation

			return none, false, nil
		}

		row := rows[0]

		if row.State == string(durable.StateRunning) && row.CancelRequested && !req.TakeCanceled {
			// The holder of a canceled operation stopped before its end:
			// the claim ends the operation canceled, unless req takes it.
			if writeErr := writeDurable(ctx, q, endCanceled(row, now)); writeErr != nil {
				return durable.Operation{}, false, writeErr
			}

			continue
		}

		op, claimErr := claimDue(ctx, q, row, req, now)

		return op, claimErr == nil, claimErr
	}
}

// claimDue claims the due operation row for req, and counts the expiry of the
// claim that it takes over.
func claimDue(
	ctx context.Context, q *db.Queries, row db.DurableOperation, req durable.ClaimRequest, now int64,
) (durable.Operation, error) {
	row, err := countExpiry(ctx, q, row)
	if err != nil {
		return durable.Operation{}, err
	}

	row = takeClaim(row, req, now)

	if err := writeDurable(ctx, q, row); err != nil {
		return durable.Operation{}, err
	}

	return loadDurable(ctx, q, row)
}

// claimStarted claims the pending operation id that the transaction of q
// started, for claim, as takeClaim claims an operation for a ClaimRequest.
// It returns durable.ErrClaimLost when the operation is not pending.
func claimStarted(
	ctx context.Context,
	q *db.Queries,
	id durable.ID,
	claim durable.StartClaim,
) (durable.Operation, error) {
	row, err := q.GetDurableOperation(ctx, string(id))
	if err != nil {
		return durable.Operation{}, fmt.Errorf("read the started durable operation: %w", err)
	}

	// The start created the operation in this transaction, so it is pending.
	if row.State != string(durable.StatePending) {
		return durable.Operation{}, fmt.Errorf("claim the started durable operation %s: %w", id, durable.ErrClaimLost)
	}

	now, err := storeNow(ctx, q)
	if err != nil {
		return durable.Operation{}, err
	}

	row = takeClaim(row, durable.ClaimRequest{
		Owner: claim.Owner, Kinds: nil, MaxVersions: nil, Lease: claim.Lease, TakeCanceled: false,
	}, now)

	if err := writeDurable(ctx, q, row); err != nil {
		return durable.Operation{}, err
	}

	return loadDurable(ctx, q, row)
}

// countExpiry returns the due operation row with the expiry of its claim
// counted, and keeps the expired claim when its holder stopped. A running operation is due
// only when its claim expired: its holder stopped without an end write. The
// expiry is a living one when the holder wrote a heartbeat after it: that
// instance lived through a gap, or its step did not end. A row with no owner
// has a holder that stopped.
func countExpiry(ctx context.Context, q *db.Queries, row db.DurableOperation) (db.DurableOperation, error) {
	if row.State != string(durable.StateRunning) {
		return row, nil
	}

	alive, err := q.CountDurableHeartbeatAfter(ctx, db.CountDurableHeartbeatAfterParams{
		Owner: row.ClaimOwner.String, ExpiredAtMs: row.ClaimExpiresAtMs.Int64,
	})
	if err != nil {
		return row, fmt.Errorf("read the heartbeat of the holder: %w", err)
	}

	if alive > 0 {
		row.LivingExpiries++

		return row, nil
	}

	err = q.InsertDurableExpiry(ctx, db.InsertDurableExpiryParams{
		OperationID: row.ID, ClaimToken: row.ClaimToken,
		Owner: row.ClaimOwner.String, ExpiredAtMs: row.ClaimExpiresAtMs.Int64,
	})
	if err != nil {
		return row, fmt.Errorf("keep the expired claim: %w", err)
	}

	row.Expiries++

	return row, nil
}

// takeClaim gives row a new claim for req at now.
func takeClaim(row db.DurableOperation, req durable.ClaimRequest, now int64) db.DurableOperation {
	row.State = string(durable.StateRunning)
	row.Attempt++
	// The token grows on each claim and never goes back, also when a claim
	// ends, so a holder that lost its claim cannot write.
	row.ClaimToken++
	row.ClaimOwner = sql.NullString{String: req.Owner, Valid: true}
	row.ClaimExpiresAtMs = sql.NullInt64{Int64: now + durationMs(req.Lease), Valid: true}
	row.UpdatedAtMs = now

	return row
}

// durableCountQuery builds the count of the operations that a claim of req
// can take, up to limit. The count stops at limit rows, so a long queue does
// not make it slow.
func durableCountQuery(req durable.ClaimRequest, now int64, labels string, limit int) (string, []any) {
	where, args := durableClaimFilter(req, now, labels)
	if !req.TakeCanceled {
		where += " AND (state != 'running' OR NOT cancel_requested)"
	}

	// The kind list repeats the kind terms of the filter in a form that lets
	// SQLite read the index durable_operations_open_kind for each kind.
	kinds := make([]string, 0, len(req.Kinds))
	for _, kind := range req.Kinds {
		kinds = append(kinds, "?")
		args = append(args, string(kind))
	}

	where += " AND kind IN (" + strings.Join(kinds, ", ") + ")"

	return "SELECT COUNT(*) FROM (SELECT 1" + where + " LIMIT ?)", append(args, limit)
}

func durableClaimQuery(req durable.ClaimRequest, now int64, labels string) (string, []any) {
	where, args := durableClaimFilter(req, now, labels)
	return durableColumns + where + " ORDER BY created_at_ms, id LIMIT 1", args
}

// durableClaimFilter selects the operations that req
// allows and that can run at now: a pending operation whose not_before_ms
// passed, or a running operation whose claim expired. The labels of req must
// hold each required label of the operation with the same value. An operation
// that must go to another owner than the one of req first is left out until its
// avoid_until_ms. The kinds of req, the version limit of each kind, the labels
// of req, as one JSON object, and its owner are bind parameters.
func durableClaimFilter(req durable.ClaimRequest, now int64, labels string) (string, []any) {
	kinds := make([]string, 0, len(req.Kinds))
	var args []any

	for _, kind := range req.Kinds {
		limit, ok := req.MaxVersions[kind]
		if !ok {
			kinds = append(kinds, "kind = ?")
			args = append(args, string(kind))

			continue
		}

		kinds = append(kinds, "(kind = ? AND version <= ?)")
		args = append(args, string(kind), limit)
	}

	args = append(args, now, now, labels, now, req.Owner)

	// A required label that the claim does not hold with the same value
	// keeps the operation for another claimer. The match runs in the
	// transaction of the claim.
	query := " FROM durable_operations" +
		" WHERE (" + strings.Join(kinds, " OR ") + ")" +
		" AND state IN ('pending', 'running')" +
		" AND ((state = 'pending' AND not_before_ms <= ?)" +
		" OR (state = 'running' AND claim_expires_at_ms <= ?))" +
		" AND NOT EXISTS (SELECT 1 FROM json_each(durable_operations.required_labels) AS r" +
		" WHERE NOT EXISTS (SELECT 1 FROM json_each(?) AS h WHERE h.key = r.key AND h.value = r.value))" +
		" AND NOT (avoid_until_ms > ? AND EXISTS (SELECT 1 FROM json_each(durable_operations.avoid_owners) AS a" +
		" WHERE a.value = ?))"

	return query, args
}

// Extend implements durable.Store.
func (o *DurableOperations) Extend(ctx context.Context, c durable.Claim, lease time.Duration) (durable.Claim, error) {
	s := o.store

	if lease <= 0 {
		return durable.Claim{}, durable.ErrInvalid
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	var extended durable.Claim

	err := s.inMinimumTx(ctx, func(q *db.Queries) error {
		row, now, err := liveDurable(ctx, q, c.Operation, c.Token)
		if err != nil {
			return err
		}

		if row.CancelRequested {
			return durable.ErrCanceled
		}

		row.ClaimExpiresAtMs = sql.NullInt64{Int64: now + durationMs(lease), Valid: true}
		row.UpdatedAtMs = now
		if err := writeDurable(ctx, q, row); err != nil {
			return err
		}

		extended = claimOf(row)

		return nil
	})
	if err != nil {
		return durable.Claim{}, err
	}

	return extended, nil
}

// RecordStep implements durable.Store. The transaction has the bound of a
// step transaction.
func (o *DurableOperations) RecordStep(ctx context.Context, f durable.StepFence, result []byte) error {
	s := o.store

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inStepTx(ctx, func(ctx context.Context, _ *sql.Tx, q *db.Queries) error {
		return recordStep(ctx, q, f, result)
	})
}

// Complete implements durable.Store.
func (o *DurableOperations) Complete(ctx context.Context, c durable.Claim) error {
	return o.store.endAttempt(ctx, c, completeEnd, o.store.inMinimumTx)
}

// Fail implements durable.Store.
func (o *DurableOperations) Fail(ctx context.Context, c durable.Claim, f durable.Failure) error {
	return o.store.endAttempt(ctx, c, failEnd(f), o.store.inMinimumTx)
}

// Release implements durable.Store.
func (o *DurableOperations) Release(ctx context.Context, c durable.Claim) error {
	return o.store.endAttempt(ctx, c, releaseEnd, o.store.inControlTx)
}

// ReleaseAvoiding implements durable.Store.
func (o *DurableOperations) ReleaseAvoiding(ctx context.Context, c durable.Claim, a durable.Avoidance) error {
	rule, err := avoidingReleaseEnd(a)
	if err != nil {
		return err
	}

	return o.store.endAttempt(ctx, c, rule, o.store.inControlTx)
}

// ReleaseAtDeadline implements durable.Store.
func (o *DurableOperations) ReleaseAtDeadline(ctx context.Context, c durable.Claim) error {
	return o.store.endAttempt(ctx, c, deadlineReleaseEnd, o.store.inControlTx)
}

// GiveBack implements durable.Store.
func (o *DurableOperations) GiveBack(ctx context.Context, c durable.Claim) error {
	return o.store.endAttempt(ctx, c, giveBackEnd, o.store.inControlTx)
}

// RecheckExpiries implements durable.Store.
func (o *DurableOperations) RecheckExpiries(ctx context.Context, c durable.Claim) (durable.ExpiryCounts, error) {
	s := o.store

	s.mu.RLock()
	defer s.mu.RUnlock()

	var counts durable.ExpiryCounts

	err := s.inMinimumTx(ctx, func(q *db.Queries) error {
		row, now, err := liveDurable(ctx, q, c.Operation, c.Token)
		if err != nil {
			return err
		}

		refuted, err := q.DeleteRefutedDurableExpiries(ctx, row.ID)
		if err != nil {
			return fmt.Errorf("delete the refuted expiries: %w", err)
		}

		living, err := livingExpiries(ctx, q, row.ID, refuted)
		if err != nil {
			return err
		}

		row.Expiries -= int64(len(refuted))
		row.LivingExpiries += living
		counts = durable.ExpiryCounts{Expiries: int(row.Expiries), Living: int(row.LivingExpiries)}

		if len(refuted) == 0 {
			return nil
		}

		row.UpdatedAtMs = now

		return writeDurable(ctx, q, row)
	})
	if err != nil {
		return durable.ExpiryCounts{}, fmt.Errorf("check the expiries of durable operation %s: %w", c.Operation, err)
	}

	return counts, nil
}

// livingExpiries returns how many of the refuted expiries, in Unix
// milliseconds, are after the last recorded step of operation id: the living
// expiries of the step that did not end.
func livingExpiries(ctx context.Context, q *db.Queries, id string, refuted []int64) (int64, error) {
	if len(refuted) == 0 {
		return 0, nil
	}

	last, err := q.LastDurableStepAt(ctx, id)
	if err != nil {
		return 0, fmt.Errorf("read the last step: %w", err)
	}

	var living int64

	for _, at := range refuted {
		if at > last {
			living++
		}
	}

	return living, nil
}

// FailStuck implements durable.Store.
func (o *DurableOperations) FailStuck(ctx context.Context, c durable.Claim, stuck durable.StuckStepError) error {
	if err := stuck.Validate(); err != nil {
		return fmt.Errorf("fail durable operation %s: %w", c.Operation, err)
	}

	s := o.store

	s.mu.RLock()
	defer s.mu.RUnlock()

	err := s.inMinimumTx(ctx, func(q *db.Queries) error {
		row, now, err := liveDurable(ctx, q, c.Operation, c.Token)
		if err != nil {
			return err
		}

		end := failEnd(durable.Failure{Message: stuck.Error(), Final: true, RetryAfter: 0})
		if endErr := endClaim(ctx, q, c, end); endErr != nil || row.CancelRequested {
			return endErr
		}

		_, err = appendAuditEntry(ctx, q, codec.StuckStepEntry(durable.Kind(row.Kind), c.Operation, stuck, now))

		return err
	})
	if err != nil {
		return fmt.Errorf("fail durable operation %s: %w", c.Operation, err)
	}

	return nil
}

// txRunner is a transaction of the store that runs fn with the queries of the
// transaction.
type txRunner func(ctx context.Context, fn func(q *db.Queries) error) error

// endRule returns the row of the end of a claim at now, or the error that
// stops the end.
type endRule func(row db.DurableOperation, now int64) (db.DurableOperation, error)

// completeEnd is the rule of durable.Store.Complete.
func completeEnd(row db.DurableOperation, now int64) (db.DurableOperation, error) {
	if row.CancelRequested {
		return row, durable.ErrCanceled
	}

	row.State = string(durable.StateSucceeded)
	row.DeadlineReleases = 0

	return clearClaim(row, now), nil
}

// failEnd returns the rule of durable.Store.Fail with f.
func failEnd(f durable.Failure) endRule {
	return func(row db.DurableOperation, now int64) (db.DurableOperation, error) {
		if row.CancelRequested {
			canceled := endCanceled(row, now)
			canceled.DeadlineReleases = 0

			return canceled, nil
		}

		row.Failures++
		row.DeadlineReleases = 0
		row.LastError = f.Message

		if f.Final {
			row.State = string(durable.StateFailed)
		} else {
			row.State = string(durable.StatePending)
			row.NotBeforeMs = now + durationMs(f.RetryAfter)
		}

		return clearClaim(row, now), nil
	}
}

// releaseEnd is the rule of durable.Store.Release.
func releaseEnd(row db.DurableOperation, now int64) (db.DurableOperation, error) {
	if row.CancelRequested {
		canceled := endCanceled(row, now)
		canceled.DeadlineReleases = 0

		return canceled, nil
	}

	row.State = string(durable.StatePending)
	row.NotBeforeMs = now
	row.DeadlineReleases = 0

	return clearClaim(row, now), nil
}

// avoidingReleaseEnd returns the rule of durable.Store.ReleaseAvoiding with a:
// the end of Release, with the owners of a.
func avoidingReleaseEnd(a durable.Avoidance) (endRule, error) {
	if err := a.Validate(); err != nil {
		return nil, err
	}

	owners, err := json.Marshal(append([]string{}, a.Owners...))
	if err != nil {
		return nil, fmt.Errorf("encode avoided owners: %w", err)
	}

	return func(row db.DurableOperation, now int64) (db.DurableOperation, error) {
		row, err := releaseEnd(row, now)
		if err != nil {
			return row, err
		}

		row.AvoidOwners = string(owners)
		row.AvoidUntilMs = now + durationMs(a.For)

		return row, nil
	}, nil
}

// delayedReleaseEnd returns the rule of durable.Store.Release that lets no
// claim take the operation before d passed.
func delayedReleaseEnd(d time.Duration) endRule {
	return func(row db.DurableOperation, now int64) (db.DurableOperation, error) {
		out, err := releaseEnd(row, now)
		if out.State == string(durable.StatePending) {
			out.NotBeforeMs += durationMs(d)
		}

		return out, err
	}
}

// deadlineReleaseEnd is the rule of durable.Store.ReleaseAtDeadline: the end
// of Release, with one more deadline release when the operation returns to
// pending. A cancel that it finds ends the operation without one.
func deadlineReleaseEnd(row db.DurableOperation, now int64) (db.DurableOperation, error) {
	held := row.DeadlineReleases

	row, err := releaseEnd(row, now)
	if err != nil {
		return row, err
	}

	if row.State == string(durable.StatePending) {
		row.DeadlineReleases = held + 1
	}

	return row, nil
}

// giveBackEnd is the rule of durable.Store.GiveBack.
func giveBackEnd(row db.DurableOperation, now int64) (db.DurableOperation, error) {
	if row.CancelRequested {
		return row, durable.ErrCanceled
	}

	return releaseEnd(row, now)
}

// Cancel implements durable.Store.
func (o *DurableOperations) Cancel(ctx context.Context, id durable.ID) error {
	s := o.store

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inMinimumTx(ctx, func(q *db.Queries) error {
		return cancelDurable(ctx, q, id)
	})
}

// CancelBefore implements durable.StepCanceler. The read of the step and the
// cancel run in one transaction, and a write transaction of SQLite holds the
// database, so a step record and the cancel run one after the other.
func (o *DurableOperations) CancelBefore(ctx context.Context, id durable.ID, step string) error {
	if step == "" {
		return fmt.Errorf("cancel durable operation %s before a step with no name: %w", id, durable.ErrInvalid)
	}

	s := o.store

	s.mu.RLock()
	defer s.mu.RUnlock()

	err := s.inMinimumTx(ctx, func(q *db.Queries) error {
		row, err := q.GetDurableOperation(ctx, string(id))
		if errors.Is(err, sql.ErrNoRows) {
			return durable.ErrNotFound
		}

		if err != nil {
			return fmt.Errorf("read durable operation: %w", err)
		}

		if row.State == string(durable.StateSucceeded) || row.State == string(durable.StateFailed) {
			return durable.ErrFinished
		}

		done, err := q.CountDurableStep(ctx, db.CountDurableStepParams{OperationID: row.ID, Name: step})
		if err != nil {
			return fmt.Errorf("read durable step: %w", err)
		}

		if done > 0 {
			return durable.ErrStepDone
		}

		return cancelDurable(ctx, q, id)
	})
	if err != nil {
		return fmt.Errorf("cancel durable operation %s before step %q: %w", id, step, err)
	}

	return nil
}

// cancelDurable applies the rules of durable.Store.Cancel to the operation id
// in the transaction of q. A domain write that cancels an operation in its
// own transaction calls it.
func cancelDurable(ctx context.Context, q *db.Queries, id durable.ID) error {
	row, err := q.GetDurableOperation(ctx, string(id))
	if errors.Is(err, sql.ErrNoRows) {
		return durable.ErrNotFound
	}

	if err != nil {
		return fmt.Errorf("read durable operation: %w", err)
	}

	now, err := storeNow(ctx, q)
	if err != nil {
		return err
	}

	switch durable.State(row.State) {
	case durable.StatePending:
		row.State = string(durable.StateCanceled)
	case durable.StateRunning:
		// The time of the cancel is the time of the first request. A repeated
		// cancel keeps it, so it cannot move the bound of a renewal.
		if !row.CancelRequested {
			row.CancelRequestedAtMs = now
		}

		row.CancelRequested = true
	case durable.StateSucceeded, durable.StateFailed:
		return durable.ErrFinished
	case durable.StateCanceled:
		return nil
	default:
		return fmt.Errorf(
			"durable operation %s has the unknown state %q: %w",
			id,
			row.State,
			errUnknownDurableState,
		)
	}

	row.UpdatedAtMs = now

	return writeDurable(ctx, q, row)
}

// endAttempt runs the checks that Complete, Fail, Release and GiveBack share,
// then writes the row that end returns. An error from end changes nothing.
// run is the transaction: Complete and Fail pass the one that refuses a binary
// below the minimum, because they record a result. Release and GiveBack pass
// the one that does not, because an old binary must be able to hand its claims
// back when it stops.
func (s *Store) endAttempt(ctx context.Context, c durable.Claim, end endRule, run txRunner) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return run(ctx, func(q *db.Queries) error {
		return endClaim(ctx, q, c, end)
	})
}

// endClaim checks that c is the live claim of its operation in the
// transaction of q, then writes the row that end returns. An error from end
// changes nothing. A domain write that ends an operation in its own
// transaction calls it.
func endClaim(ctx context.Context, q *db.Queries, c durable.Claim, end endRule) error {
	row, now, err := liveDurable(ctx, q, c.Operation, c.Token)
	if err != nil {
		return err
	}

	ended, err := end(row, now)
	if err != nil {
		return err
	}

	return writeDurable(ctx, q, ended)
}

// inStepTx runs fn in an IMMEDIATE transaction with the bound of a step
// transaction, and gives fn the bounded context. At the bound, database/sql
// rolls the transaction back and releases the write lock, a statement of fn
// that runs is canceled, and the later statements of fn fail. A store method
// of another port that takes a durable.StepFence runs its write and
// recordStep through it, with the context that it gets.
func (s *Store) inStepTx(
	ctx context.Context, fn func(ctx context.Context, tx *sql.Tx, q *db.Queries) error,
) error {
	bounded, cancel := context.WithTimeout(ctx, s.stepTxBound)
	defer cancel()

	err := s.inWriteTx(bounded, func(tx *sql.Tx, q *db.Queries) error {
		return fn(bounded, tx, q)
	})

	return stepTxError(bounded, err)
}

// inWriteTx runs fn in an IMMEDIATE transaction (the _txlock of the store),
// with the transaction for the hand-written queries of fn.
// It refuses a binary below the minimum binary version of the schema before
// fn runs, in the same transaction: its callers claim operations and record
// steps.
func (s *Store) inWriteTx(ctx context.Context, fn func(tx *sql.Tx, q *db.Queries) error) error {
	tx, err := s.conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}

	q := s.queries.WithTx(tx)

	if err := s.checkMinimum(ctx, q); err != nil {
		return errors.Join(err, rollback(tx))
	}

	if err := fn(tx, q); err != nil {
		return errors.Join(err, rollback(tx))
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}

	return nil
}

// stepTxError adds ErrStepTransactionBound to err when the bound of the step
// transaction passed, so the caller can tell a stall from another failure.
func stepTxError(bounded context.Context, err error) error {
	if err != nil && errors.Is(bounded.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", ErrStepTransactionBound, err)
	}

	return err
}

// startDurable starts the operation of req in the transaction of q, with the
// rules of durable.Store.Start. A domain write that starts an operation in
// its own transaction calls it.
func startDurable(ctx context.Context, q *db.Queries, req durable.StartRequest) (durable.Operation, bool, error) {
	if err := req.Validate(); err != nil {
		return durable.Operation{}, false, err
	}

	row, err := q.GetDurableOperationByKey(ctx, req.Key)

	switch {
	case err == nil:
		if row.Kind != string(req.Kind) {
			return durable.Operation{}, false, durable.ErrKeyConflict
		}

		op, loadErr := loadDurable(ctx, q, row)

		return op, false, loadErr
	case !errors.Is(err, sql.ErrNoRows):
		return durable.Operation{}, false, fmt.Errorf("read durable operation by key: %w", err)
	}

	now, err := storeNow(ctx, q)
	if err != nil {
		return durable.Operation{}, false, err
	}

	input := req.Input
	if input == nil {
		input = []byte{}
	}

	labels, err := encodeLabels(req.Labels())
	if err != nil {
		return durable.Operation{}, false, err
	}

	id := ident.NewID(durableIDPrefix)

	err = q.InsertDurableOperation(ctx, db.InsertDurableOperationParams{
		ID:             id,
		StartKey:       req.Key,
		Kind:           string(req.Kind),
		Input:          input,
		Version:        int64(req.Version),
		NotBeforeMs:    now,
		CreatedAtMs:    now,
		UpdatedAtMs:    now,
		RequiredLabels: labels,
	})
	if err != nil {
		return durable.Operation{}, false, fmt.Errorf("insert durable operation: %w", err)
	}

	row, err = q.GetDurableOperation(ctx, id)
	if err != nil {
		return durable.Operation{}, false, fmt.Errorf("read started durable operation: %w", err)
	}

	op, err := loadDurable(ctx, q, row)

	return op, true, err
}

// recordStep checks f and records its step with result in the transaction
// of q, with the rules of durable.Store.RecordStep in their order: the
// claim, the cancel, the step. It reads the clock of the store when it
// checks, not when the transaction began, so a claim that expired during a
// long transaction cannot write. A domain write that carries a StepFence
// calls it in its own transaction.
func recordStep(ctx context.Context, q *db.Queries, f durable.StepFence, result []byte) error {
	row, now, err := checkStep(ctx, q, f)
	if err != nil {
		return err
	}

	return insertStep(ctx, q, stepAt{row: row, now: now}, f, result)
}

// checkStep checks f with the rules of durable.Store.RecordStep in the
// transaction of q, and records nothing. A write transaction of SQLite holds
// the database, so the fence holds until the transaction ends. It returns
// the row and the time of the store clock.
func checkStep(ctx context.Context, q *db.Queries, f durable.StepFence) (db.DurableOperation, int64, error) {
	row, now, err := liveDurable(ctx, q, f.Operation, f.Token)
	if err != nil {
		return db.DurableOperation{}, 0, err
	}

	if row.CancelRequested {
		return db.DurableOperation{}, 0, durable.ErrCanceled
	}

	done, err := q.CountDurableStep(ctx, db.CountDurableStepParams{OperationID: row.ID, Name: f.Step})
	if err != nil {
		return db.DurableOperation{}, 0, fmt.Errorf("read durable step: %w", err)
	}

	if done > 0 {
		return db.DurableOperation{}, 0, durable.ErrStepDone
	}

	return row, now, nil
}

// stepAt is the row of an operation that checkStep returned, and the time of
// the store clock that it read, in one transaction.
type stepAt struct {
	row db.DurableOperation
	now int64
}

// insertStep records the step of f with result on the row of at, which
// checkStep returned in the same transaction, at the time of at.
func insertStep(ctx context.Context, q *db.Queries, at stepAt, f durable.StepFence, result []byte) error {
	row, now := at.row, at.now

	if result == nil {
		// The column is NOT NULL in both dialects; an empty value stands
		// for a step without a result.
		result = []byte{}
	}

	err := q.InsertDurableStep(ctx, db.InsertDurableStepParams{
		OperationID: row.ID,
		Name:        f.Step,
		Result:      result,
		DoneAtMs:    now,
	})
	if err != nil {
		return fmt.Errorf("insert durable step: %w", err)
	}

	failed, err := q.CountDurableStep(ctx, db.CountDurableStepParams{OperationID: row.ID, Name: durable.StepFailed})
	if err != nil {
		return fmt.Errorf("read the failure of the operation: %w", err)
	}

	// The step ended, so its living expiries end too. The record of a failure
	// ends no step: from it on, the count stays, so that a reader sees why the
	// operation ended.
	if failed == 0 {
		row.LivingExpiries = 0
	}

	row.UpdatedAtMs = now

	return writeDurable(ctx, q, row)
}

// liveDurable reads operation id and the clock of the store, and returns
// durable.ErrClaimLost unless token is the live claim of a running
// operation at that time.
func liveDurable(ctx context.Context, q *db.Queries, id durable.ID, token int64) (db.DurableOperation, int64, error) {
	row, err := q.GetDurableOperation(ctx, string(id))
	if errors.Is(err, sql.ErrNoRows) {
		return db.DurableOperation{}, 0, durable.ErrClaimLost
	}

	if err != nil {
		return db.DurableOperation{}, 0, fmt.Errorf("read durable operation: %w", err)
	}

	now, err := storeNow(ctx, q)
	if err != nil {
		return db.DurableOperation{}, 0, err
	}

	expired := !row.ClaimExpiresAtMs.Valid || now >= row.ClaimExpiresAtMs.Int64
	if row.State != string(durable.StateRunning) || expired || row.ClaimToken != token {
		return db.DurableOperation{}, 0, durable.ErrClaimLost
	}

	return row, now, nil
}

// storeNow returns the time of the clock of the store in Unix milliseconds,
// from the one SQL expression of DatabaseNowMs. SQLite has no server: its
// "now" is the clock of the host, which every handle on the database file
// shares. No time comes from a clock that the caller injects, so the clock
// offset of an instance changes no decision.
func storeNow(ctx context.Context, q *db.Queries) (int64, error) {
	now, err := q.DatabaseNowMs(ctx)
	if err != nil {
		return 0, fmt.Errorf("read the clock of the store: %w", err)
	}

	return now, nil
}

// restartDurable makes the succeeded operation id pending again in the
// transaction of q, and returns its kind and whether it did. The count of its
// claims and its token stay, so that no earlier claim is live again. It
// changes nothing for an operation that is pending or runs. It refuses an
// operation in each state when its last claim is not last.
func restartDurable(
	ctx context.Context, q *db.Queries, id durable.ID, last int64,
) (durable.Kind, bool, error) {
	row, err := q.GetDurableOperation(ctx, string(id))
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, durable.ErrNotFound
	}

	if err != nil {
		return "", false, fmt.Errorf("read durable operation: %w", err)
	}

	if !jobstore.KnowsClaim(row.ClaimToken, last) {
		return "", false, durable.ErrFinished
	}

	switch durable.State(row.State) {
	case durable.StatePending, durable.StateRunning:
		return "", false, nil
	case durable.StateSucceeded:
	case durable.StateFailed, durable.StateCanceled:
		return "", false, durable.ErrFinished
	default:
		return "", false, fmt.Errorf("durable operation %s: %w", id, errUnknownDurableState)
	}

	now, err := storeNow(ctx, q)
	if err != nil {
		return "", false, err
	}

	if err := q.DeleteDurableSteps(ctx, row.ID); err != nil {
		return "", false, fmt.Errorf("delete durable steps: %w", err)
	}

	if err := q.DeleteDurableExpiries(ctx, row.ID); err != nil {
		return "", false, fmt.Errorf("delete durable expiries: %w", err)
	}

	row = clearClaim(row, now)
	row.State, row.NotBeforeMs = string(durable.StatePending), now
	row.Expiries, row.LivingExpiries, row.DeadlineReleases, row.Failures, row.LastError = 0, 0, 0, 0, ""
	row.CancelRequested, row.CancelRequestedAtMs = false, 0
	// The refusals of the run before do not count for the next run.
	row.AvoidOwners, row.AvoidUntilMs = "[]", 0

	return durable.Kind(row.Kind), true, writeDurable(ctx, q, row)
}

// writeDurable writes the columns of row that change after the start.
func writeDurable(ctx context.Context, q *db.Queries, row db.DurableOperation) error {
	err := q.UpdateDurableOperation(ctx, db.UpdateDurableOperationParams{
		State:               row.State,
		Attempt:             row.Attempt,
		Expiries:            row.Expiries,
		LivingExpiries:      row.LivingExpiries,
		DeadlineReleases:    row.DeadlineReleases,
		Failures:            row.Failures,
		LastError:           row.LastError,
		ClaimOwner:          row.ClaimOwner,
		ClaimToken:          row.ClaimToken,
		ClaimExpiresAtMs:    row.ClaimExpiresAtMs,
		CancelRequested:     row.CancelRequested,
		CancelRequestedAtMs: row.CancelRequestedAtMs,
		NotBeforeMs:         row.NotBeforeMs,
		UpdatedAtMs:         row.UpdatedAtMs,
		AvoidOwners:         row.AvoidOwners,
		AvoidUntilMs:        row.AvoidUntilMs,
		ID:                  row.ID,
	})
	if err != nil {
		return fmt.Errorf("write durable operation: %w", err)
	}

	return nil
}

// clearClaim removes the claim of row at now. The token stays, so the next claim gets a higher one.
func clearClaim(row db.DurableOperation, now int64) db.DurableOperation {
	row.ClaimOwner = sql.NullString{String: "", Valid: false}
	row.ClaimExpiresAtMs = sql.NullInt64{Int64: 0, Valid: false}
	row.UpdatedAtMs = now

	return row
}

// endCanceled ends row canceled at now.
func endCanceled(row db.DurableOperation, now int64) db.DurableOperation {
	row.State = string(durable.StateCanceled)

	return clearClaim(row, now)
}

// claimOf returns the claim of row, or the zero claim when row has none.
func claimOf(row db.DurableOperation) durable.Claim {
	if !row.ClaimOwner.Valid || !row.ClaimExpiresAtMs.Valid {
		return durable.Claim{Operation: "", Owner: "", Token: 0, ExpiresAt: time.Time{}}
	}

	return durable.Claim{
		Operation: durable.ID(row.ID),
		Owner:     row.ClaimOwner.String,
		Token:     row.ClaimToken,
		ExpiresAt: time.UnixMilli(row.ClaimExpiresAtMs.Int64).UTC(),
	}
}

// loadDurable maps row and its steps to an operation.
func loadDurable(ctx context.Context, q *db.Queries, row db.DurableOperation) (durable.Operation, error) {
	steps, err := q.ListDurableSteps(ctx, row.ID)
	if err != nil {
		return durable.Operation{}, fmt.Errorf("read durable steps: %w", err)
	}

	var records []durable.StepRecord

	for _, step := range steps {
		result := step.Result
		if len(result) == 0 {
			result = nil
		}

		records = append(records, durable.StepRecord{
			Name:   step.Name,
			Result: result,
			DoneAt: time.UnixMilli(step.DoneAtMs).UTC(),
		})
	}

	input := row.Input
	if len(input) == 0 {
		input = nil
	}

	return durable.Operation{
		ID:               durable.ID(row.ID),
		Key:              row.StartKey,
		Kind:             durable.Kind(row.Kind),
		Version:          int(row.Version),
		Input:            input,
		State:            durable.State(row.State),
		Steps:            records,
		Attempt:          int(row.Attempt),
		Failures:         int(row.Failures),
		Expiries:         int(row.Expiries),
		LivingExpiries:   int(row.LivingExpiries),
		DeadlineReleases: int(row.DeadlineReleases),
		LastError:        row.LastError,
		Claim:            claimOf(row),
		CancelRequested:  row.CancelRequested,
		NotBefore:        time.UnixMilli(row.NotBeforeMs).UTC(),
		CreatedAt:        time.UnixMilli(row.CreatedAtMs).UTC(),
		UpdatedAt:        time.UnixMilli(row.UpdatedAtMs).UTC(),
	}, nil
}

// encodeLabels returns labels as one JSON object, "{}" for no labels: the
// form of the required_labels column and of the labels of a claim.
func encodeLabels(labels map[string]string) (string, error) {
	if len(labels) == 0 {
		return "{}", nil
	}

	b, err := json.Marshal(labels)
	if err != nil {
		return "", fmt.Errorf("encode labels: %w", err)
	}

	return string(b), nil
}

// queryDurableRows runs query in tx and scans the operation rows.
func queryDurableRows(ctx context.Context, tx *sql.Tx, query string, args []any) ([]db.DurableOperation, error) {
	rows, err := statementOf(query).query(ctx, tx, args...)
	if err != nil {
		return nil, fmt.Errorf("list durable operations: %w", err)
	}

	defer func() {
		_ = rows.Close() //nolint:errcheck // rows.Err below reports a read failure; a close error adds nothing.
	}()

	var found []db.DurableOperation

	for rows.Next() {
		var row db.DurableOperation

		err := rows.Scan(
			&row.ID,
			&row.StartKey,
			&row.Kind,
			&row.Input,
			&row.Version,
			&row.State,
			&row.Attempt,
			&row.Expiries,
			&row.LivingExpiries,
			&row.DeadlineReleases,
			&row.Failures,
			&row.LastError,
			&row.ClaimOwner,
			&row.ClaimToken,
			&row.ClaimExpiresAtMs,
			&row.CancelRequested, &row.CancelRequestedAtMs,
			&row.NotBeforeMs,
			&row.CreatedAtMs,
			&row.UpdatedAtMs,
			&row.RequiredLabels,
			&row.AvoidOwners,
			&row.AvoidUntilMs,
		)
		if err != nil {
			return nil, fmt.Errorf("read durable operation: %w", err)
		}

		found = append(found, row)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list durable operations: %w", err)
	}

	return found, nil
}

// durationMs returns d in whole milliseconds, rounded up, so a positive
// duration below one millisecond is not 0.
func durationMs(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}

	return int64((d + time.Millisecond - 1) / time.Millisecond)
}
