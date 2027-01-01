package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/notifystore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

// DeleteBreakGlassWithNotice implements principal.BreakGlassNoticeStore. It
// ends the break-glass account id of the installation, writes e and appends
// the notices in one transaction, under the lock of the scope @server. The
// write transaction refuses the delete in maintenance mode.
func (s *Store) DeleteBreakGlassWithNotice(ctx context.Context, id string, e audit.Entry, n notify.Notification) error {
	if err := notifystore.CheckDelete(id, audit.ServerScope, e, n); err != nil {
		return err
	}

	return s.inAuditedTxOf(ctx, &e, func(tx serverAuditTx) error {
		return s.deleteBreakGlassTx(ctx, tx.q, breakGlassDelete{
			id: id, ns: "", e: &e, n: n,
			lock: func(s access.Subject) (subjectGrantLocks, error) { return lockGrantNamespaces(ctx, tx, s) },
		})
	})
}

// DeleteNamespaceBreakGlassWithNotice implements
// principal.BreakGlassNoticeStore. The transaction takes the advisory lock of
// the scope @server first, then the namespace row of fence, and checks the
// fence. A disable with notice holds the same lock of @server, so a parallel
// disable and delete cannot both pass the check of the last enabled account.
func (s *Store) DeleteNamespaceBreakGlassWithNotice(
	ctx context.Context, id string, fence namespace.Fence, e audit.Entry, n notify.Notification,
) error {
	// Defense in depth: inLockedFencedAuditedTxOf checks the entry against
	// the fence, and the transaction checks the fence and the namespace of
	// the row too. This check stays so that an empty namespace is refused
	// before the transaction starts. It does not rely on those layers.
	if err := principalFence(fence.Namespace, fence); err != nil {
		return err
	}

	if err := notifystore.CheckDelete(id, fence.Namespace, e, n); err != nil {
		return err
	}

	return s.inLockedFencedAuditedTxOf(ctx, fence, &e, func(q *db.Queries) error {
		return s.deleteBreakGlassTx(ctx, q, breakGlassDelete{
			id: id, ns: fence.Namespace, e: &e, n: n,
			lock: func(s access.Subject) (subjectGrantLocks, error) { return ownNamespaceLocks(s), nil },
		})
	})
}

// deleteBreakGlassTx is the body of a break-glass delete: it checks the actor
// and the target, ends the account in the scope ns ("" for the installation)
// with the checks of the last enabled account, and then appends the notices.
// The floor check comes before the append, so the lock of the outbox never
// orders two writers.
// breakGlassDelete is the input of deleteBreakGlassTx: the account id, the
// scope ns ("" for the installation), the entry that the transaction appends,
// the notice, and lock, which takes the locks of the namespaces of the grants.
type breakGlassDelete struct {
	lock func(s access.Subject) (subjectGrantLocks, error)
	e    *audit.Entry
	n    notify.Notification
	id   string
	ns   namespace.Name
}

func (s *Store) deleteBreakGlassTx(ctx context.Context, q *db.Queries, d breakGlassDelete) error {
	id, ns, e, n := d.id, d.ns, d.e, d.n

	if err := checkDisableActor(ctx, q, *e, n); err != nil {
		return err
	}

	// The read of the account locks its row, so the locks of the namespaces come
	// before it.
	locks, err := d.lock(access.Subject{Kind: access.SubjectPrincipal, ID: id})
	if err != nil {
		return err
	}

	row, err := disableTarget(ctx, q, id)
	if err != nil {
		return err
	}

	if !row.BreakGlass {
		return principal.ErrNotBreakGlass
	}

	if scopeErr := checkDeleteScope(ctx, q, row, ns); scopeErr != nil {
		return scopeErr
	}

	endErr := s.endLockedRecord(ctx, q, *e, locks, ending{
		record: func(q *db.Queries, at int64) (int64, error) {
			if ns == "" {
				return endInstallationPrincipal(ctx, q, id, at)
			}

			return endPrincipal(ctx, q, id, ns, at)
		},
		members: func(q *db.Queries, at int64) error { return endPrincipalMemberships(ctx, q, id, at) },
	})
	if endErr != nil {
		return endErr
	}

	return writeDisableNotices(ctx, q, row, e, n)
}

// checkDeleteScope returns ErrInvalid when the stored namespace of row is not
// ns: an account of a namespace through the installation method, or an
// account of the installation or of another namespace through the fence of
// ns. It reads the stored namespace ID, never a label.
func checkDeleteScope(
	ctx context.Context,
	q *db.Queries,
	row db.GetPrincipalDisableTargetRow,
	ns namespace.Name,
) error {
	if ns == "" {
		if row.NamespaceID.Valid {
			return fmt.Errorf("%w: the account belongs to a namespace", principal.ErrInvalid)
		}

		return nil
	}

	if !row.NamespaceID.Valid {
		return fmt.Errorf("%w: the account belongs to the installation", principal.ErrInvalid)
	}

	_, name, err := disableNamespace(ctx, q, row)
	if err != nil {
		return fmt.Errorf("%w: %w", principal.ErrBreakGlassNoticeFailed, err)
	}

	if name != ns {
		return fmt.Errorf("%w: the fence does not name the namespace of the account", principal.ErrInvalid)
	}

	return nil
}

// refusePlainBreakGlassDelete returns ErrBreakGlassNeedsNotice when id is a
// break-glass account. A missing row passes, so the delete reports
// ErrNotFound as before.
func refusePlainBreakGlassDelete(ctx context.Context, q *db.Queries, id string) error {
	row, err := q.GetPrincipalDisableTarget(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read delete target: %w", err)
	}

	if row.BreakGlass {
		return principal.ErrBreakGlassNeedsNotice
	}

	return nil
}
