package sqlite

import (
	"context"
	"database/sql"

	pe "opendustpan.org/opendustpan/internal/previewexemption"
	"opendustpan.org/opendustpan/internal/store/previewstore"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// PreviewExemptions returns the fenced management store.
func (s *Store) PreviewExemptions() previewstore.Store {
	return previewstore.Store{Run: s.runPreviewExemption}
}

func (s *Store) runPreviewExemption(
	ctx context.Context,
	f namespace.Fence,
	e *audit.Entry,
	fn func(previewstore.Tx) error,
) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	run := func(q *db.Queries) error { return fn(previewTx{q: q}) }
	if e == nil {
		return s.inFencedTx(ctx, f, run)
	}
	return s.inFencedAuditedTx(ctx, f, e, run)
}

type previewTx struct{ q *db.Queries }

func (tx previewTx) Bound(ctx context.Context, name namespace.Name, scope pe.Scope) bool {
	ns, err := tx.q.GetNamespace(ctx, name.String())
	if err != nil || ns.ID != scope.NamespaceID {
		return false
	}
	n, err := tx.q.PreviewExemptionUnit(ctx, db.PreviewExemptionUnitParams{Namespace: name.String(), ID: scope.UnitID})
	return err == nil && n == 1
}

func (tx previewTx) Active(ctx context.Context, id, ns string) bool {
	got, err := tx.q.PreviewExemptionPrincipal(
		ctx,
		db.PreviewExemptionPrincipalParams{ID: id, ScopeID: sql.NullString{String: ns, Valid: true}},
	)
	return err == nil && got == id
}

func (tx previewTx) Rows(ctx context.Context, s pe.Scope) ([]previewstore.Row, error) {
	rows, err := tx.q.ListPreviewExemptions(
		ctx,
		db.ListPreviewExemptionsParams{
			NamespaceID: s.NamespaceID,
			UnitID:      s.UnitID,
			RuleID:      s.RuleID,
			Revision:    s.Revision,
			ClassID:     s.ClassID,
		},
	)
	if err != nil {
		return nil, pe.ErrUnavailable
	}
	out := make([]previewstore.Row, len(rows))
	for i := range rows {
		out[i] = previewstore.Row(rows[i])
	}
	return out, nil
}

func (tx previewTx) Insert(ctx context.Context, row previewstore.Row) (int64, error) {
	return tx.q.InsertPreviewExemption(ctx, db.InsertPreviewExemptionParams(row))
}

func (tx previewTx) Revoke(ctx context.Context, row previewstore.Row) (int64, error) {
	return tx.q.RevokePreviewExemption(
		ctx,
		db.RevokePreviewExemptionParams{NamespaceID: row.NamespaceID, ID: row.ID, RevokedAtMs: row.RevokedAtMs},
	)
}
