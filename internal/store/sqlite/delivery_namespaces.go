package sqlite

import (
	"context"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/internal/store/triggerstore"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func (t triggers) dueNamespaces(ctx context.Context, round triggerstore.DueRound) (triggerstore.DuePage, error) {
	if err := round.Check(); err != nil {
		return triggerstore.DuePage{}, err
	}
	t.s.mu.RLock()
	defer t.s.mu.RUnlock()

	now, err := storeNow(ctx, t.s.queries)
	if err != nil {
		return triggerstore.DuePage{}, namespace.ErrUnavailable
	}

	return dueNamespacesAt(ctx, t.s.queries, round, now)
}

func dueNamespacesAt(
	ctx context.Context,
	q *db.Queries,
	round triggerstore.DueRound,
	now int64,
) (triggerstore.DuePage, error) {
	rows, err := q.ListDueFollowsNamespaces(ctx, db.ListDueFollowsNamespacesParams{
		AfterID: string(round.After), Home: round.Home.String(), NowMs: now, MaxRows: int64(round.Limit),
	})
	if err != nil {
		return triggerstore.DuePage{}, namespace.ErrUnavailable
	}

	var page triggerstore.DuePage
	for _, row := range rows {
		page.Add(row.ID, row.Name)
	}

	return page, nil
}
