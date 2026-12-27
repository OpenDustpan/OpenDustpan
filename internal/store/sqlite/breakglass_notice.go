package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/notifystore"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

var _ principal.BreakGlassNoticeStore = (*Store)(nil)

// DisableBreakGlassWithNotice commits the revocation, audit and both outboxes
// under the server audit lock, also in maintenance mode.
func (s *Store) DisableBreakGlassWithNotice(
	ctx context.Context,
	id string,
	e audit.Entry,
	n notify.Notification,
) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := notifystore.CheckDisable(id, e, n); err != nil {
		return err
	}
	rev := revocation{kind: maintenance.RevokedPrincipal, target: id, endReason: ""}
	return s.inRevokingTxOf(ctx, &e, rev, guardSiteAdministrator(ctx, s.currentSignInFacts(), func(q *db.Queries) error {
		if err := checkDisableActor(ctx, q, e, n); err != nil {
			return err
		}
		row, err := disableTarget(ctx, q, id)
		if err != nil {
			return err
		}
		if !row.BreakGlass {
			return principal.ErrNotBreakGlass
		}
		if err := disablePrincipalRow(ctx, q, id, codec.Millis(e.At)); err != nil {
			return err
		}
		return writeDisableNotices(ctx, q, row, &e, n)
	}))
}

func checkDisableActor(ctx context.Context, q *db.Queries, e audit.Entry, n notify.Notification) error {
	row, err := q.GetPrincipalBySubject(ctx, e.Subject)
	if errors.Is(err, sql.ErrNoRows) {
		return notifystore.CheckActor(e, n, nil)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", principal.ErrBreakGlassActorRefused, err)
	}
	p := principalOf(principalRow(row))
	return notifystore.CheckActor(e, n, &p)
}

func disableTarget(ctx context.Context, q *db.Queries, id string) (db.GetPrincipalDisableTargetRow, error) {
	row, err := q.GetPrincipalDisableTarget(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return row, principal.ErrNotFound
	}
	if err != nil {
		return row, fmt.Errorf("read disable target: %w", err)
	}
	return row, nil
}

// checkExpiryOwner binds the stored expiry to the account that changed.
// Defense in depth: a restored record can bypass the sign-in owner check.
func checkExpiryOwner(ctx context.Context, q *db.Queries, id, object string) error {
	if object != tempadmin.Ref(id) {
		return principal.ErrBreakGlassNoticeFailed
	}
	rec, err := q.GetTempAdmin(ctx, id)
	if err != nil {
		return fmt.Errorf("%w: read expiry: %w", principal.ErrBreakGlassNoticeFailed, err)
	}
	owner, err := q.GetPrincipalBySubject(ctx, rec.Subject)
	if err != nil {
		return fmt.Errorf("%w: read expiry owner: %w", principal.ErrBreakGlassNoticeFailed, err)
	}
	if owner.ID != id || rec.PrincipalID != id {
		return principal.ErrBreakGlassNoticeFailed
	}
	return nil
}

func checkOrphanExpiry(ctx context.Context, q *db.Queries, id string) error {
	row, err := disableTarget(ctx, q, id)
	if err != nil {
		return err
	}
	if row.BreakGlass {
		return principal.ErrBreakGlassNoticeFailed
	}
	return nil
}

func expiryDisableNotice(ctx context.Context, q *db.Queries, id string, e *audit.Entry, disabled int64) error {
	if disabled == 0 {
		return nil
	}
	row, err := disableTarget(ctx, q, id)
	if err != nil || !row.BreakGlass {
		return err
	}
	if ownerErr := checkExpiryOwner(ctx, q, id, e.Object); ownerErr != nil {
		return ownerErr
	}
	n, err := notifystore.ExpiryDisable(id, e.At)
	if err != nil {
		return err
	}
	return writeDisableNotices(ctx, q, row, e, n)
}

func replayDisableNotice(
	ctx context.Context,
	q *db.Queries,
	r maintenance.Revocation,
	restore backup.RestoreID,
	e *audit.Entry,
) error {
	if e.Outcome != audit.OutcomeSuccess {
		return nil
	}
	row, err := disableTarget(ctx, q, r.Target)
	if err != nil || !row.BreakGlass {
		return err
	}
	if r.Kind == maintenance.RevokedTempAdmin {
		if ownerErr := checkExpiryOwner(ctx, q, r.Target, r.Object); ownerErr != nil {
			return ownerErr
		}
	}
	n, err := notifystore.ReplayDisable(r, restore)
	if err != nil {
		return err
	}
	return writeDisableNotices(ctx, q, row, e, n)
}

func disableNamespace(
	ctx context.Context,
	q *db.Queries,
	row db.GetPrincipalDisableTargetRow,
) (namespace.ID, namespace.Name, error) {
	if !row.NamespaceID.Valid {
		return "", "", nil
	}
	id, err := namespace.ParseID(row.NamespaceID.String)
	if err != nil {
		return "", "", namespace.ErrNotFound
	}
	ns, err := q.GetNamespaceByID(ctx, id.String())
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", namespace.ErrNotFound
	}
	if err != nil {
		return "", "", fmt.Errorf("read disable namespace: %w", err)
	}
	name, err := namespace.ParseName(ns.Name)
	if err != nil {
		return "", "", namespace.ErrNotFound
	}
	// Defense in depth: the count uses a name. Bind that name to the
	// stored ID again before counting or routing a restored row.
	current, err := q.GetNamespaceID(ctx, ns.Name)
	if errors.Is(err, sql.ErrNoRows) || err == nil && current != id.String() {
		return "", "", namespace.ErrNotFound
	}
	if err != nil {
		return "", "", fmt.Errorf("check disable namespace: %w", err)
	}
	return id, name, nil
}

func writeDisableNotices(
	ctx context.Context,
	q *db.Queries,
	row db.GetPrincipalDisableTargetRow,
	e *audit.Entry,
	n notify.Notification,
) error {
	if row.Kind != string(principal.KindPerson) || row.Source != string(principal.SourceLocal) {
		return principal.ErrNotBreakGlass
	}
	id, name, err := disableNamespace(ctx, q, row)
	if err != nil {
		return fmt.Errorf("%w: %w", principal.ErrBreakGlassNoticeFailed, err)
	}
	count, err := (writeCounter{q: q, at: e.At}).CountWorkingInScope(ctx, name)
	if err != nil {
		return fmt.Errorf("%w: %w", principal.ErrBreakGlassNoticeFailed, err)
	}
	n = notifystore.CompleteDisable(e, n, id, count)
	if err = appendDisableNotice(ctx, q, n); err != nil {
		return fmt.Errorf("%w: %w", principal.ErrBreakGlassNoticeFailed, err)
	}
	if id != "" {
		if err = appendBreakGlassNamespaceNotice(ctx, q, id, name, n); err != nil {
			return fmt.Errorf("%w: %w", principal.ErrBreakGlassNoticeFailed, err)
		}
	}
	return nil
}

func appendBreakGlassNamespaceNotice(
	ctx context.Context,
	q *db.Queries,
	id namespace.ID,
	name namespace.Name,
	n notify.Notification,
) error {
	n.Scope = notify.NewNamespaceScope(id, name)
	n.ID = ident.NewID(notify.IDPrefix)
	// Defense in depth: do not rely on the namespace lookup to reject
	// a missing ID before the copy reaches the outbox.
	if n.Validate() != nil {
		return notify.ErrInvalid
	}
	return appendDisableNotice(ctx, q, n)
}

func appendDisableNotice(ctx context.Context, q *db.Queries, n notify.Notification) error {
	if n.Attributes[principal.NoticeAttrRestoreID] == "" {
		exists, err := q.CountNotificationsByID(ctx, n.ID)
		if err != nil {
			return fmt.Errorf("check disable notice ID: %w", err)
		}
		if exists != 0 {
			return principal.ErrBreakGlassNoticeFailed
		}
	}
	if err := appendNotifications(ctx, q, n.Scope, []notify.Notification{n}); err != nil {
		return err
	}
	// A replay can reuse an existing key. A live disable must prove the
	// append did not skip its key, even after a concurrent insert.
	if n.Attributes[principal.NoticeAttrRestoreID] != "" {
		return nil
	}
	got, err := q.GetNotificationIDByDedupe(
		ctx,
		db.GetNotificationIDByDedupeParams{Scope: n.Scope.ID().String(), DedupeKey: n.DedupeKey},
	)
	if err != nil {
		return fmt.Errorf("check disable notice: %w", err)
	}
	if got != n.ID {
		return principal.ErrBreakGlassNoticeFailed
	}
	return nil
}
