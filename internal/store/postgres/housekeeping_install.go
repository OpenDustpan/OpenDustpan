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

	err := runServerAuditTx(ctx, s.inControlTx, func(tx serverAuditTx) error {
		changed, err := tx.q.MarkHousekeepingInstalled(ctx, pgtype.Int8{Int64: now.UnixMilli(), Valid: true})
		if err != nil {
			return fmt.Errorf("mark housekeeping install: %w", err)
		}
		if changed == 0 {
			return nil
		}

		return writeHousekeepingGrants(ctx, tx, now)
	})
	if err != nil {
		// Defense in depth: the transaction rolls back on any error; this
		// wrapper names the install step and keeps the domain sentinel so
		// callers do not depend on driver or audit errors. It does not rely on
		// the caller to interpret partial state.
		return fmt.Errorf("%w: %w", access.ErrHousekeepingInstall, err)
	}

	return nil
}

// writeHousekeepingGrants writes one grant on @server, with one audit entry
// in the chain of @server, for each housekeeping purpose that acts on the
// installation. It runs in the control transaction that set the marker.
func writeHousekeepingGrants(ctx context.Context, tx serverAuditTx, now time.Time) error {
	for _, p := range principal.HousekeepingPurposes() {
		if !p.ActsOnInstallation() {
			continue
		}

		grant := access.Grant{
			ExpiresAt: nil,
			ID:        ident.NewID(access.GrantIDPrefix),
			Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: p.ID()},
			Role:      p.InstallationRole(),
			Object:    identity.ServerObject(),
			CreatedBy: "@server",
			CreatedAt: now,
			Condition: nil,
		}
		// Defense in depth: insertGrant validates the grant shape and role
		// before writing. This does not rely on the baseline or callers.
		if err := insertGrant(ctx, tx.q, grant); err != nil {
			return fmt.Errorf("insert housekeeping grant: %w", err)
		}

		// Defense in depth: appendServerEntry validates server-scope shape
		// and runs in the same locked control transaction as the grant
		// insert and marker update.
		if _, err := appendServerEntry(ctx, tx, housekeepingGrantEntry(grant, now)); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}
	}

	return nil
}

// housekeepingGrantEntry returns the audit entry of the grant g that the
// install writes at now.
func housekeepingGrantEntry(g access.Grant, now time.Time) audit.Entry {
	return audit.Entry{
		At:            now,
		Namespace:     audit.ServerScope,
		Subject:       "@server",
		IDPSubject:    "",
		TokenID:       "",
		Action:        string(identity.ActionServerManageAccess),
		Object:        access.GrantRef(g),
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelStartup,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        housekeepingInstallReason,
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}
