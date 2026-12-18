package sqlite

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/localuser"
)

// signInPathReader is localuser.SignInPathReader over the queries of one
// transaction, so the rule of a sign-in path reads the rows that the write
// of the transaction commits with.
type signInPathReader struct {
	q *db.Queries
}

var _ localuser.SignInPathReader = signInPathReader{q: nil}

// PasswordSignInStored implements localuser.SignInPathReader.
func (r signInPathReader) PasswordSignInStored(ctx context.Context) (string, bool, error) {
	rows, err := r.q.ListSettings(ctx, serverScopeID)
	if err != nil {
		return "", false, fmt.Errorf("select installation settings: %w", err)
	}

	for i := range rows {
		if rows[i].Key == localuser.SettingEnabled {
			return rows[i].Value, true, nil
		}
	}

	return "", false, nil
}

// CountEnabledSignInProviders implements localuser.SignInPathReader.
func (r signInPathReader) CountEnabledSignInProviders(ctx context.Context) (int64, error) {
	rows, err := r.q.ListSignInProviders(ctx)
	if err != nil {
		return 0, fmt.Errorf("select sign-in providers: %w", err)
	}

	var n int64

	for i := range rows {
		if rows[i].Enabled != 0 {
			n++
		}
	}

	return n, nil
}

// PasswordSignInStored implements localuser.SignInPathReader, so the guard of
// the password sign-in reads the providers in the transaction of a change of
// the settings.
func (t settingTx) PasswordSignInStored(ctx context.Context) (string, bool, error) {
	return signInPathReader{q: t.q}.PasswordSignInStored(ctx)
}

// CountEnabledSignInProviders implements localuser.SignInPathReader.
func (t settingTx) CountEnabledSignInProviders(ctx context.Context) (int64, error) {
	return signInPathReader{q: t.q}.CountEnabledSignInProviders(ctx)
}

// checkRestoredSignInPath applies the rule of a sign-in path of d to the rows
// that the swap of a restore makes live, in the swap transaction. A backup
// that brings back the password sign-in at "false" with no identity provider
// is refused as corrupt: a restored backup is untrusted, and the swap then
// changes nothing.
//
// Defense in depth: each change of the settings and of the providers applies
// the same rule in its transaction, and the start applies it to a static
// value. This check stays so that a backup, which no change of this
// installation wrote, cannot bring back that state. It does not rely on
// those checks.
func checkRestoredSignInPath(ctx context.Context, q *db.Queries, d backup.SwapDecision) error {
	err := d.SignInPath.Check(ctx, signInPathReader{q: q})

	switch {
	case err == nil:
		return nil
	case errors.Is(err, localuser.ErrNoSignInPath):
		return fmt.Errorf("check the sign-in path of the restored data: %w: %w", err, backup.ErrCorrupt)
	default:
		return fmt.Errorf("check the sign-in path of the restored data: %w", err)
	}
}
