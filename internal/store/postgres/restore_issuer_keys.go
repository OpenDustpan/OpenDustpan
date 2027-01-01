package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/issuercarry"
	"opendustpan.org/opendustpan/internal/store/runnercarry"
	"opendustpan.org/opendustpan/pkg/backup"
)

// savepointIssuerKeys undoes a copy of issuer keys that failed.
const savepointIssuerKeys = "restore_issuer_keys"

// issuerDatabase runs the SQL text of issuercarry in the swap transaction.
type issuerDatabase struct {
	carryDatabase

	// lock locks the tables that the attempt reads.
	lock string
}

// Attempt implements issuercarry.Database.
func (d issuerDatabase) Attempt(ctx context.Context, fn func() error) error {
	if err := d.Run(ctx, "SAVEPOINT "+savepointIssuerKeys); err != nil {
		return fmt.Errorf("start the savepoint of the issuer keys: %w", err)
	}

	// Defense in depth: maintenance mode refuses a rotation. This lock stays so
	// that a writer that skips it cannot end a key between the read and the
	// commit. It does not rely on maintenance mode.
	fnErr := d.Run(ctx, d.lock)
	if fnErr == nil {
		fnErr = fn()
	}

	if fnErr != nil {
		if err := d.Run(ctx, "ROLLBACK TO SAVEPOINT "+savepointIssuerKeys); err != nil {
			return errors.Join(fnErr, fmt.Errorf("undo the write of the issuer keys: %w", err))
		}
	}

	if err := d.Run(ctx, "RELEASE SAVEPOINT "+savepointIssuerKeys); err != nil {
		return errors.Join(fnErr, fmt.Errorf("end the savepoint of the issuer keys: %w", err))
	}

	if unreadable(fnErr) {
		return fmt.Errorf("%w: %w", issuercarry.ErrUnread, fnErr)
	}

	return fnErr
}

// unreadable reports a missing table or column, a table closed to the server
// or damaged content. Other class 42 errors, such as a syntax error, must
// stop the swap instead of ending the signing keys.
func unreadable(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)

	if !ok {
		return false
	}

	switch pgErr.Code {
	case "42P01", "42703", "42501":
		return true
	default:
		return strings.HasPrefix(pgErr.Code, "XX")
	}
}

// carryIssuerKeys puts the signing keys of the OIDC issuer of the schema
// names.previous in the place of the keys of the restored schema names.live,
// and appends the audit entries of the namespaces that it changed in srv, the
// locked server audit transaction of tx. It reads names.previous, so it runs
// before the drop of that schema.
func carryIssuerKeys(
	ctx context.Context, tx pgx.Tx, srv serverAuditTx, names swapNames,
) (backup.IssuerKeyChanges, error) {
	previous := pgIdent(names.previous)

	nowMs, err := storeNow(ctx, srv.q)
	if err != nil {
		return backup.IssuerKeyChanges{}, err
	}

	schemas := runnercarry.Schemas{
		Restored: pgIdent(names.live), Before: previous, Control: pgIdent(names.live + controlSuffix),
	}
	database := issuerDatabase{
		tx: tx,
		lock: "LOCK TABLE " + previous + ".issuer_keys, " + previous + ".issuer_settings, " + previous +
			".secret_keys IN SHARE MODE",
	}

	plan, err := issuercarry.Apply(ctx, database, schemas, nowMs)
	if err != nil {
		return backup.IssuerKeyChanges{}, fmt.Errorf("keep the issuer keys from before the restore: %w", err)
	}

	for _, change := range plan.Changes {
		if _, err := appendServerEntry(ctx, srv, change.Entry(names.restore, codec.FromMillis(nowMs))); err != nil {
			return backup.IssuerKeyChanges{}, fmt.Errorf("append issuer key entry: %w", err)
		}
	}

	return plan.Counts, nil
}
