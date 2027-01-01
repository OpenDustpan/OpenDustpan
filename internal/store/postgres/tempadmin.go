package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

var (
	_ tempadmin.Store                   = (*Store)(nil)
	_ tempadmin.LastAdministratorReader = (*Store)(nil)
)

// CreateTempAdmin implements tempadmin.Store.
func (s *Store) CreateTempAdmin(ctx context.Context, r tempadmin.TempAdmin, e audit.Entry) error {
	if err := r.Validate(); err != nil {
		return err
	}

	return s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		if _, err := q.GetPrincipalNamespace(ctx, r.PrincipalID); errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("principal %q: %w", r.PrincipalID, principal.ErrNotFound)
		} else if err != nil {
			return fmt.Errorf("read principal %q: %w", r.PrincipalID, err)
		}

		return insertTempAdmin(ctx, q, r)
	})
}

// GetTempAdmin implements tempadmin.Store.
func (s *Store) GetTempAdmin(ctx context.Context, principalID string) (tempadmin.TempAdmin, error) {
	row, err := s.queries.GetTempAdmin(ctx, principalID)
	if errors.Is(err, pgx.ErrNoRows) {
		return tempadmin.TempAdmin{}, tempadmin.ErrNotFound
	}

	if err != nil {
		return tempadmin.TempAdmin{}, fmt.Errorf("select temporary administrator: %w", err)
	}

	return tempAdminOf(row), nil
}

// GetTempAdminBySubject implements tempadmin.Store.
func (s *Store) GetTempAdminBySubject(ctx context.Context, subject string) (tempadmin.TempAdmin, error) {
	rows, err := s.queries.GetTempAdminBySubject(ctx, subject)

	switch {
	case err != nil:
		return tempadmin.TempAdmin{}, fmt.Errorf("select temporary administrator: %w", err)
	case len(rows) == 0:
		return tempadmin.TempAdmin{}, tempadmin.ErrNotFound
	case len(rows) > 1:
		// Defense in depth: the unique index on the subject refuses a second
		// principal. This read does not rely on it.
		return tempadmin.TempAdmin{}, fmt.Errorf("select temporary administrator: %w", principal.ErrAmbiguousSubject)
	}

	return tempAdminOf(rows[0]), nil
}

// ListLastSiteAdministratorExpiries implements tempadmin.LastAdministratorReader.
func (s *Store) ListLastSiteAdministratorExpiries(
	ctx context.Context, now, until time.Time,
) ([]tempadmin.TempAdmin, error) {
	facts := s.facts()

	var rows []db.TempAdmin

	// The providers, the setting and the records come from one snapshot.
	err := s.inSnapshotTx(ctx, func(q *db.Queries) error {
		able, err := signInAdministrators(ctx, facts, q)
		if err != nil {
			return err
		}

		rows, err = q.ListLastSiteAdministratorExpiries(ctx, db.ListLastSiteAdministratorExpiriesParams{
			NowMs: codec.Millis(now), UntilMs: codec.Millis(until), CanSignIn: able, Role: access.RoleSiteAdministrator,
		})
		if err != nil {
			return fmt.Errorf("select the records: %w", err)
		}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list the last site administrators that expire: %w", err)
	}

	out := make([]tempadmin.TempAdmin, 0, len(rows))

	for _, row := range rows {
		out = append(
			out,
			tempAdminOf(row),
		)
	}

	return out, nil
}

// ListTempAdmins implements tempadmin.Store.
func (s *Store) ListTempAdmins(ctx context.Context) ([]tempadmin.TempAdmin, error) {
	rows, err := s.queries.ListTempAdmins(ctx)
	if err != nil {
		return nil, fmt.Errorf("list temporary administrators: %w", err)
	}

	out := make([]tempadmin.TempAdmin, 0, len(rows))

	for _, row := range rows {
		out = append(
			out,
			tempAdminOf(row),
		)
	}

	return out, nil
}

// ListTempAdminsAwaitingReview implements tempadmin.Store.
func (s *Store) ListTempAdminsAwaitingReview(ctx context.Context) ([]tempadmin.TempAdmin, error) {
	rows, err := s.queries.ListTempAdminsAwaitingReview(ctx)
	if err != nil {
		return nil, fmt.Errorf("list temporary administrators awaiting review: %w", err)
	}

	out := make([]tempadmin.TempAdmin, 0, len(rows))

	for _, row := range rows {
		out = append(out, tempAdminOf(row))
	}

	return out, nil
}

// MarkTempAdminReviewOpened implements tempadmin.Store. The write checks
// the installation state, as every write does, and appends no audit entry:
// the open of the review wrote its own.
func (s *Store) MarkTempAdminReviewOpened(ctx context.Context, principalID string, at time.Time) error {
	return s.inTx(ctx, func(q *db.Queries) error {
		rec, err := q.GetTempAdmin(ctx, principalID)
		if errors.Is(err, pgx.ErrNoRows) {
			return tempadmin.ErrNotFound
		} else if err != nil {
			return fmt.Errorf("read temporary administrator: %w", err)
		}

		if !rec.EndedAtMs.Valid {
			return fmt.Errorf("%w: the record of %q did not end", tempadmin.ErrInvalid, principalID)
		}

		mark := db.MarkTempAdminReviewOpenedParams{ReviewOpenedAtMs: codec.Millis(at), PrincipalID: principalID}
		if _, err := q.MarkTempAdminReviewOpened(ctx, mark); err != nil {
			return fmt.Errorf("mark review of temporary administrator %q opened: %w", principalID, err)
		}

		return nil
	})
}

// ExpireTempAdmin implements tempadmin.Store: at e.At it marks the record
// ended, disables the principal, ends every grant and every group
// membership of the principal and ends its live tokens, with the entry e in
// the same transaction. The record stays as a tombstone, so a later use is
// still denied. A record that already ended answers tempadmin.ErrExpired
// and writes no second entry.
func (s *Store) ExpireTempAdmin(ctx context.Context, principalID string, e audit.Entry) error {
	rev := revocation{kind: maintenance.RevokedTempAdmin, target: principalID, endReason: ""}

	return s.inRevokingTxOf(ctx, &e, rev, func(tx serverAuditTx) error {
		kept, err := expireTempAdminTx(ctx, tx, principalID, &e)
		if kept {
			e = maintenance.KeptExpiryEntry(e)
		}

		return err
	})
}

// expireTempAdminTx ends one temporary administrator in the transaction of
// tx. Of two concurrent expiries, the update of the record lets one end it,
// and the other answers ErrExpired. It returns kept when the principal is the
// last enabled break-glass person of its scope: the record ends, and the
// account stays enabled with its grants, group memberships and tokens, so the
// scope keeps a way in. The caller then writes a denied entry.
func expireTempAdminTx(ctx context.Context, tx serverAuditTx, principalID string, e *audit.Entry) (bool, error) {
	q := tx.q

	if _, err := q.GetTempAdmin(ctx, principalID); errors.Is(err, pgx.ErrNoRows) {
		return false, tempadmin.ErrNotFound
	} else if err != nil {
		return false, fmt.Errorf("read temporary administrator: %w", err)
	}

	// The locks of the namespaces come before the row of the principal.
	locks, err := lockGrantNamespaces(ctx, tx, access.Subject{Kind: access.SubjectPrincipal, ID: principalID})
	if err != nil {
		return false, err
	}

	at := codec.Millis(e.At)

	if endErr := markTempAdminEnded(ctx, q, principalID, at); endErr != nil {
		return false, endErr
	}

	disable := db.DisablePrincipalForExpiryParams{DisabledAtMs: at, ID: principalID}
	disabled, err := q.DisablePrincipalForExpiry(ctx, disable)
	if err != nil {
		return false, fmt.Errorf("disable principal %q: %w", principalID, err)
	}

	if disabled == 0 {
		// Defense in depth: the update keeps the last enabled break-glass
		// account in its own statement. This read decides what follows an
		// update that changed no row: an account that is still an enabled
		// break-glass account keeps its grants, memberships and tokens, and
		// the caller writes the denied entry. It does not rely on the
		// condition of the update, and the update does not rely on it.
		working, countErr := q.CountEnabledBreakGlassTarget(ctx, principalID)
		if countErr != nil {
			return false, fmt.Errorf("count the break-glass account %q: %w", principalID, countErr)
		}

		if working > 0 {
			return true, nil
		}
	}

	if err := revokeGrantsOf(ctx, q, locks, *e); err != nil {
		return false, err
	}

	if err := endPrincipalMemberships(ctx, q, principalID, at); err != nil {
		return false, fmt.Errorf("end group memberships of %q: %w", principalID, err)
	}

	tokens := db.RevokeTempAdminTokensParams{RevokedAtMs: nullMillis(at), PrincipalID: principalID, ExpiresAtMs: at}
	if _, err := q.RevokeTempAdminTokens(ctx, tokens); err != nil {
		return false, fmt.Errorf("end tokens of %q: %w", principalID, err)
	}

	return false, expiryDisableNotice(ctx, q, principalID, e, disabled)
}

// markTempAdminEnded marks the record of principalID as ended at the time at. It
// returns ErrExpired when the record ended already.
func markTempAdminEnded(ctx context.Context, q *db.Queries, principalID string, at int64) error {
	ended, err := q.EndTempAdmin(ctx, db.EndTempAdminParams{EndedAtMs: nullMillis(at), PrincipalID: principalID})
	if err != nil {
		return fmt.Errorf("end temporary administrator: %w", err)
	}

	if ended == 0 {
		return tempadmin.ErrExpired
	}

	return nil
}

// tempAdminOf converts a row into its domain record.
func tempAdminOf(row db.TempAdmin) tempadmin.TempAdmin {
	return tempadmin.TempAdmin{
		CreatedAt:      codec.FromMillis(row.CreatedAtMs),
		ExpiresAt:      codec.FromMillis(row.ExpiresAtMs),
		PrincipalID:    row.PrincipalID,
		Subject:        row.Subject,
		CreatedBy:      row.CreatedBy,
		Reason:         row.Reason,
		EndedAt:        endedAt(row.EndedAtMs),
		ReviewOpenedAt: endedAt(row.ReviewOpenedAtMs),
	}
}

// endedAt answers the end of a record, or the zero time when the record
// did not end.
func endedAt(ms pgtype.Int8) time.Time {
	if !ms.Valid {
		return time.Time{}
	}

	return codec.FromMillis(ms.Int64)
}

// IsTempAdmin implements principal.TempAdmins: a record of the principal,
// that works or that ended, makes it a temporary administrator.
func (s *Store) IsTempAdmin(ctx context.Context, id string) (bool, error) {
	_, err := s.GetTempAdmin(ctx, id)
	if errors.Is(err, tempadmin.ErrNotFound) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	return true, nil
}
