package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

var _ access.ReviewStore = (*Store)(nil)

// ReviewGrants implements access.ReviewStore. It reads the page and, when
// asked, the count in one transaction.
func (s *Store) ReviewGrants(ctx context.Context, rq access.ReviewQuery) ([]access.ReviewRow, int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	p, err := reviewParams(rq)
	if err != nil {
		return nil, 0, err
	}

	var (
		out   []access.ReviewRow
		total int64
	)

	err = s.inReadTx(ctx, func(q *db.Queries) error {
		rows, listErr := q.ReviewGrants(ctx, p)
		if listErr != nil {
			return fmt.Errorf("select review rows: %w", listErr)
		}

		if out, listErr = reviewRows(rows); listErr != nil {
			return listErr
		}

		if !rq.Count {
			return nil
		}

		total, listErr = q.CountReviewGrants(ctx, db.CountReviewGrantsParams{
			Principal:           p.Principal,
			Expand:              p.Expand,
			History:             p.History,
			ToMs:                p.ToMs,
			FromMs:              p.FromMs,
			AsOfMs:              p.AsOfMs,
			AllGrants:           p.AllGrants,
			Namespace:           p.Namespace,
			Target:              p.Target,
			InsideTargets:       p.InsideTargets,
			Containers:          p.Containers,
			ContainerRoles:      p.ContainerRoles,
			TokenNamespace:      p.TokenNamespace,
			TokenNamespaceRoles: p.TokenNamespaceRoles,
			Subject:             p.Subject,
		})
		if listErr != nil {
			return fmt.Errorf("count review rows: %w", listErr)
		}

		return nil
	})
	if err != nil {
		return nil, 0, err
	}

	return out, total, nil
}

// reviewParams returns the query parameters of one export page.
func reviewParams(rq access.ReviewQuery) (db.ReviewGrantsParams, error) {
	var none db.ReviewGrantsParams

	inside, err := jsonList(rq.Scope.Inside)
	if err != nil {
		return none, err
	}

	containers, err := jsonList(rq.Scope.Containers)
	if err != nil {
		return none, err
	}

	roles, err := jsonList(rq.Scope.ContainerRoles)
	if err != nil {
		return none, err
	}

	tokenRoles, err := jsonList(rq.Scope.TokenNamespaceRoles)
	if err != nil {
		return none, err
	}

	return db.ReviewGrantsParams{
		Principal:           rq.Principal,
		History:             rq.History,
		ToMs:                rq.ToMs,
		FromMs:              rq.FromMs,
		AllGrants:           rq.Scope.All,
		Namespace:           rq.Scope.Namespace,
		Target:              scopeTarget(rq.Scope.Object),
		InsideTargets:       inside,
		Containers:          containers,
		ContainerRoles:      roles,
		TokenNamespace:      rq.Scope.TokenNamespace,
		TokenNamespaceRoles: tokenRoles,
		Subject:             rq.Subject,
		AfterAtMs:           rq.After.AtMs,
		AfterID:             rq.After.ID,
		AfterMemberAtMs:     rq.After.MemberAtMs,
		AfterMemberID:       rq.After.MemberID,
		AsOfMs:              rq.AsOfMs,
		Expand:              rq.Expand,
		RowLimit:            int64(rq.Limit),
	}, nil
}

// CallerGrants implements access.ReviewStore. It reads the page and, when
// asked, the count in one transaction.
func (s *Store) CallerGrants(ctx context.Context, cq access.CallerGrantsQuery) ([]access.ReviewRow, int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	groups, err := jsonList(cq.Groups)
	if err != nil {
		return nil, 0, err
	}

	p := db.CallerGrantsParams{
		AsOfMs: cq.AsOfMs, Principal: cq.Principal, Groups: groups, AfterAtMs: cq.After.AtMs,
		AfterID: cq.After.ID, AfterMemberAtMs: cq.After.MemberAtMs, AfterMemberID: cq.After.MemberID,
		RowLimit: int64(cq.Limit),
	}

	var (
		out   []access.ReviewRow
		total int64
	)

	err = s.inReadTx(ctx, func(q *db.Queries) error {
		rows, listErr := q.CallerGrants(ctx, p)
		if listErr != nil {
			return fmt.Errorf("select caller grants: %w", listErr)
		}

		if out, listErr = callerGrantRows(rows); listErr != nil {
			return listErr
		}

		if !cq.Count {
			return nil
		}

		total, listErr = q.CountCallerGrants(ctx, db.CountCallerGrantsParams{
			Principal: p.Principal, AsOfMs: p.AsOfMs, Groups: p.Groups,
		})
		if listErr != nil {
			return fmt.Errorf("count caller grants: %w", listErr)
		}

		return nil
	})
	if err != nil {
		return nil, 0, err
	}

	return out, total, nil
}

// reviewRows maps the rows of one export page.
func reviewRows(rows []db.ReviewGrantsRow) ([]access.ReviewRow, error) {
	out := make([]access.ReviewRow, 0, len(rows))

	for i := range rows {
		row, err := reviewRow(&rows[i])
		if err != nil {
			return nil, err
		}

		out = append(out, row)
	}

	return out, nil
}

// callerGrantRows maps the rows of one page of the grants of a caller. A
// caller-grants row has the columns of an export row, so each row maps in
// place, with no copy of the page.
func callerGrantRows(rows []db.CallerGrantsRow) ([]access.ReviewRow, error) {
	out := make([]access.ReviewRow, 0, len(rows))

	for i := range rows {
		row, err := reviewRow((*db.ReviewGrantsRow)(&rows[i]))
		if err != nil {
			return nil, err
		}

		out = append(out, row)
	}

	return out, nil
}

// reviewRow maps one row of an export page.
func reviewRow(r *db.ReviewGrantsRow) (access.ReviewRow, error) {
	g, err := fromGrantRow(db.GetGrantRow{
		ID: r.ID, Subject: r.Subject, SubjectKind: r.SubjectKind, SubjectID: r.SubjectID,
		Role: r.Role, Object: r.Object, Target: r.Target, ObjectKind: "", Namespace: "", Condition: r.Condition,
		CreatedAtMs: r.CreatedAtMs, CreatedBy: r.CreatedBy, ExpiresAtMs: r.ExpiresAtMs,
	})
	if err != nil {
		return access.ReviewRow{}, err
	}

	row := access.ReviewRow{
		RevokedAt:    optionalTime(r.RevokedAtMs),
		LastAccessAt: nil,
		MemberCount:  nil,
		Via:          nil,
		SubjectName:  r.SubjectName,
		RevokedBy:    r.RevokedBy,
		Grant:        g,
		// The service fills the last access with one lookup for the
		// page.
		LastAccessTracked: false,
	}

	if g.Subject.Kind == access.SubjectGroup {
		n := r.MemberCount
		row.MemberCount = &n
	}

	if r.MemberID != "" {
		// Defense in depth: the write path validates the source too; this check stays so that
		// a row written by another version or by hand cannot show as a known source.
		source, parseErr := principal.ParseMembershipSource(r.MemberSource)
		if parseErr != nil {
			return access.ReviewRow{}, fmt.Errorf("%w: group %q", access.ErrStoredSource, r.SubjectID)
		}

		row.Via = &access.Membership{
			AddedAt: codec.FromMillis(r.MemberAddedAtMs), RemovedAt: optionalTime(r.MemberRemovedAtMs),
			PrincipalID: r.MemberID, PrincipalSubject: r.MemberSubject,
			Source: string(source), SourceID: r.MemberSourceID, Suspended: r.MemberSuspended != 0,
		}
	}

	return row, nil
}

// optionalTime maps a nullable time in Unix milliseconds.
func optionalTime(ms sql.NullInt64) *time.Time {
	if !ms.Valid {
		return nil
	}

	t := codec.FromMillis(ms.Int64)

	return &t
}

// jsonList encodes a list as the JSON array that json_each reads.
func jsonList(items []string) (string, error) {
	if items == nil {
		items = []string{}
	}

	b, err := json.Marshal(items)
	if err != nil {
		return "", fmt.Errorf("encode list: %w", err)
	}

	return string(b), nil
}

// scopeTarget returns the target of the object of a review scope, or ""
// for no object, or for a unit with no stable ID: "" matches no grant.
func scopeTarget(obj identity.Object) string {
	if obj.String() == "" {
		return ""
	}

	target, err := targetOf(obj)
	if err != nil {
		return ""
	}

	return target
}

// ReviewUnits implements access.ReviewStore: the stacks and the workspaces
// of units, deleted ones included, keyed by reference. It reads each unit in
// the namespace of its reference, so the ID of a unit of another namespace
// returns nothing. It runs two queries for each namespace in units.
func (s *Store) ReviewUnits(ctx context.Context, units []access.UnitRef) (map[access.UnitRef]access.UnitState, error) {
	byNamespace := make(map[string][]string)

	for _, unit := range units {
		ns := string(unit.Namespace)
		byNamespace[ns] = append(byNamespace[ns], unit.ID)
	}

	out := make(map[access.UnitRef]access.UnitState, len(units))

	s.mu.RLock()
	defer s.mu.RUnlock()

	for _, ns := range slices.Sorted(maps.Keys(byNamespace)) {
		split := splitUnitIDs(byNamespace[ns])

		if err := s.reviewStacks(ctx, ns, split.stacks, out); err != nil {
			return nil, err
		}

		if err := s.reviewWorkspaces(ctx, ns, split.workspaces, out); err != nil {
			return nil, err
		}
	}

	return out, nil
}

// reviewStacks puts the state of each stack with an ID in ids and in the
// namespace ns in out.
func (s *Store) reviewStacks(
	ctx context.Context, ns string, ids []string, out map[access.UnitRef]access.UnitState,
) error {
	if len(ids) == 0 {
		return nil
	}

	rows, err := s.queries.ReviewStacksByIDs(ctx, db.ReviewStacksByIDsParams{Namespace: ns, Ids: ids})
	if err != nil {
		return fmt.Errorf("read stacks of grants: %w", err)
	}

	// Defense in depth: the query selects by namespace. This filter stays so
	// that a change of the query cannot return a unit of another namespace. It
	// does not rely on the query.
	rows = keepNamespace(ns, rows, func(r *db.ReviewStacksByIDsRow) string { return r.Namespace })

	for i := range rows {
		obj, objErr := unitObject(pulumiTool, rows[i].Namespace, rows[i].Project+"/"+rows[i].Name)
		if objErr != nil {
			return objErr
		}

		ref := access.UnitRef{ID: rows[i].ID, Namespace: namespace.Name(ns)}
		out[ref] = access.UnitState{Object: obj.WithUnitID(rows[i].ID), Deleted: rows[i].DeletedAtMs.Valid}
	}

	return nil
}

// reviewWorkspaces puts the state of each workspace with an ID in ids and in
// the namespace ns in out.
func (s *Store) reviewWorkspaces(
	ctx context.Context, ns string, ids []string, out map[access.UnitRef]access.UnitState,
) error {
	if len(ids) == 0 {
		return nil
	}

	rows, err := s.queries.ReviewWorkspacesByIDs(ctx, db.ReviewWorkspacesByIDsParams{Namespace: ns, Ids: ids})
	if err != nil {
		return fmt.Errorf("read workspaces of grants: %w", err)
	}

	// Defense in depth: see reviewStacks.
	rows = keepNamespace(ns, rows, func(r *db.ReviewWorkspacesByIDsRow) string { return r.Namespace })

	for i := range rows {
		obj, objErr := unitObject(opentofuTool, rows[i].Namespace, rows[i].Name)
		if objErr != nil {
			return objErr
		}

		ref := access.UnitRef{ID: rows[i].ID, Namespace: namespace.Name(ns)}
		out[ref] = access.UnitState{Object: obj.WithUnitID(rows[i].ID), Deleted: rows[i].DeletedAtMs.Valid}
	}

	return nil
}

// keepNamespace returns the rows whose namespace, read with namespaceOf, is
// exactly ns. The comparison is exact: acme, ACME, acm, acme-x and the empty
// name are five namespaces.
func keepNamespace[R any](ns string, rows []R, namespaceOf func(*R) string) []R {
	kept := make([]R, 0, len(rows))

	for i := range rows {
		if namespaceOf(&rows[i]) == ns {
			kept = append(kept, rows[i])
		}
	}

	return kept
}

// LastAccess implements access.ReviewStore: the latest last-use time of
// the access tokens of each given principal. A principal with no used
// token is not in the map.
func (s *Store) LastAccess(ctx context.Context, principalIDs []string) (map[string]time.Time, error) {
	out := make(map[string]time.Time, len(principalIDs))
	if len(principalIDs) == 0 {
		return out, nil
	}

	ids, err := jsonList(principalIDs)
	if err != nil {
		return nil, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.queries.LastAccessByPrincipals(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("read last access: %w", err)
	}

	for i := range rows {
		out[rows[i].PrincipalID] = codec.FromMillis(rows[i].LastUsedAtMs)
	}

	return out, nil
}
