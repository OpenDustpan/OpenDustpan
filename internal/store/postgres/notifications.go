package postgres

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/notifystore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// Notifications returns the store of the outbox, the sinks, the subscriptions
// and the deliveries. Each write checks the installation state and the fence
// of its scope in its transaction. A write that appends an audit entry appends
// it in the same transaction. The store keeps the rows of namespaces and the
// rows of audit.ServerScope.
func (s *Store) Notifications() NotificationStore {
	return NotificationStore{s: s}
}

// NotificationStore implements notify.Outbox, notify.Subscriptions,
// notify.Deliveries and notify.SinkStore over one database.
type NotificationStore struct {
	s *Store
}

var (
	_ notify.Outbox        = NotificationStore{s: nil}
	_ notify.Subscriptions = NotificationStore{s: nil}
	_ notify.Deliveries    = NotificationStore{s: nil}
	_ notify.SinkStore     = NotificationStore{s: nil}
)

// scopedWrite names the row of a write: how to find its scope, and the error
// for a fence that belongs to another scope. e is the audit entry that the
// write appends, or nil.
type scopedWrite struct {
	scope    func(ctx context.Context, q *db.Queries) (notify.Scope, error)
	mismatch error
	// label names a stored row for the text of notify.ErrNotFound. A fence of
	// another scope answers with the same text as an unknown row, so a caller
	// learns nothing of the rows of another scope.
	label string
	entry *audit.Entry
}

// known returns the scope function of a row whose scope the caller gives.
func known(scope notify.Scope) func(context.Context, *db.Queries) (notify.Scope, error) {
	return func(context.Context, *db.Queries) (notify.Scope, error) { return scope, nil }
}

// inScopedTx runs fn in a write transaction for a row of the scope that w
// names. The checks run in this order: the audit entry, the scope of the row,
// the fence against that scope (w.mismatch), the failover version of the
// fence (namespace.ErrFenced), the scope of the audit entry (ErrInvalid), and
// then fn, then the append of the audit entry. A refused write changes
// nothing. A fence for the scope audit.ServerScope is the zero fence.
//
// An entry of the scope @server takes the advisory lock of that scope first,
// before the transaction reads the scope of its row. The write decides that
// from the entry, before the transaction opens.
//
// Defense in depth: the caller checks its own input too, and the audit append
// compares the entry with the fence again. This function stays the one place
// that compares the fence with the scope of the row, so no write can skip it.
func (s *Store) inScopedTx(
	ctx context.Context, fence namespace.Fence, w scopedWrite, fn func(q *db.Queries, scope notify.Scope) error,
) error {
	if w.entry != nil {
		if err := w.entry.Validate(); err != nil {
			return fmt.Errorf("audit entry: %w", err)
		}
	}

	if w.entry != nil && w.entry.Namespace == audit.ServerScope {
		err := runServerAuditTx(ctx, s.inTx, func(tx serverAuditTx) error {
			return scopedTx(ctx, tx.open, fence, w, scopedSteps{
				fn:     fn,
				finish: func(auditlock.Tx) error { return appendScopedServerEntry(ctx, tx, w.entry) },
			})
		})

		return s.recordFenceDenial(ctx, err, w)
	}

	err := openTx(ctx, s.inTx, func(open auditlock.Open) error {
		return scopedTx(ctx, open, fence, w, scopedSteps{
			fn:     fn,
			finish: func(locked auditlock.Tx) error { return appendScopedEntry(ctx, locked, w.entry) },
		})
	})

	return s.recordFenceDenial(ctx, err, w)
}

// fenceIDMismatchError is the error of a fence whose namespace row has
// another ID than the scope of the row: the namespace was deleted and made
// again under the same name, and the fence of the new namespace reaches a row
// of the old one. It carries the row's scope with the name of the fence for
// the denial entry.
type fenceIDMismatchError struct {
	scope notify.Scope
	err   error
}

func (e *fenceIDMismatchError) Error() string { return e.err.Error() }
func (e *fenceIDMismatchError) Unwrap() error { return e.err }

// recordFenceDenial writes the denial entry of a fence that names another ID
// than the row's scope, in a transaction of its own after the refused write
// rolled back. A write with no audit entry is a write of the server, and its
// denial entry names the server. A failure to record stops the write: a
// refusal without its record is not allowed.
func (s *Store) recordFenceDenial(ctx context.Context, err error, w scopedWrite) error {
	var mismatch *fenceIDMismatchError
	if err == nil || !errors.As(err, &mismatch) {
		return err
	}

	entry := notifystore.FenceDenial(time.Now(), mismatch.scope, w.entry)

	appendErr := openTx(ctx, s.inTx, func(open auditlock.Open) error {
		locked, lockErr := auditlock.Namespace(ctx, open, entry.Namespace)
		if lockErr != nil {
			return lockErr
		}

		_, appendErr := appendAuditEntry(ctx, locked, entry)

		return appendErr
	})
	if appendErr != nil {
		return fmt.Errorf("%w: write denial entry: %w", err, appendErr)
	}

	return err
}

// scopedSteps are the two steps of the body of inScopedTx that follow its
// checks: the write fn, and finish, the append of the audit entry of the write
// in the transaction, which the caller names for the scope of that entry.
type scopedSteps struct {
	fn     func(q *db.Queries, scope notify.Scope) error
	finish func(locked auditlock.Tx) error
}

// scopedTx is the body of inScopedTx in the transaction open: the reads and the
// checks, then steps.fn, then steps.finish.
func scopedTx(
	ctx context.Context,
	open auditlock.Open,
	fence namespace.Fence,
	w scopedWrite,
	steps scopedSteps,
) error {
	q := open.Queries()

	locked, err := lockEntryNamespace(ctx, open, fence, w)
	if err != nil {
		return err
	}

	scope, err := w.scope(ctx, q)
	if err != nil {
		return err
	}

	if checkErr := checkNotifyFence(ctx, q, fence, scope, w); checkErr != nil {
		return checkErr
	}

	if w.entry != nil && w.entry.Namespace != scope.Name() {
		return fmt.Errorf("%w: the audit entry is not in the scope %q", notify.ErrInvalid, scope)
	}

	if fnErr := steps.fn(q, scope); fnErr != nil {
		return fnErr
	}

	return steps.finish(locked)
}

// lockEntryNamespace locks the namespace row of fence for a write with an audit
// entry. The write takes the lock first: a shared lock that becomes exclusive later can
// deadlock with another write that does the same. A write with no entry takes the shared
// form of the write queue here, before the shared lock of the fence check, so it does
// not hold up the other writes of the namespace. An entry of @server has the advisory lock of its transaction.
func lockEntryNamespace(
	ctx context.Context, open auditlock.Open, fence namespace.Fence, w scopedWrite,
) (auditlock.Tx, error) {
	if fence.Namespace == "" {
		return auditlock.Tx{}, nil
	}

	if w.entry == nil {
		// The fence check that follows answers a missing row.
		_, err := auditlock.LockShared(ctx, open, fence.Namespace)
		if errors.Is(err, namespace.ErrNotFound) {
			return auditlock.Tx{}, nil
		}

		return auditlock.Tx{}, err
	}

	// The fence check that follows answers a missing row and compares the
	// version, so that a fence of another scope keeps its own error.
	return auditlock.Namespace(ctx, open, fence.Namespace)
}

// appendScopedEntry appends e in the transaction locked. A nil entry appends
// nothing.
func appendScopedEntry(ctx context.Context, locked auditlock.Tx, e *audit.Entry) error {
	if e == nil {
		return nil
	}

	if _, err := appendAuditEntry(ctx, locked, *e); err != nil {
		return fmt.Errorf("append audit entry: %w", err)
	}

	return nil
}

// appendScopedServerEntry appends e of the scope @server in the locked
// transaction tx. A nil entry appends nothing.
func appendScopedServerEntry(ctx context.Context, tx serverAuditTx, e *audit.Entry) error {
	if e == nil {
		return nil
	}

	if _, err := appendServerEntry(ctx, tx, *e); err != nil {
		return fmt.Errorf("append audit entry: %w", err)
	}

	return nil
}

// checkNotifyFence returns mismatch when fence does not belong to scope,
// namespace.ErrNotFound for an unknown namespace, and namespace.ErrFenced for
// a stale fence.
func checkNotifyFence(
	ctx context.Context, q *db.Queries, fence namespace.Fence, scope notify.Scope, w scopedWrite,
) error {
	if scope.IsServer() {
		if fence.Namespace != "" || fence.FailoverVersion != 0 {
			return fenceMismatch(w)
		}

		return nil
	}

	if fence.Namespace == "" {
		return fenceMismatch(w)
	}

	row, err := q.GetNamespaceForShare(ctx, fence.Namespace.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return namespace.ErrNotFound
	}

	if err != nil {
		return fmt.Errorf("read namespace: %w", err)
	}

	if err := checkFenceID(w, row.ID, fence, scope); err != nil {
		return err
	}

	if row.FailoverVersion != fence.FailoverVersion {
		return namespace.ErrFenced
	}

	return nil
}

// checkFenceID compares the ID of the namespace row of the fence with the ID
// of the scope of the row. A namespace that was deleted and made again has a
// new ID, so the fence of the new namespace never reaches the rows of the old
// one. A row whose namespace row is gone has no name; the fence names it, and
// the denied write records the attempted ID with that name.
func checkFenceID(w scopedWrite, rowID string, fence namespace.Fence, scope notify.Scope) error {
	if rowID == scope.ID().String() {
		// Defense in depth: the IDs already match here. This check stays so
		// that a fence of another namespace never passes on the ID alone. It
		// does not rely on the scope builder or on the namespace join.
		if scope.Name() != "" && fence.Namespace != scope.Name() {
			return &fenceIDMismatchError{
				scope: notify.StoredScope(scope.ID().String(), fence.Namespace.String()),
				err:   fenceMismatch(w),
			}
		}

		return nil
	}

	return &fenceIDMismatchError{
		scope: notify.StoredScope(scope.ID().String(), fence.Namespace.String()),
		err:   fenceMismatch(w),
	}
}

// fenceMismatch returns the error of a fence that does not belong to the scope
// of the row. For a stored row that the caller names by its ID it is the error
// of an unknown row, with the same text, and it never names the scope.
func fenceMismatch(w scopedWrite) error {
	if errors.Is(w.mismatch, notify.ErrNotFound) {
		return fmt.Errorf("%s: %w", w.label, notify.ErrNotFound)
	}

	return fmt.Errorf("%w: the fence does not belong to the scope of the row", w.mismatch)
}

// commonScope returns the scope that all of scopes have, and notify.ErrInvalid
// when there are two.
func commonScope(scopes []notify.Scope) (notify.Scope, error) {
	for _, sc := range scopes {
		if !sc.SameID(scopes[0]) {
			return notify.Scope{}, fmt.Errorf("%w: rows of two scopes", notify.ErrInvalid)
		}
	}

	return scopes[0], nil
}

// Append implements notify.Outbox.
func (k NotificationStore) Append(ctx context.Context, fence namespace.Fence, ns []notify.Notification) error {
	if len(ns) == 0 {
		return nil
	}

	scopes := make([]notify.Scope, 0, len(ns))

	for i := range ns {
		if err := ns[i].Validate(); err != nil {
			return fmt.Errorf("append: %w", err)
		}

		scopes = append(scopes, ns[i].Scope)
	}

	scope, err := commonScope(scopes)
	if err != nil {
		return err
	}

	return k.s.inScopedTx(
		ctx,
		fence,
		scopedWrite{scope: known(scope), mismatch: notify.ErrInvalid, label: "", entry: nil},
		func(q *db.Queries, scope notify.Scope) error { return appendNotifications(ctx, q, scope, ns) },
	)
}

// appendNotifications appends ns to the outbox of scope, each with the next
// sequence of the scope, in the transaction of q. A domain store calls it in
// the transaction of its change. A notification with the scope and dedupe key
// of a stored one, or of an earlier one of the call, is skipped and takes no
// sequence. An ID that exists is notify.ErrInvalid.
//
// The row of the sequence counter orders the appends of a scope, and the write
// transaction holds it until the commit, so a later sequence never becomes
// visible before an earlier one.
func appendNotifications(ctx context.Context, q *db.Queries, scope notify.Scope, ns []notify.Notification) error {
	if len(ns) == 0 {
		return nil
	}

	if err := q.EnsureNotificationSequence(ctx, scope.ID().String()); err != nil {
		return fmt.Errorf("make notification sequence: %w", err)
	}

	last, err := q.GetNotificationSequence(ctx, scope.ID().String())
	if err != nil {
		return fmt.Errorf("read notification sequence: %w", err)
	}

	seenKeys := map[string]bool{}
	seenIDs := map[string]bool{}

	for i := range ns {
		n := ns[i]

		if !n.Scope.SameID(scope) {
			return fmt.Errorf("%w: notification %s is not in the scope %q", notify.ErrInvalid, n.ID, scope)
		}

		skip, checkErr := skipNotification(ctx, q, n, seenKeys, seenIDs)
		if checkErr != nil {
			return checkErr
		}

		if skip {
			continue
		}

		last++

		row, encErr := notifystore.EncodeNotification(n, last)
		if encErr != nil {
			return encErr
		}

		insErr := q.InsertNotification(ctx, db.InsertNotificationParams{
			Scope: row.Scope, Sequence: row.Sequence, ID: row.ID, Type: row.Type, Object: row.Object,
			ObjectID: row.ObjectID, Subject: row.Subject, Agent: row.Agent, Severity: row.Severity,
			Summary: row.Summary, Links: row.Links, Attributes: row.Attributes, Recipients: row.Recipients,
			DedupeKey: row.DedupeKey, AtMs: row.AtMs,
		})
		if insErr != nil {
			return fmt.Errorf("insert notification: %w", insErr)
		}
	}

	setErr := q.SetNotificationSequence(ctx, db.SetNotificationSequenceParams{
		LastSequence: last, Scope: scope.ID().String(),
	})
	if setErr != nil {
		return fmt.Errorf("write notification sequence: %w", setErr)
	}

	return nil
}

// skipNotification reports whether the append skips n, because a stored
// notification or an earlier one of the call has its scope and dedupe key. It
// returns notify.ErrInvalid for an ID that a stored notification or an earlier
// one of the call has. It records n in seenKeys and seenIDs when it is added.
func skipNotification(
	ctx context.Context, q *db.Queries, n notify.Notification, seenKeys, seenIDs map[string]bool,
) (bool, error) {
	if seenKeys[n.DedupeKey] {
		return true, nil
	}

	_, err := q.GetNotificationIDByDedupe(ctx, db.GetNotificationIDByDedupeParams{
		Scope: n.Scope.ID().String(), DedupeKey: n.DedupeKey,
	})

	switch {
	case err == nil:
		return true, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return false, fmt.Errorf("select notification by dedupe key: %w", err)
	default:
		// No stored notification tells this fact.
	}

	count, err := q.CountNotificationsByID(ctx, n.ID)
	if err != nil {
		return false, fmt.Errorf("count notifications by ID: %w", err)
	}

	if count > 0 || seenIDs[n.ID] {
		return false, fmt.Errorf("append %s: %w: the ID exists", n.ID, notify.ErrInvalid)
	}

	seenKeys[n.DedupeKey], seenIDs[n.ID] = true, true

	return false, nil
}

// Scopes implements notify.Outbox.
func (k NotificationStore) Scopes(ctx context.Context, name string) ([]notify.Scope, error) {
	rows, err := k.s.queries.ListNotificationScopesAbove(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("select notification scopes: %w", err)
	}

	out := make([]notify.Scope, 0, len(rows))
	for _, r := range rows {
		out = append(out, notify.StoredScope(r.Scope, r.ScopeName))
	}

	return out, nil
}

// After implements notify.Outbox. A write transaction orders the appends of a
// scope, and the commit makes a sequence visible only with every sequence
// before it, so After never skips one.
func (k NotificationStore) After(
	ctx context.Context, scope notify.Scope, seq int64, limit int,
) ([]notify.Notification, error) {
	if limit <= 0 {
		return nil, nil
	}

	rows, err := k.s.queries.ListNotificationsAfter(ctx, db.ListNotificationsAfterParams{
		Scope: scope.ID().String(), After: seq, MaxRows: rowLimit(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("select notifications: %w", err)
	}

	out := make([]notify.Notification, 0, len(rows))

	for i := range rows {
		r := &rows[i]

		n, convErr := notifystore.Notification(notifystore.NotificationRow{
			Scope: r.Scope, ScopeName: r.ScopeName, Sequence: r.Sequence, ID: r.ID, Type: r.Type, Object: r.Object,
			ObjectID: r.ObjectID,
			Subject:  r.Subject, Agent: r.Agent, Severity: r.Severity, Summary: r.Summary, Links: r.Links,
			Attributes: r.Attributes, Recipients: r.Recipients, DedupeKey: r.DedupeKey, AtMs: r.AtMs,
		})
		if convErr != nil {
			return nil, fmt.Errorf("notification %s: %w", r.ID, convErr)
		}

		out = append(out, n)
	}

	return out, nil
}

// Notification implements notify.Fetcher.
func (k NotificationStore) Notification(
	ctx context.Context, scope notify.Scope, id string,
) (notify.Notification, error) {
	r, err := k.s.queries.GetNotification(ctx, db.GetNotificationParams{
		Scope: scope.ID().String(), ID: id,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return notify.Notification{}, fmt.Errorf("notification %s: %w", id, notify.ErrNotFound)
	}

	if err != nil {
		return notify.Notification{}, fmt.Errorf("select notification: %w", err)
	}

	n, convErr := notifystore.Notification(notifystore.NotificationRow{
		Scope: r.Scope, ScopeName: r.ScopeName, Sequence: r.Sequence, ID: r.ID, Type: r.Type, Object: r.Object,
		ObjectID: r.ObjectID,
		Subject:  r.Subject, Agent: r.Agent, Severity: r.Severity, Summary: r.Summary, Links: r.Links,
		Attributes: r.Attributes, Recipients: r.Recipients, DedupeKey: r.DedupeKey, AtMs: r.AtMs,
	})
	if convErr != nil {
		return notify.Notification{}, fmt.Errorf("notification %s: %w", r.ID, convErr)
	}

	return n, nil
}

// Cursor implements notify.Outbox.
func (k NotificationStore) Cursor(ctx context.Context, name string, scope notify.Scope) (int64, error) {
	seq, err := k.s.queries.GetNotificationCursor(
		ctx,
		db.GetNotificationCursorParams{Name: name, Scope: scope.ID().String()},
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}

	if err != nil {
		return 0, fmt.Errorf("select notification cursor: %w", err)
	}

	return seq, nil
}

// MoveCursor implements notify.Outbox.
func (k NotificationStore) MoveCursor(ctx context.Context, fence namespace.Fence, m notify.CursorMove) error {
	if m.Name == "" || m.Scope.IsZero() {
		return fmt.Errorf("%w: a cursor needs a name and a scope", notify.ErrInvalid)
	}

	return k.s.inScopedTx(
		ctx,
		fence,
		scopedWrite{scope: known(m.Scope), mismatch: notify.ErrInvalid, label: "", entry: nil},
		func(q *db.Queries, _ notify.Scope) error {
			err := q.EnsureNotificationCursor(ctx, db.EnsureNotificationCursorParams{
				Name: m.Name, Scope: m.Scope.ID().String(),
			})
			if err != nil {
				return fmt.Errorf("make notification cursor: %w", err)
			}

			n, err := q.MoveNotificationCursor(ctx, db.MoveNotificationCursorParams{
				ToSequence: m.To, Name: m.Name, Scope: m.Scope.ID().String(), FromSequence: m.From,
			})
			if err != nil {
				return fmt.Errorf("move notification cursor: %w", err)
			}

			if n == 0 {
				return fmt.Errorf("move cursor %s: %w", m.Name, notify.ErrConflict)
			}

			return nil
		},
	)
}

// sinkScope returns the scope function of the stored sink id. An unknown sink
// is notify.ErrNotFound.
func sinkScope(id, what string) func(context.Context, *db.Queries) (notify.Scope, error) {
	return func(ctx context.Context, q *db.Queries) (notify.Scope, error) {
		row, err := q.GetNotificationSink(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return notify.Scope{}, fmt.Errorf("%s %s: %w", what, id, notify.ErrNotFound)
		}

		if err != nil {
			return notify.Scope{}, fmt.Errorf("select sink: %w", err)
		}

		return notify.StoredScope(row.Namespace, row.ScopeName), nil
	}
}

// PutSink implements notify.Subscriptions.
func (k NotificationStore) PutSink(
	ctx context.Context, s notify.Sink, secrets []notify.SealedSecret, fence namespace.Fence, e audit.Entry,
) error {
	if err := s.ValidateWrite(); err != nil {
		return fmt.Errorf("put sink: %w", err)
	}

	if err := s.ValidateSealed(secrets); err != nil {
		return fmt.Errorf("put sink: %w", err)
	}

	w := scopedWrite{scope: known(s.Scope), mismatch: notify.ErrInvalid, label: "", entry: &e}

	return k.s.inScopedTx(ctx, fence, w, func(q *db.Queries, _ notify.Scope) error {
		before, err := storedSink(ctx, q, s)
		if err != nil {
			return err
		}

		stored, err := putSinkRow(ctx, q, s)
		if err != nil {
			return err
		}

		if secretsErr := putSinkSecrets(ctx, q, s, secrets); secretsErr != nil {
			return secretsErr
		}

		write := sinkWrite{sink: s, before: before, version: stored.Version}
		if changeErr := applySinkChange(ctx, q, write, e); changeErr != nil {
			return changeErr
		}

		return finishCompletion(ctx, q, stored)
	})
}

// sinkWrite is a write of sink over the stored sink before. version is the
// version that the write stores.
type sinkWrite struct {
	sink    notify.Sink
	before  sinkBefore
	version int64
}

// applySinkChange writes what follows from w: the notice of a changed signing
// key, and the suspend of the subscriptions of a sink that now sends to another
// place.
func applySinkChange(ctx context.Context, q *db.Queries, w sinkWrite, e audit.Entry) error {
	if notice, ok := w.sink.SigningKeyNotice(w.before.refs, w.version, e); ok {
		if err := appendNotifications(ctx, q, w.sink.Scope, []notify.Notification{notice}); err != nil {
			return err
		}
	}

	if !w.before.exists || !w.sink.SendsElsewhere(w.before.target, w.before.refs) {
		return nil
	}

	return suspendSubscriptionsOf(ctx, q, sinkChange{scope: w.sink.Scope, sink: w.sink.ID, version: w.version}, e)
}

// sinkBefore is the part of a stored sink that decides what a write of the
// sink changes: whether it sends to another place, and its signing keys.
type sinkBefore struct {
	target string
	refs   []string
	exists bool
}

// storedSink returns the stored sink that the write of s replaces, and a zero
// sinkBefore for a new sink.
func storedSink(ctx context.Context, q *db.Queries, s notify.Sink) (sinkBefore, error) {
	none := sinkBefore{target: "", refs: nil, exists: false}

	old, err := q.GetNotificationSink(ctx, s.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return none, nil
	}

	if err != nil {
		return none, fmt.Errorf("select sink: %w", err)
	}

	// A sink of another scope is notify.ErrNotFound at the write.
	if old.Namespace != s.Scope.ID().String() {
		return none, nil
	}

	// Defense in depth: putSinkRow compares the versions too. This check stays so
	// that the notice and the suspend never come from another version of the sink
	// than the one that the write replaces.
	if old.Version != s.Version {
		return none, fmt.Errorf("put sink %s: %w", s.ID, notify.ErrConflict)
	}

	rows, err := q.ListNotificationSinkSecrets(ctx, db.ListNotificationSinkSecretsParams{
		Namespace: s.Scope.ID().String(), SinkID: s.ID,
	})
	if err != nil {
		return none, fmt.Errorf("select sink secrets: %w", err)
	}

	refs := make([]string, 0, len(rows))
	for _, r := range rows {
		refs = append(refs, r.Ref)
	}

	return sinkBefore{target: old.Target, refs: refs, exists: true}, nil
}

// sinkChange names the sink whose destination a write changed, and the version
// of the sink that the write stores.
type sinkChange struct {
	scope   notify.Scope
	sink    string
	version int64
}

// suspendSubscriptionsOf suspends each active subscription of the sink id with
// the reason notify.ReasonSinkChanged and increments its version, so a put
// that read the subscription before the change gets notify.ErrConflict. It
// appends one notice for each subscription that it suspends, and skips each
// pending delivery to the sink, also when its subscription sends to another sink
// now, so a delivery that was routed to the old place is never sent to the new
// one.
func suspendSubscriptionsOf(ctx context.Context, q *db.Queries, c sinkChange, e audit.Entry) error {
	scope, id, version := c.scope, c.sink, c.version

	rows, err := q.ListNotificationSubscriptionsOfSink(ctx, db.ListNotificationSubscriptionsOfSinkParams{
		Scope: scope.ID().String(), SinkID: id,
	})
	if err != nil {
		return fmt.Errorf("select subscriptions of sink: %w", err)
	}

	stored := make([]notifystore.SubscriptionRow, 0, len(rows))
	for i := range rows {
		r := &rows[i]
		stored = append(stored, notifystore.SubscriptionRow{
			ID: r.ID, Scope: r.Scope, ScopeName: r.ScopeName, SinkID: r.SinkID, Types: r.Types,
			Objects: r.Objects, Tools: r.Tools, MinSeverity: r.MinSeverity, State: r.State, Reason: r.Reason,
			CreatedBy: r.CreatedBy, Version: r.Version,
		})
	}

	subs, err := subscriptionsOf(stored)
	if err != nil {
		return err
	}

	var notices []notify.Notification

	for i := range subs {
		if subs[i].State == notify.SubscriptionStateActive {
			notices = append(notices, notify.SinkChangedNotice(subs[i], version, e))
		}
	}

	if appendErr := appendNotifications(ctx, q, scope, notices); appendErr != nil {
		return appendErr
	}

	for i := range subs {
		if subs[i].State == notify.SubscriptionStateActive {
			susErr := q.SuspendNotificationSubscription(ctx, db.SuspendNotificationSubscriptionParams{
				Reason: notify.ReasonSinkChanged, ID: subs[i].ID, Scope: scope.ID().String(),
			})
			if susErr != nil {
				return fmt.Errorf("suspend subscription: %w", susErr)
			}
		}
	}

	err = q.SkipPendingNotificationDeliveriesOfSink(ctx, db.SkipPendingNotificationDeliveriesOfSinkParams{
		Scope: scope.ID().String(), SinkID: id, DeliveredAtMs: e.AtMs(),
	})
	if err != nil {
		return fmt.Errorf("skip pending deliveries: %w", err)
	}

	return nil
}

// subscriptionsOf converts stored rows and checks each one again.
func subscriptionsOf(rows []notifystore.SubscriptionRow) ([]notify.Subscription, error) {
	out := make([]notify.Subscription, 0, len(rows))

	for i := range rows {
		r := &rows[i]

		s, err := notifystore.Subscription(*r)
		if err != nil {
			return nil, fmt.Errorf("subscription %s: %w", r.ID, err)
		}

		out = append(out, s)
	}

	return out, nil
}

// DeleteSink implements notify.Subscriptions. While a subscription names the
// sink it returns notify.ErrInUse.
func (k NotificationStore) DeleteSink(ctx context.Context, id string, fence namespace.Fence, e audit.Entry) error {
	w := scopedWrite{scope: sinkScope(id, "sink"), mismatch: notify.ErrNotFound, label: "sink " + id, entry: &e}

	return k.s.inScopedTx(ctx, fence, w, func(q *db.Queries, scope notify.Scope) error {
		users, err := q.ListNotificationSubscriptionsOfSink(ctx, db.ListNotificationSubscriptionsOfSinkParams{
			Scope: scope.ID().String(), SinkID: id,
		})
		if err != nil {
			return fmt.Errorf("select subscriptions of sink: %w", err)
		}

		if len(users) > 0 {
			return fmt.Errorf("delete sink %s: %w", id, notify.ErrInUse)
		}

		delErr := q.DeleteNotificationSinkSecrets(ctx, db.DeleteNotificationSinkSecretsParams{
			SinkID: id, Namespace: scope.ID().String(),
		})
		if delErr != nil {
			return fmt.Errorf("delete sink secrets: %w", delErr)
		}

		_, delErr = q.DeleteNotificationSink(ctx, db.DeleteNotificationSinkParams{
			ID: id, Namespace: scope.ID().String(),
		})
		if delErr != nil {
			return fmt.Errorf("delete sink: %w", delErr)
		}

		return finishCompletion(ctx, q, id)
	})
}

// RecordSinkTest implements notify.SinkStore.
func (k NotificationStore) RecordSinkTest(ctx context.Context, id string, fence namespace.Fence, e audit.Entry) error {
	w := scopedWrite{
		scope: sinkScope(id, "record test of sink"), mismatch: notify.ErrNotFound, label: "record test of sink " + id,
		entry: &e,
	}

	return k.s.inScopedTx(ctx, fence, w, func(q *db.Queries, _ notify.Scope) error {
		return finishCompletion(ctx, q, id)
	})
}

// PutSubscription implements notify.Subscriptions.
func (k NotificationStore) PutSubscription(
	ctx context.Context, s notify.Subscription, fence namespace.Fence, e audit.Entry,
) error {
	if err := s.Validate(); err != nil {
		return fmt.Errorf("put subscription: %w", err)
	}

	filter, err := notifystore.EncodeFilter(s.Filter)
	if err != nil {
		return err
	}

	w := scopedWrite{scope: known(s.Scope), mismatch: notify.ErrInvalid, label: "", entry: &e}

	return k.s.inScopedTx(ctx, fence, w, func(q *db.Queries, _ notify.Scope) error {
		exists, checkErr := checkSubscriptionWrite(ctx, q, s)
		if checkErr != nil {
			return checkErr
		}

		var writeErr error
		if exists {
			writeErr = updateSubscription(ctx, q, s, filter)
		} else {
			writeErr = insertSubscription(ctx, q, s, filter)
		}

		if writeErr != nil {
			return writeErr
		}

		stored := s
		stored.Version++

		return finishCompletion(ctx, q, stored)
	})
}

// checkSubscriptionWrite checks the write of s against the stored sink and the
// stored subscription. It reports whether the subscription exists. It returns
// notify.ErrNotFound for a sink that is not in the scope of s and for a stored
// subscription of another scope, and notify.ErrConflict when s.Version is not
// the stored version (0 for a new subscription).
func checkSubscriptionWrite(ctx context.Context, q *db.Queries, s notify.Subscription) (bool, error) {
	sink, err := q.GetNotificationSink(ctx, s.Sink)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && sink.Namespace != s.Scope.ID().String() {
		return false, fmt.Errorf("put subscription %s: sink %s: %w", s.ID, s.Sink, notify.ErrNotFound)
	}

	if err != nil {
		return false, fmt.Errorf("select sink: %w", err)
	}

	old, err := q.GetNotificationSubscription(ctx, s.ID)

	var version int64

	exists := false

	switch {
	case err == nil && old.Scope != s.Scope.ID().String():
		return false, fmt.Errorf("put subscription %s: %w", s.ID, notify.ErrNotFound)
	case err == nil:
		version, exists = old.Version, true
	case !errors.Is(err, pgx.ErrNoRows):
		return false, fmt.Errorf("select subscription: %w", err)
	default:
		// The subscription is new.
	}

	if version != s.Version {
		return false, fmt.Errorf("put subscription %s: %w", s.ID, notify.ErrConflict)
	}

	return exists, nil
}

// insertSubscription writes a new subscription. It returns notify.ErrConflict
// when another write made the subscription since.
func insertSubscription(ctx context.Context, q *db.Queries, s notify.Subscription, f notifystore.Filter) error {
	n, err := q.InsertNotificationSubscription(ctx, db.InsertNotificationSubscriptionParams{
		ID: s.ID, Scope: s.Scope.ID().String(), SinkID: s.Sink, Types: f.Types, Objects: f.Objects, Tools: f.Tools,
		MinSeverity: int64(s.Filter.MinSeverity), State: string(s.State), Reason: s.Reason,
		CreatedBy: s.CreatedBy,
	})
	if err != nil {
		return fmt.Errorf("insert subscription: %w", err)
	}

	if n == 0 {
		return fmt.Errorf("put subscription %s: %w", s.ID, notify.ErrConflict)
	}

	return nil
}

// updateSubscription replaces the stored subscription at the version of s. It
// returns notify.ErrConflict when another write changed it since.
func updateSubscription(ctx context.Context, q *db.Queries, s notify.Subscription, f notifystore.Filter) error {
	n, err := q.UpdateNotificationSubscription(ctx, db.UpdateNotificationSubscriptionParams{
		SinkID: s.Sink, Types: f.Types, Objects: f.Objects, Tools: f.Tools, MinSeverity: int64(s.Filter.MinSeverity),
		State: string(s.State), Reason: s.Reason, CreatedBy: s.CreatedBy, ID: s.ID, Scope: s.Scope.ID().String(),
		Version: s.Version,
	})
	if err != nil {
		return fmt.Errorf("update subscription: %w", err)
	}

	if n == 0 {
		return fmt.Errorf("put subscription %s: %w", s.ID, notify.ErrConflict)
	}

	return nil
}

// DeleteSubscription implements notify.Subscriptions.
func (k NotificationStore) DeleteSubscription(
	ctx context.Context, id string, fence namespace.Fence, e audit.Entry,
) error {
	scope := func(ctx context.Context, q *db.Queries) (notify.Scope, error) {
		row, err := q.GetNotificationSubscription(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return notify.Scope{}, fmt.Errorf("subscription %s: %w", id, notify.ErrNotFound)
		}

		if err != nil {
			return notify.Scope{}, fmt.Errorf("select subscription: %w", err)
		}

		return notify.StoredScope(row.Scope, row.ScopeName), nil
	}

	w := scopedWrite{scope: scope, mismatch: notify.ErrNotFound, label: "subscription " + id, entry: &e}

	return k.s.inScopedTx(ctx, fence, w, func(q *db.Queries, scope notify.Scope) error {
		err := q.DeletePendingNotificationDeliveriesOfSubscription(
			ctx,
			db.DeletePendingNotificationDeliveriesOfSubscriptionParams{Scope: scope.ID().String(), SubscriptionID: id},
		)
		if err != nil {
			return fmt.Errorf("delete pending deliveries: %w", err)
		}

		_, err = q.DeleteNotificationSubscription(ctx, db.DeleteNotificationSubscriptionParams{
			ID: id, Scope: scope.ID().String(),
		})
		if err != nil {
			return fmt.Errorf("delete subscription: %w", err)
		}

		return finishCompletion(ctx, q, id)
	})
}

// Subscriptions implements notify.Subscriptions.
func (k NotificationStore) Subscriptions(ctx context.Context, scope notify.Scope) ([]notify.Subscription, error) {
	rows, err := k.s.queries.ListNotificationSubscriptions(ctx, scope.ID().String())
	if err != nil {
		return nil, fmt.Errorf("select subscriptions: %w", err)
	}

	stored := make([]notifystore.SubscriptionRow, 0, len(rows))
	for i := range rows {
		r := &rows[i]
		stored = append(stored, notifystore.SubscriptionRow{
			ID: r.ID, Scope: r.Scope, ScopeName: r.ScopeName, SinkID: r.SinkID, Types: r.Types,
			Objects: r.Objects, Tools: r.Tools, MinSeverity: r.MinSeverity, State: r.State, Reason: r.Reason,
			CreatedBy: r.CreatedBy, Version: r.Version,
		})
	}

	return subscriptionsOf(stored)
}

// Enqueue implements notify.Deliveries.
func (k NotificationStore) Enqueue(
	ctx context.Context, fence namespace.Fence, ds []notify.Delivery, routed []notify.Subscription,
) error {
	if len(ds) == 0 {
		return nil
	}

	scopes := make([]notify.Scope, 0, len(ds))

	for i := range ds {
		if err := ds[i].Validate(); err != nil {
			return fmt.Errorf("enqueue: %w", err)
		}

		if ds[i].State != notify.DeliveryPending || ds[i].Attempts != 0 {
			return fmt.Errorf("enqueue %s: %w: a new delivery is pending with no attempts", ds[i].ID, notify.ErrInvalid)
		}

		scopes = append(scopes, ds[i].Scope)
	}

	scope, err := commonScope(scopes)
	if err != nil {
		return err
	}

	return k.s.inScopedTx(
		ctx,
		fence,
		scopedWrite{scope: known(scope), mismatch: notify.ErrInvalid, label: "", entry: nil},
		func(q *db.Queries, _ notify.Scope) error {
			if err := checkRouted(ctx, q, scope, notifystore.NewRouted(ds, routed)); err != nil {
				return err
			}

			return enqueueDeliveries(ctx, q, ds)
		},
	)
}

// enqueueDeliveries stores ds as pending. A delivery for the route of a stored
// one, or of an earlier one of the call, is skipped. An ID that exists in the
// scope is notify.ErrInvalid, and an ID that exists in another scope is
// notify.ErrNotFound, so it never replaces a delivery.
func enqueueDeliveries(ctx context.Context, q *db.Queries, ds []notify.Delivery) error {
	seen := enqueued{routes: map[string]bool{}, ids: map[string]bool{}}

	for i := range ds {
		if err := enqueueDelivery(ctx, q, &ds[i], seen); err != nil {
			return err
		}
	}

	return nil
}

// checkRouted returns notify.ErrConflict when a stored subscription of the
// deliveries changed after the route read it. A subscription that the store does
// not hold passes, and one of another scope is left to checkSubscriptionReference. It locks
// the rows in the order of their IDs, as a write of a sink does.
func checkRouted(ctx context.Context, q *db.Queries, scope notify.Scope, routed notifystore.Routed) error {
	for _, id := range routed.Used() {
		row, err := q.GetNotificationSubscriptionVersionForShare(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && row.Scope != scope.ID().String() {
			continue
		}

		if err != nil {
			return fmt.Errorf("select subscription: %w", err)
		}

		if err := routed.Check(id, row.Version); err != nil {
			return err
		}
	}

	return nil
}

// enqueued holds the routes and the IDs that a call of Enqueue stored so far.
type enqueued struct {
	routes map[string]bool
	ids    map[string]bool
}

// enqueueDelivery stores d as pending, or skips it when its route exists.
func enqueueDelivery(ctx context.Context, q *db.Queries, d *notify.Delivery, seen enqueued) error {
	if err := checkDeliveryReferences(ctx, q, d); err != nil {
		return err
	}

	count, err := q.CountNotificationDeliveryRoute(ctx, db.CountNotificationDeliveryRouteParams{
		Scope: d.Scope.ID().
			String(),
		NotificationID: d.Notification,
		SubscriptionID: d.Subscription,
		Contact:        d.Contact,
	})
	if err != nil {
		return fmt.Errorf("count delivery route: %w", err)
	}

	key := strings.Join([]string{d.Notification, d.Subscription, d.Contact}, "\x00")
	if count > 0 || seen.routes[key] {
		return nil
	}

	if idErr := checkDeliveryID(ctx, q, d, seen.ids); idErr != nil {
		return idErr
	}

	insErr := q.InsertNotificationDelivery(ctx, db.InsertNotificationDeliveryParams{
		ID: d.ID, Scope: d.Scope.ID().String(), NotificationID: d.Notification, SubscriptionID: d.Subscription,
		SinkID: d.Sink, Contact: d.Contact, Principal: d.Principal,
		CreatedAtMs: notifystore.Millis(d.CreatedAt), NextAtMs: notifystore.Millis(d.NextAt),
	})
	if insErr != nil {
		return fmt.Errorf("insert delivery: %w", insErr)
	}

	seen.routes[key], seen.ids[d.ID] = true, true

	return nil
}

// checkDeliveryID returns notify.ErrInvalid for the ID of a stored delivery of
// the scope of d, or of an earlier delivery of the call, and notify.ErrNotFound
// for the ID of a stored delivery of another scope.
func checkDeliveryID(ctx context.Context, q *db.Queries, d *notify.Delivery, ids map[string]bool) error {
	old, err := q.GetNotificationDelivery(ctx, d.ID)

	switch {
	case err == nil && old.Scope != d.Scope.ID().String():
		return fmt.Errorf("enqueue %s: %w", d.ID, notify.ErrNotFound)
	case err == nil || ids[d.ID]:
		return fmt.Errorf("enqueue %s: %w: the ID exists", d.ID, notify.ErrInvalid)
	case !errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("select delivery: %w", err)
	default:
		return nil
	}
}

// checkDeliveryReferences returns notify.ErrNotFound when d names a sink, a
// subscription or a notification that a stored row of another scope has. A
// reference to a row that the store does not hold is allowed: a retention job
// deletes old notifications, and a person deletes subscriptions, while their
// deliveries stay as history. The message never names the other scope.
//
// Defense in depth: the dispatcher builds a delivery from the rows of one scope.
// This check stays so that a delivery of one scope never points at a sink, a
// subscription or a notification of another scope, whatever the caller does.
func checkDeliveryReferences(ctx context.Context, q *db.Queries, d *notify.Delivery) error {
	if err := checkSinkReference(ctx, q, d); err != nil {
		return err
	}

	if err := checkSubscriptionReference(ctx, q, d); err != nil {
		return err
	}

	return checkNotificationReference(ctx, q, d)
}

func checkSinkReference(ctx context.Context, q *db.Queries, d *notify.Delivery) error {
	if d.Sink == "" {
		return nil
	}

	row, err := q.GetNotificationSink(ctx, d.Sink)

	switch {
	case err == nil && row.Namespace != d.Scope.ID().String():
		return fmt.Errorf("enqueue %s: sink %s: %w", d.ID, d.Sink, notify.ErrNotFound)
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("select sink: %w", err)
	default:
		// The sink is in the scope, or the store does not hold it.
		return nil
	}
}

func checkSubscriptionReference(ctx context.Context, q *db.Queries, d *notify.Delivery) error {
	if d.Subscription == "" {
		return nil
	}

	row, err := q.GetNotificationSubscription(ctx, d.Subscription)

	switch {
	case err == nil && row.Scope != d.Scope.ID().String():
		return fmt.Errorf("enqueue %s: subscription %s: %w", d.ID, d.Subscription, notify.ErrNotFound)
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("select subscription: %w", err)
	default:
		// The subscription is in the scope, or the store does not hold it.
		return nil
	}
}

func checkNotificationReference(ctx context.Context, q *db.Queries, d *notify.Delivery) error {
	owner, err := q.GetNotificationScopeByID(ctx, d.Notification)

	switch {
	case err == nil && owner != d.Scope.ID().String():
		return fmt.Errorf("enqueue %s: notification %s: %w", d.ID, d.Notification, notify.ErrNotFound)
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("select notification: %w", err)
	default:
		// The notification is in the scope, or the store does not hold it.
		return nil
	}
}

// DueScopes implements notify.Deliveries.
func (k NotificationStore) DueScopes(ctx context.Context, now time.Time) ([]notify.Scope, error) {
	rows, err := k.s.queries.ListDueNotificationDeliveryScopes(ctx, now.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("select due scopes: %w", err)
	}

	out := make([]notify.Scope, 0, len(rows))
	for _, r := range rows {
		out = append(out, notify.StoredScope(r.Scope, r.ScopeName))
	}

	return out, nil
}

// Claim implements notify.Deliveries.
func (k NotificationStore) Claim(
	ctx context.Context, fence namespace.Fence, req notify.ClaimRequest,
) ([]notify.Delivery, error) {
	if err := req.Validate(); err != nil {
		return nil, fmt.Errorf("claim: %w", err)
	}

	var out []notify.Delivery

	err := k.s.inScopedTx(
		ctx,
		fence,
		scopedWrite{scope: known(req.Scope), mismatch: notify.ErrInvalid, label: "", entry: nil},
		func(q *db.Queries, _ notify.Scope) error {
			rows, err := q.ClaimNotificationDeliveries(ctx, db.ClaimNotificationDeliveriesParams{
				Owner: req.Owner, LeaseUntilMs: req.Now.Add(req.Lease).UnixMilli(), Scope: req.Scope.ID().String(),
				NowMs: req.Now.UnixMilli(), MaxRows: rowLimit(req.Limit),
			})
			if err != nil {
				return fmt.Errorf("claim deliveries: %w", err)
			}

			// All claimed rows hold the scope of the request.
			stored := make([]notifystore.DeliveryRow, 0, len(rows))
			for i := range rows {
				r := &rows[i]
				stored = append(stored, notifystore.DeliveryRow{
					ID: r.ID, Scope: r.Scope, ScopeName: req.Scope.Name().String(),
					NotificationID: r.NotificationID,
					SubscriptionID: r.SubscriptionID, SinkID: r.SinkID, Contact: r.Contact,
					Principal: r.Principal, State: r.State, Attempts: r.Attempts,
					CreatedAtMs: r.CreatedAtMs, Redeliveries: r.Redeliveries, NextAtMs: r.NextAtMs,
					LastError: r.LastError, DeliveredAtMs: r.DeliveredAtMs, Owner: r.Owner,
					LeaseUntilMs: r.LeaseUntilMs, Version: r.Version,
				})
			}

			out, err = deliveriesOf(stored)

			return err
		},
	)
	if err != nil {
		return nil, err
	}

	slices.SortFunc(out, func(a, b notify.Delivery) int {
		if c := a.NextAt.Compare(b.NextAt); c != 0 {
			return c
		}

		return strings.Compare(a.ID, b.ID)
	})

	return out, nil
}

// deliveriesOf converts stored rows and checks each one again.
func deliveriesOf(rows []notifystore.DeliveryRow) ([]notify.Delivery, error) {
	out := make([]notify.Delivery, 0, len(rows))

	for i := range rows {
		r := &rows[i]

		d, err := notifystore.Delivery(*r)
		if err != nil {
			return nil, fmt.Errorf("delivery %s: %w", r.ID, err)
		}

		out = append(out, d)
	}

	return out, nil
}

func deliveryRow(r *db.GetNotificationDeliveryRow) notifystore.DeliveryRow {
	return notifystore.DeliveryRow{
		ID:             r.ID,
		Scope:          r.Scope,
		ScopeName:      r.ScopeName,
		NotificationID: r.NotificationID,
		SubscriptionID: r.SubscriptionID,
		SinkID:         r.SinkID,
		Contact:        r.Contact,
		Principal:      r.Principal,
		State:          r.State,
		Attempts:       r.Attempts,
		CreatedAtMs:    r.CreatedAtMs,
		Redeliveries:   r.Redeliveries, NextAtMs: r.NextAtMs,
		LastError:     r.LastError,
		DeliveredAtMs: r.DeliveredAtMs,
		Owner:         r.Owner, LeaseUntilMs: r.LeaseUntilMs,
		Version: r.Version,
	}
}

// deliveryScope returns the scope function of the stored delivery id. An
// unknown delivery is notify.ErrNotFound.
func deliveryScope(id string) func(context.Context, *db.Queries) (notify.Scope, error) {
	return func(ctx context.Context, q *db.Queries) (notify.Scope, error) {
		row, err := q.GetNotificationDelivery(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return notify.Scope{}, fmt.Errorf("delivery %s: %w", id, notify.ErrNotFound)
		}

		if err != nil {
			return notify.Scope{}, fmt.Errorf("select delivery: %w", err)
		}

		return notify.StoredScope(row.Scope, row.ScopeName), nil
	}
}

// ReadClaim implements notify.Deliveries.
func (k NotificationStore) ReadClaim(
	ctx context.Context, scope notify.Scope, d notify.Delivery, now time.Time,
) (notify.Sink, []notify.SealedSecret, error) {
	var (
		none   notify.Sink
		sink   notify.Sink
		sealed []notify.SealedSecret
	)

	if d.Owner == "" || now.IsZero() {
		return none, nil, fmt.Errorf("read claim of %s: %w: a claim has an owner and a time", d.ID, notify.ErrInvalid)
	}

	// One snapshot, so the place of the sink is the place of the claim.
	err := k.s.inSnapshotTx(ctx, func(q *db.Queries) error {
		stored, err := liveDeliveryClaim(ctx, q, scope, d, now)
		if err != nil {
			return err
		}

		sends, err := subscriptionSends(ctx, q, stored)
		if err != nil {
			return err
		}

		if !sends {
			return fmt.Errorf("read claim of %s: the subscription no longer sends it: %w", d.ID, notify.ErrNoAccess)
		}

		sink, sealed, err = k.claimedSink(ctx, q, scope, stored.Sink)

		return err
	})
	if err != nil {
		return none, nil, err
	}

	return sink, sealed, nil
}

// liveDeliveryClaim returns the stored delivery that the claim of d holds at now.
func liveDeliveryClaim(
	ctx context.Context, q *db.Queries, scope notify.Scope, d notify.Delivery, now time.Time,
) (notify.Delivery, error) {
	var none notify.Delivery

	row, err := q.GetNotificationDelivery(ctx, d.ID)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && row.Scope != scope.ID().String() {
		return none, fmt.Errorf("read claim of %s: %w", d.ID, notify.ErrNotFound)
	}

	if err != nil {
		return none, fmt.Errorf("select delivery: %w", err)
	}

	stored, err := notifystore.Delivery(deliveryRow(&row))
	if err != nil {
		return none, fmt.Errorf("delivery %s: %w", d.ID, err)
	}

	// Defense in depth: each write that stops a delivery also clears its owner and
	// raises its version. The check of the state stays, so that a stopped delivery
	// is never sent when such a write forgets one of them.
	if stored.State != notify.DeliveryPending || stored.Owner != d.Owner || stored.Version != d.Version ||
		!stored.LeaseUntil.After(now) {
		return none, fmt.Errorf("read claim of %s: %w: no live claim", d.ID, notify.ErrConflict)
	}

	return stored, nil
}

// Record implements notify.Deliveries.
func (k NotificationStore) Record(ctx context.Context, fence namespace.Fence, a notify.Attempt) error {
	if err := a.Validate(); err != nil {
		return fmt.Errorf("record: %w", err)
	}

	w := scopedWrite{scope: deliveryScope(a.ID), mismatch: notify.ErrNotFound, label: "delivery " + a.ID, entry: nil}

	return k.s.inScopedTx(ctx, fence, w, func(q *db.Queries, scope notify.Scope) error {
		n, err := q.RecordNotificationAttempt(ctx, db.RecordNotificationAttemptParams{
			State: string(a.State), Attempts: int64(a.Attempts), NextAtMs: notifystore.Millis(a.NextAt),
			LastError: a.LastError, DeliveredAtMs: notifystore.Millis(a.DeliveredAt), ID: a.ID,
			Scope: scope.ID().String(), Owner: a.Owner, Version: a.Version, NowMs: a.Now.UnixMilli(),
		})
		if err != nil {
			return fmt.Errorf("record attempt: %w", err)
		}

		if n == 0 {
			return fmt.Errorf("record %s: %w: no live claim", a.ID, notify.ErrConflict)
		}

		return nil
	})
}

// History implements notify.Deliveries.
func (k NotificationStore) History(
	ctx context.Context, scope notify.Scope, id string, after *notify.DeliveryCursor, limit int,
) ([]notify.Delivery, error) {
	var out []notify.Delivery

	// One snapshot, so the subscription and its deliveries come from one state.
	err := k.s.inSnapshotTx(ctx, func(q *db.Queries) error {
		sub, err := q.GetNotificationSubscription(ctx, id)

		switch {
		case err == nil && sub.Scope != scope.ID().String():
			return fmt.Errorf("history of %s: %w", id, notify.ErrNotFound)
		case err != nil && !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("select subscription: %w", err)
		default:
			// The subscription is in the scope, or it was deleted and its history stays.
		}

		if limit <= 0 {
			return nil
		}

		// The after query orders by creation time and ID. A nil cursor reads
		// from the top: every stored creation time is below the maximum, so
		// the row comparison holds for every row.
		afterMs, afterID := int64(math.MaxInt64), "\x7f"
		if after != nil {
			afterMs, afterID = after.CreatedAt.UnixMilli(), after.ID
		}

		rows, listErr := q.ListNotificationDeliveriesOfSubscriptionAfter(ctx,
			db.ListNotificationDeliveriesOfSubscriptionAfterParams{
				Scope: scope.ID().String(), SubscriptionID: id,
				AfterMs: afterMs, AfterID: afterID, MaxRows: rowLimit(limit),
			})
		if listErr != nil {
			return fmt.Errorf("select deliveries: %w", listErr)
		}

		stored := make([]notifystore.DeliveryRow, 0, len(rows))
		for i := range rows {
			r := &rows[i]
			stored = append(stored, notifystore.DeliveryRow{
				ID: r.ID, Scope: r.Scope, ScopeName: r.ScopeName, NotificationID: r.NotificationID,
				SubscriptionID: r.SubscriptionID, SinkID: r.SinkID, Contact: r.Contact,
				Principal: r.Principal, State: r.State, Attempts: r.Attempts,
				CreatedAtMs: r.CreatedAtMs, Redeliveries: r.Redeliveries, NextAtMs: r.NextAtMs,
				LastError: r.LastError, DeliveredAtMs: r.DeliveredAtMs, Owner: r.Owner,
				LeaseUntilMs: r.LeaseUntilMs, Version: r.Version,
			})
		}

		out, err = deliveriesOf(stored)

		return err
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// CountBefore implements notify.Deliveries.
func (k NotificationStore) CountBefore(
	ctx context.Context, scope notify.Scope, id string, after *notify.DeliveryCursor, maxCount int,
) (int, error) {
	var count int64

	// One snapshot, so the subscription and its deliveries come from one state.
	err := k.s.inSnapshotTx(ctx, func(q *db.Queries) error {
		sub, err := q.GetNotificationSubscription(ctx, id)

		switch {
		case err == nil && sub.Scope != scope.ID().String():
			return fmt.Errorf("count deliveries of %s: %w", id, notify.ErrNotFound)
		case err != nil && !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("select subscription: %w", err)
		default:
			// The subscription is in the scope, or it was deleted and its history stays.
		}

		if after == nil || maxCount <= 0 {
			return nil
		}

		count, err = q.CountNotificationDeliveriesOfSubscriptionBefore(ctx,
			db.CountNotificationDeliveriesOfSubscriptionBeforeParams{
				Scope: scope.ID().String(), SubscriptionID: id,
				AfterMs: after.CreatedAt.UnixMilli(), AfterID: after.ID, MaxRows: rowLimit(maxCount),
			})
		if err != nil {
			return fmt.Errorf("count deliveries: %w", err)
		}

		return nil
	})
	if err != nil {
		return 0, err
	}

	return int(count), nil
}

// Redeliver implements notify.Deliveries.
func (k NotificationStore) Redeliver(
	ctx context.Context, id string, now time.Time, fence namespace.Fence, e audit.Entry,
) (notify.Delivery, notify.Sink, error) {
	var out notifystore.Redelivery

	base := e
	w := scopedWrite{scope: deliveryScope(id), mismatch: notify.ErrNotFound, label: "delivery " + id, entry: &e}

	err := k.s.inScopedTx(ctx, fence, w, func(q *db.Queries, scope notify.Scope) error {
		row, err := q.GetNotificationDelivery(ctx, id)
		if err != nil {
			return fmt.Errorf("select delivery: %w", err)
		}

		d, err := notifystore.Delivery(deliveryRow(&row))
		if err != nil {
			return fmt.Errorf("delivery %s: %w", id, err)
		}

		if refusal := checkRedeliver(d, now); refusal != nil {
			return refusal
		}

		// A write of the sink stops its subscriptions and then skips the pending
		// deliveries. The lock comes before the read of the subscription and of the
		// sink. So that write ends before this one starts to read, or it sees the
		// pending delivery of this one.
		//
		// Defense in depth: this lock stays also where the audit entry of a write
		// locks the row of the namespace, and it does not rely on that lock.
		if lockErr := lockSubscription(ctx, q, d.Subscription); lockErr != nil {
			return lockErr
		}

		sends, err := subscriptionSends(ctx, q, d)
		if err != nil {
			return err
		}

		if !sends {
			return fmt.Errorf("redeliver %s: %w: the subscription no longer sends it", d.ID, notify.ErrConflict)
		}

		if e, err = notifystore.RedeliveryEntry(base, d); err != nil {
			return fmt.Errorf("redeliver %s: %w", id, err)
		}

		out, err = k.redelivered(ctx, q, id, scope)

		return err
	})
	if err != nil {
		return notify.Delivery{}, notify.Sink{}, err
	}

	return out.Delivery, out.Sink, nil
}

// redelivered makes the delivery id pending in the transaction of q. It reads the
// stored delivery and its sink, and gives them to the Completion of ctx. A sink that
// is gone or fails its checks refuses nothing here: the attempt then stops the
// delivery and records why. A delivery to a contact goes to a person, so it names no
// sink, also when its row holds the ID of one.
func (k NotificationStore) redelivered(
	ctx context.Context, q *db.Queries, id string, scope notify.Scope,
) (notifystore.Redelivery, error) {
	var none notifystore.Redelivery

	if err := redeliverRow(ctx, q, id, scope); err != nil {
		return none, err
	}

	row, err := q.GetNotificationDelivery(ctx, id)
	if err != nil {
		return none, fmt.Errorf("select the stored delivery: %w", err)
	}

	d, err := notifystore.Delivery(deliveryRow(&row))
	if err != nil {
		return none, fmt.Errorf("delivery %s: %w", id, err)
	}

	out := notifystore.Redelivery{Delivery: d, Sink: none.Sink}

	if d.Sink != "" && d.Contact == "" {
		out.Sink, _, err = k.claimedSink(ctx, q, scope, d.Sink)
		if err != nil && !errors.Is(err, notify.ErrPermanent) {
			return none, err
		}
	}

	return out, finishCompletion(ctx, q, out)
}

// redeliverRow runs the update of a redeliver of the delivery id in scope. The
// update alone refuses a delivery that is pending or that has MaxAttempts
// redeliveries, with notify.ErrConflict. The caller has checked this in Go too;
// the limit here stays as a second layer.
func redeliverRow(ctx context.Context, q *db.Queries, id string, scope notify.Scope) error {
	n, err := q.RedeliverNotificationDelivery(ctx, db.RedeliverNotificationDeliveryParams{
		ID: id, Scope: scope.ID().String(), MaxRedeliveries: notify.MaxAttempts,
	})
	if err != nil {
		return fmt.Errorf("redeliver: update delivery: %w", err)
	}

	if n == 0 {
		return fmt.Errorf(
			"redeliver %s: %w: the delivery is pending or has no redeliveries left", id, notify.ErrConflict,
		)
	}

	return nil
}

// lockSubscription locks the row of the subscription id FOR SHARE until the
// transaction ends. An empty id and a subscription that is gone have no row.
func lockSubscription(ctx context.Context, q *db.Queries, id string) error {
	if id == "" {
		return nil
	}

	_, err := q.GetNotificationSubscriptionVersionForShare(ctx, id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("lock subscription: %w", err)
	}

	return nil
}

// checkRedeliver returns the refusal of a redeliver of d at now, or nil. The
// limit check comes before the too-soon check.
func checkRedeliver(d notify.Delivery, now time.Time) error {
	switch {
	case d.State == notify.DeliveryPending:
		return fmt.Errorf("redeliver %s: %w: the delivery is pending", d.ID, notify.ErrConflict)
	case d.Redeliveries >= notify.MaxAttempts:
		return fmt.Errorf("redeliver %s: %w", d.ID, notify.ErrRedeliverLimit)
	default:
		// Defense in depth: Delivery.Validate refuses a stopped delivery with no
		// time on the read; this check stays so that a delivery with no time
		// never gets a redeliverable time of year 1.
		at, ok := notify.RedeliverableAt(d)
		if !ok {
			return fmt.Errorf("redeliver %s: %w: the delivery stopped with no time", d.ID, notifystore.ErrCorrupt)
		}

		if now.Before(at) {
			return fmt.Errorf("redeliver %s: %w", d.ID, &notify.TooSoonError{Wait: at.Sub(now)})
		}

		return nil
	}
}

// subscriptionSends reports whether the stored subscription of d still sends it,
// so a delivery from before a change of the sink or of the subscription never
// goes to the new place. A delivery with no subscription passes.
func subscriptionSends(ctx context.Context, q *db.Queries, d notify.Delivery) (bool, error) {
	if d.Subscription == "" {
		return true, nil
	}

	var sub notify.Subscription

	row, err := q.GetNotificationSubscription(ctx, d.Subscription)

	switch {
	case err == nil:
		subs, convErr := subscriptionsOf([]notifystore.SubscriptionRow{{
			ID: row.ID, Scope: row.Scope, ScopeName: row.ScopeName, SinkID: row.SinkID, Types: row.Types,
			Objects: row.Objects, Tools: row.Tools, MinSeverity: row.MinSeverity, State: row.State, Reason: row.Reason,
			CreatedBy: row.CreatedBy, Version: row.Version,
		}})
		if convErr != nil {
			return false, convErr
		}

		sub = subs[0]
	case !errors.Is(err, pgx.ErrNoRows):
		return false, fmt.Errorf("select subscription: %w", err)
	default:
		// The subscription is gone, and the zero subscription sends nothing.
	}

	return notify.SendsFor(sub, d), nil
}
