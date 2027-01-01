package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	sqlite3 "github.com/ncruces/go-sqlite3"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/issuercarry"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/backup"
)

// savepointIssuerKeys undoes a copy of issuer keys that failed.
const savepointIssuerKeys = "restore_issuer_keys"

// issuerDatabase runs the SQL text of issuercarry in the transaction of the
// staged file.
type issuerDatabase struct{ carryDatabase }

// Attempt implements issuercarry.Database.
func (d issuerDatabase) Attempt(ctx context.Context, fn func() error) error {
	if err := d.Run(ctx, "SAVEPOINT "+savepointIssuerKeys); err != nil {
		return fmt.Errorf("start the savepoint of the issuer keys: %w", err)
	}

	fnErr := fn()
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

// unreadable reports whether err says that a table is missing or that its
// content is damaged. SQLite gives its general error for a missing table.
func unreadable(err error) bool {
	code, ok := errors.AsType[sqlite3.ErrorCode](err)

	return ok && slices.Contains([]sqlite3.ErrorCode{sqlite3.ERROR, sqlite3.CORRUPT, sqlite3.NOTADB}, code)
}

// carryIssuerKeys puts the signing keys of the OIDC issuer of the live
// database, attached as live, in the place of the keys of the staged file, and
// appends the audit entries of the namespaces that it changed, in tx.
func carryIssuerKeys(ctx context.Context, tx *sql.Tx, restore backup.RestoreID) (backup.IssuerKeyChanges, error) {
	q := db.New(tx)

	nowMs, err := storeNow(ctx, q)
	if err != nil {
		return backup.IssuerKeyChanges{}, err
	}

	schemas := swapSchemas()

	plan, err := issuercarry.Apply(ctx, issuerDatabase{carryDatabase{tx: tx}}, schemas, nowMs)
	if err != nil {
		return backup.IssuerKeyChanges{}, fmt.Errorf("keep the issuer keys from before the restore: %w", err)
	}

	for _, change := range plan.Changes {
		if _, err := appendAuditEntry(ctx, q, change.Entry(restore, codec.FromMillis(nowMs))); err != nil {
			return backup.IssuerKeyChanges{}, fmt.Errorf("append issuer key entry: %w", err)
		}
	}

	return plan.Counts, nil
}
