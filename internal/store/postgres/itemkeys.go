package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

var _ secret.ItemKeyIndex = (*Store)(nil)

// itemKeyTx is the item key part of one open fenced transaction of the store.
// Its fence is the fence that opened the transaction. attempt is the attempt
// deadline of the transaction: every transaction that makes an itemKeyTx
// that can write arms one at its start.
type itemKeyTx struct {
	q       *db.Queries
	fence   namespace.Fence
	attempt *itemKeyAttempt
}

var _ jobstore.ItemKeyTx = itemKeyTx{q: nil, fence: namespace.Fence{Namespace: "", FailoverVersion: 0}, attempt: nil}

// itemKeyAttempt is the attempt deadline of one transaction that can write an
// item key record. The caller puts the wrapped key blob before the transaction,
// so the reaper rule holds only when the transaction commits before the deadline
// of the prepared key. CreateItemKey moves deadline forward to that deadline.
// wrote reports that the transaction wrote a record.
type itemKeyAttempt struct {
	deadline time.Time
	wrote    bool
	// bounds reports that transaction_timeout ends at the deadline. It is false
	// when the time limit of a write in a namespace ends the transaction first.
	bounds bool
	// now gives the current time of the attempt. newAttempt takes it from
	// the store. Tests replace it.
	now func() time.Time
}

// newAttempt returns the attempt of a transaction that starts now under ctx.
func (s *Store) newAttempt(ctx context.Context) *itemKeyAttempt {
	return &itemKeyAttempt{deadline: s.attemptDeadline(ctx, s.now()), wrote: false, bounds: false, now: s.now}
}

// beforeCommit refuses the commit of a transaction that wrote an item key
// record after its deadline. A transaction that wrote no record passes.
func (a *itemKeyAttempt) beforeCommit() error {
	if a == nil || !a.wrote {
		return nil
	}

	return secret.CheckAttemptDeadline(a.deadline, a.now())
}

// attemptError returns secret.ErrItemKeyAttemptExpired, with no text of the
// driver, when the database ended the transaction at the attempt deadline, or
// when the transaction wrote a record and failed after its deadline. It
// returns err for any other error, for example when the time limit of a write in
// a namespace ended the transaction: the caller can try that write again.
func (a *itemKeyAttempt) attemptError(err error) error {
	if err == nil || a == nil || errors.Is(err, secret.ErrItemKeyAttemptExpired) {
		return err
	}

	var pgErr *pgconn.PgError
	if a.bounds && errors.As(err, &pgErr) && pgErr.Code == transactionTimeoutCode {
		return fmt.Errorf("%w: the database ended the transaction at its deadline", secret.ErrItemKeyAttemptExpired)
	}

	if a.wrote && !a.now().Before(a.deadline) {
		return fmt.Errorf("%w: the transaction failed after its deadline", secret.ErrItemKeyAttemptExpired)
	}

	return err
}

// transactionTimeoutCode is the SQLSTATE of a transaction that the database
// ended at its transaction_timeout.
const transactionTimeoutCode = "25P04"

// arm sets transaction_timeout to the time that is left to the deadline, or to the end
// of the time limit of a write in a namespace when that comes first. It is the only
// place that sets it for an item key.
func (a *itemKeyAttempt) arm(ctx context.Context, q *db.Queries) error {
	start := a.now()
	if err := secret.CheckAttemptDeadline(a.deadline, start); err != nil {
		return err
	}

	left := transactionTimeoutMs(a.deadline, start)

	effective, err := q.SetTransactionTimeout(ctx, left)
	if err != nil {
		// The new timer can fire before the statement returns its duration.
		// An earlier timeout belongs to the previous timer, which may
		// already be the attempt timer of a previous key in this write.
		a.bounds = a.bounds || a.now().Sub(start).Milliseconds() >= left

		return fmt.Errorf("set the attempt deadline: %w", err)
	}

	a.bounds = effective == left

	return nil
}

// transactionTimeoutMs returns the time from now to deadline, in whole
// milliseconds, as the value of transaction_timeout. It is at least 1, because
// 0 turns the timeout off.
func transactionTimeoutMs(deadline, now time.Time) int64 {
	return max(deadline.Sub(now).Milliseconds(), 1)
}

// CreateItemKey implements jobstore.ItemKeyTx. From here on, the deadline of p
// bounds the transaction, so the time from the blob write, which came before the
// transaction, to the commit stays bounded.
func (t itemKeyTx) CreateItemKey(ctx context.Context, p secret.PreparedItemKey) (secret.ItemKey, error) {
	if p.Stored() {
		return t.storedItemKey(ctx, p)
	}

	if t.attempt != nil && p.Deadline().Before(t.attempt.deadline) {
		t.attempt.deadline = p.Deadline()
	}

	return t.createRecord(ctx, p.Record(), p.Started())
}

// GetItemKey implements jobstore.ItemKeyTx.
func (t itemKeyTx) GetItemKey(ctx context.Context, ref secret.ItemRef) (secret.ItemKey, error) {
	return shreddedAsError(itemKeyOf(ctx, t.q, ref))
}

// storedItemKey returns the stored record of the item of p, which had one
// before the transaction. It writes nothing.
func (t itemKeyTx) storedItemKey(ctx context.Context, p secret.PreparedItemKey) (secret.ItemKey, error) {
	// Defense in depth: the caller compares the reference with the item that
	// it creates. This check stays so that an item of one namespace never gets
	// the record of another namespace, whoever calls the store.
	if p.Ref().Scope.Namespace != t.fence.Namespace {
		return secret.ItemKey{}, fmt.Errorf("%w: item key names %q, fence names %q", namespace.ErrFenced,
			p.Ref().Scope.Namespace, t.fence.Namespace)
	}

	return t.GetItemKey(ctx, p.Ref())
}

// createRecord stores k unless a record for its item exists, and returns the
// stored record either way, so two writers of the first save of one item agree
// on one key. It refuses a write after the attempt deadline of the
// transaction.
// It arms transaction_timeout for the rest of the transaction, so the database
// ends a late commit on its own clock.
func (t itemKeyTx) createRecord(
	ctx context.Context, k secret.ItemKey, started time.Time,
) (secret.ItemKey, error) {
	// Defense in depth: the transaction checked the failover version of the
	// namespace of the fence only. This check stays so that a record of one
	// namespace never lands under the fence of another namespace.
	if err := codec.CheckNewItemKey(k, t.fence); err != nil {
		return secret.ItemKey{}, err
	}

	if err := t.armAttempt(ctx); err != nil {
		return secret.ItemKey{}, err
	}

	row := codec.ToItemKeyRow(k)

	nowMs, err := t.q.InsertItemKey(ctx, db.InsertItemKeyParams{
		ID: row.ID, Namespace: row.Namespace, ScopeID: row.ScopeID, Kind: row.Kind, Item: row.Item,
		WrapperID: row.WrapperID, CreatedAtMs: row.CreatedAtMs, BlobVersion: row.BlobVersion,
		BlobSize: row.BlobSize, BlobMd5: row.BlobMd5, BlobAttempt: row.BlobAttempt,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// The item has a record already, so this write made none.
		return t.GetItemKey(ctx, k.Ref)
	}

	if err != nil {
		return secret.ItemKey{}, fmt.Errorf("insert item key: %w", err)
	}

	// Defense in depth: the deadline above counts on the clock of the process,
	// which can stop while the host is suspended. This check stays so that an
	// attempt that is old by the clock of the database never commits: a cleanup
	// can have deleted its blob. The start comes from the same clock, before the
	// blob write, so the check does not rely on the clock of the process.
	if err := secret.CheckAttemptStarted(started, codec.FromMillis(nowMs)); err != nil {
		return secret.ItemKey{}, err
	}

	return t.GetItemKey(ctx, k.Ref)
}

// armAttempt checks the attempt deadline before a record write, and arms
// transaction_timeout at the deadline. A transaction with no attempt writes
// no record (fail closed).
func (t itemKeyTx) armAttempt(ctx context.Context) error {
	if t.attempt == nil {
		return fmt.Errorf("%w: the transaction has no attempt deadline", secret.ErrItemKeyAttemptExpired)
	}

	// Defense in depth: the check before the commit, transaction_timeout and the
	// clock of the database stop a late commit too. This check stays so that a write that starts
	// after the deadline never reaches the database.
	if err := secret.CheckAttemptDeadline(t.attempt.deadline, t.attempt.now()); err != nil {
		return err
	}

	if err := t.attempt.arm(ctx, t.q); err != nil {
		return err
	}

	t.attempt.wrote = true

	return nil
}

// shreddedAsError turns a shredded record into secret.ErrShredded, with the
// record.
func shreddedAsError(got secret.ItemKey, err error) (secret.ItemKey, error) {
	if err != nil {
		return secret.ItemKey{}, err
	}

	if got.Shredded() {
		return got, fmt.Errorf("item key of %s: %w", got.Ref, secret.ErrShredded)
	}

	return got, nil
}

// GetItemKey implements secret.ItemKeyIndex.
func (s *Store) GetItemKey(ctx context.Context, ref secret.ItemRef) (secret.ItemKey, error) {
	return itemKeyTx{
		q: s.queries, fence: namespace.Fence{Namespace: "", FailoverVersion: 0}, attempt: nil,
	}.GetItemKey(ctx, ref)
}

// itemKeyOf reads the record of ref, shredded or not. It returns
// secret.ErrKeyNotFound for no record.
func itemKeyOf(ctx context.Context, q *db.Queries, ref secret.ItemRef) (secret.ItemKey, error) {
	row, err := q.GetItemKey(ctx, db.GetItemKeyParams{
		Namespace: ref.Scope.Namespace.String(), ScopeID: ref.Scope.ID, Kind: string(ref.Kind), Item: ref.Item,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return secret.ItemKey{}, fmt.Errorf("item key of %s: %w", ref, secret.ErrKeyNotFound)
	}

	if err != nil {
		return secret.ItemKey{}, fmt.Errorf("select item key: %w", err)
	}

	return codec.FromItemKeyRow(codec.ItemKeyRow(row))
}

// GetItemKeyNow implements secret.ItemKeyIndex.
//
// The clock is the wall clock of the database server, so the clocks of the instances
// do not count.
func (s *Store) GetItemKeyNow(ctx context.Context, ref secret.ItemRef) (secret.ItemKey, time.Time, error) {
	row, err := s.queries.GetItemKeyNow(ctx, db.GetItemKeyNowParams{
		Namespace: ref.Scope.Namespace.String(), ScopeID: ref.Scope.ID, Kind: string(ref.Kind), Item: ref.Item,
	})
	if err != nil {
		return secret.ItemKey{}, time.Time{}, fmt.Errorf("select item key and time: %w", err)
	}

	now := codec.FromMillis(row.NowMs)

	if row.ID == "" {
		return secret.ItemKey{}, now, fmt.Errorf("item key of %s: %w", ref, secret.ErrKeyNotFound)
	}

	k, err := shreddedAsError(codec.FromItemKeyRow(codec.ItemKeyRow{
		ID: row.ID, Namespace: ref.Scope.Namespace.String(), ScopeID: row.ScopeID, Kind: row.Kind, Item: row.Item,
		WrapperID: row.WrapperID, CreatedAtMs: row.CreatedAtMs, ShreddedAtMs: row.ShreddedAtMs,
		BlobVersion: row.BlobVersion, BlobSize: row.BlobSize, BlobMd5: row.BlobMd5, BlobAttempt: row.BlobAttempt,
	}))
	if err != nil && !errors.Is(err, secret.ErrShredded) {
		return secret.ItemKey{}, time.Time{}, err
	}

	return k, now, err
}

// ShredItemKey implements secret.ItemKeyIndex. Only a record that is not
// shredded changes, so a second shred keeps the first shred time.
func (s *Store) ShredItemKey(
	ctx context.Context, ref secret.ItemRef, at time.Time, fence namespace.Fence,
) (secret.ItemKey, error) {
	if err := codec.CheckShredItemKey(ref, at, fence); err != nil {
		return secret.ItemKey{}, err
	}

	var stored secret.ItemKey

	err := s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		_, err := q.ShredItemKey(ctx, db.ShredItemKeyParams{
			ShreddedAtMs: codec.Millis(at), Namespace: ref.Scope.Namespace.String(), ScopeID: ref.Scope.ID,
			Kind: string(ref.Kind), Item: ref.Item,
		})
		if err != nil {
			return fmt.Errorf("shred item key: %w", err)
		}

		got, err := itemKeyOf(ctx, q, ref)
		if err != nil {
			return err
		}

		stored = got

		return nil
	})
	if err != nil {
		return secret.ItemKey{}, err
	}

	return stored, nil
}

// ListItemKeys implements secret.ItemKeyIndex.
func (s *Store) ListItemKeys(
	ctx context.Context, scope secret.Scope, after secret.ItemKeyID, limit int,
) ([]secret.ItemKey, error) {
	if err := codec.CheckListItemKeys(scope, limit); err != nil {
		return nil, err
	}

	rows, err := s.queries.ListItemKeys(ctx, db.ListItemKeysParams{
		Namespace: scope.Namespace.String(), ScopeID: scope.ID, After: string(after), MaxRows: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("select item keys: %w", err)
	}

	out := make([]secret.ItemKey, 0, len(rows))

	for i := range rows {
		k, convErr := codec.FromItemKeyRow(codec.ItemKeyRow(rows[i]))
		if convErr != nil {
			return nil, convErr
		}

		out = append(out, k)
	}

	return out, nil
}

// ListItemKeyWrapperIDs implements secret.ItemKeyIndex.
func (s *Store) ListItemKeyWrapperIDs(ctx context.Context) ([]string, error) {
	ids, err := s.queries.ListItemKeyWrapperIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("select item key wrapper IDs: %w", err)
	}

	if ids == nil {
		return []string{}, nil
	}

	return ids, nil
}

// UnnamedItemKeyBlobs implements secret.ItemKeyBlobRecords.
func (s *Store) UnnamedItemKeyBlobs(
	ctx context.Context, ns namespace.ID, blobs []secret.ItemKeyBlob,
) ([]secret.ItemKeyBlob, error) {
	if err := codec.CheckItemKeyBlobs(ns, blobs); err != nil {
		return nil, err
	}

	rows, err := s.queries.ListItemKeyBlobNames(ctx, db.ListItemKeyBlobNamesParams{
		Ids: codec.ItemKeyIDsOf(blobs), NamespaceID: ns.String(),
	})
	if err != nil {
		return nil, fmt.Errorf("select the records of item key blobs: %w", err)
	}

	named := make([]codec.ItemKeyBlobRow, 0, len(rows))
	for i := range rows {
		named = append(named, codec.ItemKeyBlobRow(rows[i]))
	}

	return codec.UnnamedItemKeyBlobs(ns, blobs, named)
}
