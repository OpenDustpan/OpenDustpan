package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

const housekeepingInstallReason = "housekeeping grants of the install"

func (s *Store) installHousekeepingGrants(ctx context.Context) error {
	now := s.now().UTC().Truncate(time.Millisecond)
	createdAt := now.UnixMilli()

	err := runServerAuditTx(ctx, s.inControlTx, func(tx serverAuditTx) error {
		changed, err := tx.q.MarkHousekeepingInstalled(ctx, pgtype.Int8{Int64: createdAt, Valid: true})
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
			if err := insertGrant(ctx, tx.q, grant); err != nil {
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
			// Defense in depth: appendServerEntry validates server-scope shape
			// and runs in the same locked control transaction as the grant
			// insert and marker update.
			if _, err := appendServerEntry(ctx, tx, entry); err != nil {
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
