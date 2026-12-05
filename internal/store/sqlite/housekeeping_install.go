package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

const housekeepingInstallReason = "housekeeping grants of the install"

func (s *Store) installHousekeepingGrants(ctx context.Context) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	now := s.now().UTC().Truncate(time.Millisecond)
	createdAt := now.UnixMilli()

	err := s.inControlTx(ctx, func(q *db.Queries) error {
		changed, err := q.MarkHousekeepingInstalled(ctx, sql.NullInt64{Int64: createdAt, Valid: true})
		if err != nil {
			return fmt.Errorf("mark housekeeping install: %w", err)
		}
		if changed == 0 {
			return nil
		}

		for _, p := range principal.HousekeepingPurposes() {
			if !p.ActsOnInstallation() {
				continue
			}
			grant := access.Grant{
				ID:        ident.NewID(access.GrantIDPrefix),
				Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: p.ID()},
				Role:      p.InstallationRole(),
				Object:    identity.ServerObject(),
				CreatedBy: "@server",
				CreatedAt: now,
			}
			// Defense in depth: insertGrant validates the grant shape and role
			// before writing. This does not rely on the baseline or callers.
			if err := insertGrant(ctx, q, grant); err != nil {
				return fmt.Errorf("insert housekeeping grant: %w", err)
			}

			entry := audit.Entry{
				At:        now,
				Namespace: audit.ServerScope,
				Subject:   "@server",
				Action:    string(identity.ActionServerManageAccess),
				Kind:      audit.KindChange,
				Outcome:   audit.OutcomeSuccess,
				Object:    access.GrantRef(grant),
				Reason:    housekeepingInstallReason,
			}
			// Defense in depth: appendAuditEntry validates and refuses
			// non-server scope misuse in the wrong path; the audit entry is
			// written in the same control transaction as the grant insert.
			if _, err := appendAuditEntry(ctx, q, entry); err != nil {
				return fmt.Errorf("append audit entry: %w", err)
			}
		}

		return nil
	})
	if err != nil {
		// Defense in depth: the transaction rolls back on any error; this
		// wrapper names the install step and keeps the domain sentinel so
		// callers do not depend on driver or audit errors. It does not rely on
		// the caller to interpret partial state.
		return fmt.Errorf("%w: %v", access.ErrHousekeepingInstall, err)
	}

	return nil
}


