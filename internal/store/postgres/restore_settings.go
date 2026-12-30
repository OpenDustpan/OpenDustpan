package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/pkg/backup"
)

// keepLiveSettings replaces, in the staged schema, the row of each key of the
// installation settings with the live row, in tx. A key that the live schema
// holds no row for loses its staged row. A key that backup.IsKeptSettingKey
// does not name returns backup.ErrCorrupt before any write. It also keeps the
// rows of backup.AlwaysKeptSettingKeys, which no plan names. Each query uses
// placeholders for the values; the schema names come from the swap plan.
func keepLiveSettings(ctx context.Context, tx pgx.Tx, live, staging string, keys []string) error {
	for _, key := range keys {
		if !backup.IsKeptSettingKey(key) {
			return fmt.Errorf("keep setting row %q: %w", key, backup.ErrCorrupt)
		}
	}

	keys = slices.Concat(backup.AlwaysKeptSettingKeys(), keys)

	stagedTable := pgIdent(staging) + ".settings"
	liveTable := pgIdent(live) + ".settings"

	for _, key := range keys {
		_, err := statementOf(
			"DELETE FROM "+stagedTable+" WHERE scope_id = $1 AND key = $2",
		).exec(ctx, tx, serverScopeID, key)
		if err != nil {
			return fmt.Errorf("clear staged setting row %q: %w", key, backup.ErrExportRead)
		}

		insert := "INSERT INTO " + stagedTable + " (scope_id, key, value, updated_at_ms) " +
			"SELECT scope_id, key, value, updated_at_ms FROM " + liveTable + " WHERE scope_id = $1 AND key = $2"

		if _, err = statementOf(insert).exec(ctx, tx, serverScopeID, key); err != nil {
			return fmt.Errorf("keep setting row %q: %w", key, backup.ErrExportRead)
		}
	}

	return nil
}

// swappedSettingText returns the text of the restore access setting in the
// live schema of tx, or the default when the schema has no row for the key.
func swappedSettingText(ctx context.Context, tx pgx.Tx) (string, error) {
	var value string

	err := statementOf(
		`SELECT value FROM settings WHERE scope_id = $1 AND key = $2`,
	).queryRow(ctx, tx, serverScopeID, backup.SettingRestoreAccessTables).
		Scan(&value)

	switch {
	case err == nil:
		// Defense in depth: the settings resource treats a value that the
		// declaration refuses as no value, and a person or a backup of
		// another version can store any text. This check stays so that the
		// audit entry never holds raw backup text. It does not rely on the
		// service or on the settings resource.
		return backup.EffectiveRestoreAccessSettingText(value), nil
	case errors.Is(err, pgx.ErrNoRows):
		return backup.RestoreAccessSettingDefault, nil
	default:
		return "", fmt.Errorf("read swapped setting row: %w", backup.ErrExportRead)
	}
}

// withSwappedSetting returns d with the value of the restore access setting
// after the swap, read from the live schema in the swap transaction, after the
// swap and before the step record. A swap that keeps the live row records no
// value.
func withSwappedSetting(ctx context.Context, tx pgx.Tx, d backup.SwapDecision) (backup.SwapDecision, error) {
	d.SettingAfter = ""

	if len(d.KeepSettingKeys) > 0 {
		return d, nil
	}

	value, err := swappedSettingText(ctx, tx)
	if err != nil {
		return d, err
	}

	d.SettingAfter = value

	return d, nil
}
