// Package notifycarry ends the notifications that waited at the time of a
// backup, in the swap of a restore. Both dialects run its SQL text.
//
// The notifications, their deliveries and the cursor of the dispatcher come
// from the backup. The server sent the ones that waited after it made the
// backup, so without this step it sends them a second time.
package notifycarry

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/notify"
)

// cursorName is the name of the cursor of the notification dispatcher. The
// conformance case of a restore runs the real dispatcher, so it fails when the
// two names differ.
const cursorName = "dispatcher"

// Database runs the SQL text of this package in the transaction of the swap.
// The placeholder of each text is "?".
type Database interface {
	// Run runs a statement.
	Run(ctx context.Context, text string, args ...any) error
	// Read runs a query and calls row for each row, with the scan of the row.
	Read(ctx context.Context, text string, row func(scan func(dest ...any) error) error, args ...any) error
}

// Apply skips each delivery of the schema restored that waits, and moves the
// cursor of each scope to the last notification of the backup. A notification
// that the server appends later has a higher sequence, so it still goes out.
// The adapter quotes the name restored. nowMs is the time of the database.
func Apply(ctx context.Context, db Database, restored string, nowMs int64) (backup.EndedNotifications, error) {
	var out backup.EndedNotifications

	count := "SELECT (SELECT COUNT(*) FROM " + restored + ".notification_deliveries WHERE state = ?)," +
		" (SELECT COUNT(*) FROM " + restored + ".notifications n WHERE n.sequence > COALESCE((SELECT c.sequence" +
		" FROM " + restored + ".notification_cursors c WHERE c.name = ? AND c.scope = n.scope), 0))"

	err := db.Read(ctx, count, func(scan func(dest ...any) error) error {
		return scan(&out.WaitingDeliveries, &out.UnroutedNotifications)
	}, string(notify.DeliveryPending), cursorName)
	if err != nil {
		return backup.EndedNotifications{}, fmt.Errorf("count the restored notifications that wait: %w", err)
	}

	skip := "UPDATE " + restored + ".notification_deliveries SET state = ?, delivered_at_ms = ?, owner = ''," +
		" lease_until_ms = 0, version = version + 1 WHERE state = ?"
	if err := db.Run(ctx, skip, string(notify.DeliverySkipped), nowMs, string(notify.DeliveryPending)); err != nil {
		return backup.EndedNotifications{}, fmt.Errorf("skip the restored deliveries that wait: %w", err)
	}

	move := "INSERT INTO " + restored + ".notification_cursors (name, scope, sequence)" +
		" SELECT CAST(? AS TEXT), s.scope, s.last_sequence FROM " + restored + ".notification_sequences s WHERE TRUE" +
		" ON CONFLICT (name, scope) DO UPDATE SET sequence = excluded.sequence"
	if err := db.Run(ctx, move, cursorName); err != nil {
		return backup.EndedNotifications{}, fmt.Errorf("move the restored notification cursors: %w", err)
	}

	return out, nil
}
