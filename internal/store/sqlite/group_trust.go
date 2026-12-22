package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/groupclaims"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// GroupTrusts implements principal.GroupTrustStore.
func (s *Store) GroupTrusts(ctx context.Context, ids []string) (map[string]principal.GroupTrust, error) {
	if len(ids) > principal.MaxLimit {
		return nil, fmt.Errorf("%w: %d groups, at most %d", principal.ErrInvalid, len(ids), principal.MaxLimit)
	}

	out := make(map[string]principal.GroupTrust, len(ids))
	if len(ids) == 0 {
		return out, nil
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.queries.ListGroupTrusts(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("select the trust of groups: %w", err)
	}

	for _, row := range rows {
		trust, err := groupTrustOf(row.TrustedBy, row.TrustedAtMs)
		if err != nil {
			return nil, fmt.Errorf("trust of group %s: %w", row.ID, err)
		}

		out[row.ID] = trust
	}

	return out, nil
}

// SetGroupTrust implements principal.GroupTrustStore.
func (s *Store) SetGroupTrust(
	ctx context.Context, groupID string, t principal.GroupTrust, e audit.Entry, check principal.MemberCheck,
) error {
	// Defense in depth: the service always gives a check. This guard stays so
	// that a new caller cannot write a trust that no check approved.
	if check == nil {
		return fmt.Errorf("%w: a trust change needs a check", principal.ErrInvalid)
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	entry := e

	return s.inAuditedTxOf(ctx, &entry, func(q *db.Queries) error {
		if err := localGroup(ctx, q, groupID); err != nil {
			return err
		}

		if err := check(ctx, grantReads{q: q}); err != nil {
			return err
		}

		row, err := q.GetGroupClaimState(ctx, groupID)
		if err != nil {
			return fmt.Errorf("select the trust of the group: %w", err)
		}

		before, err := groupTrustOf(row.TrustedBy, row.TrustedAtMs)
		if err != nil {
			return err
		}

		n, err := q.SetGroupTrust(ctx, db.SetGroupTrustParams{
			TrustedBy: t.SetBy(), TrustedAtMs: groupTrustMillis(t), UpdatedAtMs: codec.Millis(entry.At), ID: groupID,
		})
		if err != nil {
			return fmt.Errorf("update the trust of the group: %w", err)
		}

		if n == 0 {
			return fmt.Errorf("group: %w", principal.ErrNotFound)
		}

		entry.Changes = append(slices.Clone(e.Changes), principal.GroupTrustChange(before, t))

		return nil
	})
}

// groupTrustMillis returns the stored time of t, NULL for a group that is not
// trusted.
func groupTrustMillis(t principal.GroupTrust) sql.NullInt64 {
	if !t.Trusted() {
		return sql.NullInt64{Int64: 0, Valid: false}
	}

	return nullMillis(codec.Millis(t.SetAt()))
}

// groupTrustOf returns the trust of a stored row. A row with a setter and no
// time, or a time and no setter, is an error.
func groupTrustOf(by string, at sql.NullInt64) (principal.GroupTrust, error) {
	if by == "" && !at.Valid {
		return principal.GroupTrust{}, nil
	}

	if !at.Valid {
		return principal.GroupTrust{}, fmt.Errorf("%w: the trust has no time", principal.ErrInvalid)
	}

	return principal.NewGroupTrust(by, codec.FromMillis(at.Int64))
}

// Group implements groupclaims.Tx. A trust that is not valid counts as no
// trust, so the protected-group rule applies.
func (t claimTx) Group(ctx context.Context, groupID string) (groupclaims.GroupInfo, bool, error) {
	none := groupclaims.GroupInfo{Source: "", TrustedBy: "", ClosedToIdentityProvider: false}

	row, err := t.q.GetGroupClaimState(ctx, groupID)
	if errors.Is(err, sql.ErrNoRows) {
		return none, false, nil
	}

	if err != nil {
		return none, false, fmt.Errorf("select group: %w", err)
	}

	info := groupclaims.GroupInfo{
		Source: row.Source, TrustedBy: "", ClosedToIdentityProvider: row.ClosedToIdentityProvider,
	}

	// Defense in depth: the schema refuses a trust with no setter or no time.
	// This check does not rely on it: such a row gives no trust.
	if trust, trustErr := groupTrustOf(row.TrustedBy, row.TrustedAtMs); trustErr == nil {
		info.TrustedBy = trust.SetBy()
	}

	return info, true, nil
}
