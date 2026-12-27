package sqlite

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// CreateNamespacePrincipal implements principal.Store.
func (s *Store) CreateNamespacePrincipal(
	ctx context.Context, p principal.Principal, fence namespace.Fence, e audit.Entry,
) error {
	if err := principalFence(p.Namespace, fence); err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inFencedAuditedTx(ctx, fence, &e, func(q *db.Queries) error {
		return insertPrincipal(ctx, q, p)
	})
}

// ListNamespacePrincipals implements principal.Store. It reads the page and
// the total in one transaction.
func (s *Store) ListNamespacePrincipals(
	ctx context.Context, ns namespace.Name, pq principal.Query,
) ([]principal.Principal, int64, error) {
	if ns == "" {
		return nil, 0, fmt.Errorf("%w: no namespace", principal.ErrInvalid)
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return listPage(ctx, s, pq, pageReads[db.ListNamespacePrincipalsRow, principal.Principal]{
		list: func(ctx context.Context, q *db.Queries, pq principal.Query) ([]db.ListNamespacePrincipalsRow, error) {
			return listNamespacePrincipalRows(ctx, q, ns, pq)
		},
		count: func(ctx context.Context, q *db.Queries, pq principal.Query) (int64, error) {
			return countNamespacePrincipalRows(ctx, q, ns, pq)
		},
		conv: principalFromNamespaceList,
	})
}

// listNamespacePrincipalRows reads one page of the principals of ns.
func listNamespacePrincipalRows(
	ctx context.Context, q *db.Queries, ns namespace.Name, pq principal.Query,
) ([]db.ListNamespacePrincipalsRow, error) {
	return q.ListNamespacePrincipals(ctx, db.ListNamespacePrincipalsParams{
		After: pq.After, Low: pq.Low, High: pq.High, Namespace: ns.String(), RowLimit: int64(pq.Limit),
	})
}

func countNamespacePrincipalRows(
	ctx context.Context, q *db.Queries, ns namespace.Name, pq principal.Query,
) (int64, error) {
	return q.CountNamespacePrincipals(ctx, db.CountNamespacePrincipalsParams{
		Low: pq.Low, High: pq.High, Namespace: ns.String(),
	})
}

// UpdateNamespacePrincipal implements principal.Store.
func (s *Store) UpdateNamespacePrincipal(
	ctx context.Context, p principal.Principal, fence namespace.Fence, e audit.Entry,
) error {
	if err := principalFence(p.Namespace, fence); err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inFencedAuditedTx(ctx, fence, &e, func(q *db.Queries) error {
		return updatePrincipalRow(ctx, q, p, p.Namespace)
	})
}

// DeleteNamespacePrincipal implements principal.Store. It ends the
// principal, its grants and the grants on it in the transaction of the
// entry. A principal of a namespace is a member of no group.
func (s *Store) DeleteNamespacePrincipal(
	ctx context.Context, id string, fence namespace.Fence, e audit.Entry,
) error {
	// Defense in depth: inFencedAuditedTx checks the entry against the fence,
	// and the fenced transaction checks the fence too. This check stays so
	// that an empty namespace is refused before the transaction starts. It
	// does not rely on those layers.
	if err := principalFence(fence.Namespace, fence); err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	ns := fence.Namespace

	return s.inFencedAuditedTx(
		ctx,
		fence,
		&e,
		s.endRecordTx(ctx, e, access.Subject{Kind: access.SubjectPrincipal, ID: id}, ending{
			record: func(q *db.Queries, at int64) (int64, error) {
				// Defense in depth: the service and the HTTP handler send a
				// break-glass account to DeleteNamespaceBreakGlassWithNotice.
				// This check stays so that a caller of the store cannot
				// delete one without its notice. It does not rely on those
				// layers.
				if err := refusePlainBreakGlassDelete(ctx, q, id); err != nil {
					return 0, err
				}

				return endPrincipal(ctx, q, id, ns, at)
			},
			members: func(q *db.Queries, at int64) error { return endPrincipalMemberships(ctx, q, id, at) },
		}),
	)
}

// principalFence returns ErrInvalid when fence does not name the namespace
// ns of a principal of a namespace.
func principalFence(ns namespace.Name, fence namespace.Fence) error {
	if ns == "" || fence.Namespace != ns {
		return fmt.Errorf("%w: the fence does not name the namespace of the principal", principal.ErrInvalid)
	}

	return nil
}
