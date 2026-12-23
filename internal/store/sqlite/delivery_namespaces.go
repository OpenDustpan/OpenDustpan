package sqlite

import (
	"context"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/internal/store/triggerstore"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func (t triggers) dueNamespaces(
	ctx context.Context,
	after namespace.ID,
	limit int,
) ([]triggerstore.DueNamespace, error) {
	if err := triggerstore.CheckDuePage(after, limit); err != nil {
		return nil, err
	}
	t.s.mu.RLock()
	defer t.s.mu.RUnlock()
	now, err := storeNow(ctx, t.s.queries)
	if err != nil {
		return nil, namespace.ErrUnavailable
	}
	return dueNamespacesAt(ctx, t.s.queries, after, limit, now)
}

func dueNamespacesAt(
	ctx context.Context,
	q *db.Queries,
	after namespace.ID,
	limit int,
	now int64,
) ([]triggerstore.DueNamespace, error) {
	rows, err := q.ListDueFollowsNamespaces(ctx, db.ListDueFollowsNamespacesParams{
		AfterID: after.String(), NowMs: now, MaxRows: int64(limit),
	})
	if err != nil {
		return nil, namespace.ErrUnavailable
	}
	page := make([]triggerstore.DueNamespace, 0, len(rows))
	for _, row := range rows {
		ns, err := triggerstore.ParseDueNamespace(row.ID, row.Name)
		if err != nil {
			return nil, err
		}
		page = append(page, ns)
	}
	return page, nil
}
