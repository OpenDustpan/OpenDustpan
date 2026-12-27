package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/groupclaims"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

var _ principal.GroupMappingStore = (*Store)(nil)

// GroupMapper returns the principal.GroupMapper over the explicit group
// mappings of the store.
func (s *Store) GroupMapper() *groupclaims.Mapper {
	return groupclaims.NewMapper(claimRunner{s: s})
}

// GroupClaimApplier returns the principal.GroupClaimApplier over the
// memberships of the store. It reads the mapping with mapper. A nil mapper
// is the one of GroupMapper. protected reports which groups are protected; a
// nil function treats every group as protected. cover gives the cover check of
// each add; a nil function refuses each add.
func (s *Store) GroupClaimApplier(
	mapper principal.GroupMapper,
	protected groupclaims.ProtectedGroups,
	cover groupclaims.CoverCheck,
) *groupclaims.Applier {
	if mapper == nil {
		mapper = s.GroupMapper()
	}

	return groupclaims.NewApplier(claimRunner{s: s}, mapper, protected, cover)
}

// PutGroupMapping implements principal.GroupMappingStore.
func (s *Store) PutGroupMapping(ctx context.Context, m principal.GroupMapping, e audit.Entry) error {
	if err := m.Validate(); err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		if err := localGroup(ctx, q, m.GroupID); err != nil {
			return err
		}

		n, err := q.PutGroupMapping(ctx, db.PutGroupMappingParams{
			Source:      string(m.Source),
			SourceID:    m.SourceID,
			ClaimValue:  m.ClaimValue,
			GroupID:     m.GroupID,
			CreatedBy:   m.CreatedBy,
			CreatedAtMs: codec.Millis(m.CreatedAt),
		})
		if err != nil {
			return fmt.Errorf("insert group mapping: %w", err)
		}

		if n == 0 {
			return principal.ErrAlreadyExists
		}

		return nil
	})
}

// DeleteGroupMapping implements principal.GroupMappingStore.
func (s *Store) DeleteGroupMapping(ctx context.Context, key principal.GroupMappingKey, e audit.Entry) error {
	if err := key.Validate(); err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		n, err := q.DeleteGroupMapping(ctx, db.DeleteGroupMappingParams{
			Source: string(key.Source), SourceID: key.SourceID, ClaimValue: key.ClaimValue, GroupID: key.GroupID,
		})
		if err != nil {
			return fmt.Errorf("delete group mapping: %w", err)
		}

		if n == 0 {
			return fmt.Errorf("group mapping: %w", principal.ErrNotFound)
		}

		return nil
	})
}

// ListGroupMappings implements principal.GroupMappingStore.
func (s *Store) ListGroupMappings(
	ctx context.Context, source principal.MembershipSource, sourceID string,
) ([]principal.GroupMapping, error) {
	if err := principal.ValidateGroupSource(source, sourceID); err != nil {
		return nil, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.queries.ListGroupMappings(
		ctx,
		db.ListGroupMappingsParams{Source: string(source), SourceID: sourceID},
	)
	if err != nil {
		return nil, fmt.Errorf("select group mappings: %w", err)
	}

	out := make([]principal.GroupMapping, 0, len(rows))
	for _, r := range rows {
		out = append(out, principal.GroupMapping{
			CreatedAt:  codec.FromMillis(r.CreatedAtMs),
			Source:     principal.MembershipSource(r.Source),
			SourceID:   r.SourceID,
			ClaimValue: r.ClaimValue,
			GroupID:    r.GroupID,
			CreatedBy:  r.CreatedBy,
		})
	}

	return out, nil
}

// claimRunner is the groupclaims.Runner and the groupclaims.MappingReads of
// the store. Its reads run outside a transaction.
type claimRunner struct {
	s *Store
}

var (
	_ groupclaims.Runner       = claimRunner{s: nil}
	_ groupclaims.MappingReads = claimRunner{s: nil}
)

// Principal implements groupclaims.Reads.
func (r claimRunner) Principal(ctx context.Context, id string) (groupclaims.Target, error) {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()

	return claimReads{q: r.s.queries}.Principal(ctx, id)
}

// IsTempAdmin implements groupclaims.Reads.
func (r claimRunner) IsTempAdmin(ctx context.Context, id string) (bool, error) {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()

	return claimReads{q: r.s.queries}.IsTempAdmin(ctx, id)
}

// Mappings implements groupclaims.MappingReads.
func (r claimRunner) Mappings(
	ctx context.Context, source principal.MembershipSource, sourceID string,
) (int, []groupclaims.Pair, error) {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()

	all, err := r.s.queries.ListGroupMappings(ctx, db.ListGroupMappingsParams{
		Source: string(source), SourceID: sourceID,
	})
	if err != nil {
		return 0, nil, fmt.Errorf("select group mappings: %w", err)
	}

	rows, err := r.s.queries.ListLiveGroupMappings(ctx, db.ListLiveGroupMappingsParams{
		Source: string(source), SourceID: sourceID,
	})
	if err != nil {
		return 0, nil, fmt.Errorf("select live group mappings: %w", err)
	}

	live := make([]groupclaims.Pair, 0, len(rows))
	for _, row := range rows {
		live = append(live, groupclaims.Pair{Value: row.ClaimValue, GroupID: row.GroupID})
	}

	return len(all), live, nil
}

// InTx implements groupclaims.Runner.
func (r claimRunner) InTx(ctx context.Context, e audit.Entry, fn func(groupclaims.Tx) error) error {
	if err := validServerEntry(e); err != nil {
		return err
	}

	r.s.mu.RLock()
	defer r.s.mu.RUnlock()

	return r.s.inTx(ctx, func(q *db.Queries) error {
		return fn(claimTx{q: q, facts: r.s.signInFacts})
	})
}

// claimReads reads with one set of queries: the store, or one transaction.
type claimReads struct {
	q *db.Queries
}

// Principal implements groupclaims.Reads.
func (r claimReads) Principal(ctx context.Context, id string) (groupclaims.Target, error) {
	row, err := r.q.GetPrincipal(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return groupclaims.Target{}, principal.ErrNotFound
	}

	if err != nil {
		return groupclaims.Target{}, fmt.Errorf("select principal: %w", err)
	}

	return groupclaims.Target{
		Subject: row.Subject, Kind: principal.Kind(row.Kind), Namespace: row.Namespace, BreakGlass: row.BreakGlass,
		Disabled: row.DisabledAtMs.Valid,
	}, nil
}

// IsTempAdmin implements groupclaims.Reads.
func (r claimReads) IsTempAdmin(ctx context.Context, id string) (bool, error) {
	_, err := r.q.GetTempAdmin(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("select temporary administrator: %w", err)
	}

	return true, nil
}

// claimTx is the groupclaims.Tx of one transaction.
type claimTx struct {
	claimReads

	// facts are the sign-in facts of the store (see SetSignInFacts).
	facts signinpath.Facts
}

// FullSync implements groupclaims.Tx. No stored value means off. A change of the
// setting and this transaction take the same lock first, so the value is the
// last committed one.
func (t claimTx) FullSync(ctx context.Context) (bool, error) {
	value, err := t.q.GetSettingValue(ctx, db.GetSettingValueParams{
		ScopeID: serverScopeID, Key: principal.SettingFullSync,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("select the full sync setting: %w", err)
	}

	return principal.FullSyncOn(value), nil
}

// Memberships implements groupclaims.Tx.
func (t claimTx) Memberships(ctx context.Context, principalID string) ([]groupclaims.Membership, error) {
	rows, err := t.q.ListCurrentMembershipsOfPrincipal(ctx, principalID)
	if err != nil {
		return nil, fmt.Errorf("select memberships: %w", err)
	}

	out := make([]groupclaims.Membership, 0, len(rows))
	for _, row := range rows {
		out = append(out, groupclaims.Membership{
			GroupID: row.GroupID, Source: principal.MembershipSource(row.Source), SourceID: row.SourceID,
			State: principal.MembershipState(row.State), Pinned: row.Pinned,
		})
	}

	return out, nil
}

// AddMember implements groupclaims.Tx.
func (t claimTx) AddMember(ctx context.Context, m principal.Membership) (bool, error) {
	if err := m.Validate(); err != nil {
		return false, err
	}

	row, err := t.q.GetPrincipal(ctx, m.PrincipalID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("principal: %w", principal.ErrNotFound)
	}

	if err != nil {
		return false, fmt.Errorf("select principal: %w", err)
	}

	// Defense in depth: the run of the claims accepts only a person as its
	// target, and the principal service refuses a housekeeping principal on
	// each other member add. This check stays in the transaction of the
	// write so that a new caller of this path cannot give a housekeeping
	// principal the grants of a group.
	if refuseErr := principal.RefuseHousekeepingMember(row.ID, row.Subject); refuseErr != nil {
		return false, refuseErr
	}

	n, err := t.q.AddGroupMember(ctx, db.AddGroupMemberParams{
		GroupID:       m.GroupID,
		PrincipalID:   m.PrincipalID,
		AddedAtMs:     codec.Millis(m.AddedAt),
		Source:        string(m.Source),
		SourceID:      m.SourceID,
		State:         string(m.State),
		SuspendedAtMs: codec.OptionalMillis(m.SuspendedAt),
		Pinned:        m.Pinned,
	})
	if err != nil {
		return false, fmt.Errorf("insert group member: %w", err)
	}

	return n > 0, nil
}

// SuspendMember implements groupclaims.Tx.
//
// It uses the guard of RemoveMember: a suspended member loses the rights of
// the group at once, as an ended member does. When the suspension would leave
// the installation with no site administrator, it undoes the suspension in the
// same transaction and returns access.ErrLastSiteAdministrator, so the caller
// can keep the membership and carry on.
func (t claimTx) SuspendMember(ctx context.Context, groupID, principalID string, at time.Time) (bool, error) {
	suspendedAt := codec.Millis(at)

	var suspended bool

	err := guardSiteAdministrator(ctx, t.facts, func(q *db.Queries) error {
		n, suspendErr := q.SuspendGroupMember(ctx, db.SuspendGroupMemberParams{
			SuspendedAtMs: suspendedAt, GroupID: groupID, PrincipalID: principalID,
		})
		if suspendErr != nil {
			return fmt.Errorf("suspend group member: %w", suspendErr)
		}

		suspended = n > 0

		return nil
	})(t.q)

	if errors.Is(err, access.ErrLastSiteAdministrator) {
		_, undoErr := t.q.UnsuspendGroupMember(ctx, db.UnsuspendGroupMemberParams{
			GroupID: groupID, PrincipalID: principalID, SuspendedAtMs: suspendedAt,
		})
		if undoErr != nil {
			return false, fmt.Errorf("undo the suspension of a group member: %w", undoErr)
		}

		return false, err
	}

	if err != nil {
		return false, err
	}

	return suspended, nil
}

// EndMember implements groupclaims.Tx.
//
// It uses the guard of RemoveMember. When the removal would leave the
// installation with no site administrator, it undoes the removal in the same
// transaction and returns access.ErrLastSiteAdministrator, so the caller can
// keep the membership and carry on.
func (t claimTx) EndMember(ctx context.Context, groupID, principalID string, at time.Time) (bool, error) {
	removedAt := nullMillis(codec.Millis(at))

	var ended bool

	err := guardSiteAdministrator(ctx, t.facts, func(q *db.Queries) error {
		n, removeErr := q.RemoveGroupMember(ctx, db.RemoveGroupMemberParams{
			RemovedAtMs: removedAt, GroupID: groupID, PrincipalID: principalID,
		})
		if removeErr != nil {
			return fmt.Errorf("end group member: %w", removeErr)
		}

		ended = n > 0

		return nil
	})(t.q)

	if errors.Is(err, access.ErrLastSiteAdministrator) {
		_, undoErr := t.q.RestoreGroupMember(ctx, db.RestoreGroupMemberParams{
			GroupID: groupID, PrincipalID: principalID, RemovedAtMs: removedAt,
		})
		if undoErr != nil {
			return false, fmt.Errorf("undo the end of a group member: %w", undoErr)
		}

		return false, err
	}

	if err != nil {
		return false, err
	}

	return ended, nil
}

// Append implements groupclaims.Tx.
func (t claimTx) Append(ctx context.Context, e audit.Entry) error {
	return appendMemberAudit(ctx, t.q, e)
}

// RunMemberCheck implements groupclaims.Tx: it runs check with the reads of
// the transaction that a member add through the principal service gives to
// its check.
func (t claimTx) RunMemberCheck(ctx context.Context, check principal.MemberCheck) error {
	return check(ctx, grantReads{q: t.q})
}
