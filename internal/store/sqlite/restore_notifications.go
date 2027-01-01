package sqlite

import (
	"context"
	"database/sql"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/notifycarry"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/backup"
)

// endWaitingNotifications ends the notifications that waited at the time of the
// backup, in the staged file, in tx. Only the fence of the namespaces, the
// end of the update leases, the bookkeeping row and the reset of the runtime
// rows run before it, and none of them appends a notification. So a notification
// that a later step appends still goes out.
func endWaitingNotifications(ctx context.Context, tx *sql.Tx) (backup.EndedNotifications, error) {
	nowMs, err := storeNow(ctx, db.New(tx))
	if err != nil {
		return backup.EndedNotifications{}, err
	}

	ended, err := notifycarry.Apply(ctx, carryDatabase{tx: tx}, "main", nowMs)
	if err != nil {
		return backup.EndedNotifications{}, fmt.Errorf("end the notifications of the backup: %w", err)
	}

	return ended, nil
}
