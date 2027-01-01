package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/notifycarry"
	"opendustpan.org/opendustpan/pkg/backup"
)

// endWaitingNotifications ends the notifications that waited at the time of the
// backup, in the restored rows, in tx. The copy of the settings and of the
// kept access tables, the renames of the schemas and the audit chain state run
// before it, and none of them appends a notification. So a notification that a
// later step appends still goes out.
func endWaitingNotifications(
	ctx context.Context, tx pgx.Tx, srv serverAuditTx, live string,
) (backup.EndedNotifications, error) {
	nowMs, err := storeNow(ctx, srv.q)
	if err != nil {
		return backup.EndedNotifications{}, err
	}

	ended, err := notifycarry.Apply(ctx, carryDatabase{tx: tx}, pgIdent(live), nowMs)
	if err != nil {
		return backup.EndedNotifications{}, fmt.Errorf("end the notifications of the backup: %w", err)
	}

	return ended, nil
}
