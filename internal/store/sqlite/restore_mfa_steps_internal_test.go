package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
)

// stagedRestoreTx opens a transaction where the staged file is "main" and
// the live database is attached as "live", as in a restore, and creates the
// two tables that the second-factor steps use in both.
func stagedRestoreTx(t *testing.T) (context.Context, *sql.Tx) {
	t.Helper()

	ctx := t.Context()
	conn, err := sql.Open("sqlite3", "file:"+filepath.Join(t.TempDir(), "staged.db")+"?_pragma=foreign_keys(off)")
	if err != nil {
		t.Fatalf("open staged file: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Logf("close: %v", closeErr)
		}
	})

	// One connection: ATTACH holds for that connection only.
	conn.SetMaxOpenConns(1)

	_, execErr := conn.ExecContext(
		ctx,
		`ATTACH DATABASE ? AS live`,
		filepath.Join(t.TempDir(), "live.db"),
	)
	if execErr != nil {
		t.Fatalf("attach live: %v", execErr)
	}

	for _, schema := range []string{"main", "live"} {
		for _, ddl := range []string{
			`CREATE TABLE ` + schema + `.mfa_totp_factors (id TEXT PRIMARY KEY, person_id TEXT NOT NULL,
				failures INTEGER NOT NULL DEFAULT 0, locked_until_ms INTEGER NOT NULL DEFAULT 0,
				disabled INTEGER NOT NULL DEFAULT 0, last_step INTEGER NOT NULL DEFAULT 0,
				sign_in_failures INTEGER NOT NULL DEFAULT 0, sign_in_locked_until_ms INTEGER NOT NULL DEFAULT 0)`,
			`CREATE TABLE ` + schema + `.principals (id TEXT PRIMARY KEY, kind TEXT NOT NULL)`,
			`CREATE TABLE ` + schema + `.mfa_recovery_codes (person_id TEXT NOT NULL, digest BLOB NOT NULL)`,
		} {
			_, execErr := conn.ExecContext(ctx, ddl)
			if execErr != nil {
				t.Fatalf("create table in %s: %v", schema, execErr)
			}
		}
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	t.Cleanup(func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			t.Logf("rollback: %v", rbErr)
		}
	})

	return ctx, tx
}

// TestCarryTOTPLocksKeepsTheHigherLiveCounts gives the live factor of a
// person higher failure counts than the restored factor of the same person
// (and a different factor ID), and checks that the carry gives the live
// counts to the restored factor. The test fails when the carry is removed.
func TestCarryTOTPLocksKeepsTheHigherLiveCounts(t *testing.T) {
	t.Parallel()

	ctx, tx := stagedRestoreTx(t)

	for _, q := range []string{
		`INSERT INTO main.mfa_totp_factors (id, person_id, failures, sign_in_failures) VALUES ('tot-old', 'prn-a', 1, 1)`,
		`INSERT INTO live.mfa_totp_factors (id, person_id, failures, sign_in_failures) VALUES ('tot-new', 'prn-a', 3, 4)`,
		// A live person with no restored factor must not add a row.
		`INSERT INTO live.mfa_totp_factors (id, person_id, failures) VALUES ('tot-x', 'prn-b', 2)`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	n, err := carryTOTPLocks(ctx, tx)
	if err != nil || n != 1 {
		t.Fatalf("carry = %d, %v; want 1, nil", n, err)
	}

	var failures, signIn, rows int64
	err = tx.QueryRowContext(ctx,
		`SELECT failures, sign_in_failures FROM main.mfa_totp_factors WHERE id = 'tot-old'`,
	).Scan(&failures, &signIn)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if failures != 3 || signIn != 4 {
		t.Fatalf("restored factor failures = %d, sign_in_failures = %d; want the live 3 and 4", failures, signIn)
	}

	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM main.mfa_totp_factors`).
		Scan(&rows)
	if err != nil || rows != 1 {
		t.Fatalf("restored factor rows = %d, %v; want 1", rows, err)
	}
}

// TestCarryTOTPLocksNeverLowersACount gives the restored factor higher
// counts than the live factor and checks that the carry keeps the restored
// counts and changes no row.
func TestCarryTOTPLocksNeverLowersACount(t *testing.T) {
	t.Parallel()

	ctx, tx := stagedRestoreTx(t)

	for _, q := range []string{
		`INSERT INTO main.mfa_totp_factors (id, person_id, failures, sign_in_failures) VALUES ('tot-1', 'prn-a', 5, 6)`,
		`INSERT INTO live.mfa_totp_factors (id, person_id, failures, sign_in_failures) VALUES ('tot-1', 'prn-a', 1, 2)`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	n, err := carryTOTPLocks(ctx, tx)
	if err != nil || n != 0 {
		t.Fatalf("carry = %d, %v; want 0, nil", n, err)
	}

	var failures, signIn int64
	err = tx.QueryRowContext(ctx,
		`SELECT failures, sign_in_failures FROM main.mfa_totp_factors`,
	).Scan(&failures, &signIn)
	if err != nil || failures != 5 || signIn != 6 {
		t.Fatalf("restored counts = %d, %d, %v; want 5, 6, nil", failures, signIn, err)
	}
}

// TestClearRecoveryCodesEmptiesAStagedFileThatHoldsCodes puts a recovery code
// into the staged file, as a hostile or damaged file would, and checks that
// the step removes it and counts only the live codes. The test fails when the
// delete is removed.
func TestClearRecoveryCodesEmptiesAStagedFileThatHoldsCodes(t *testing.T) {
	t.Parallel()

	ctx, tx := stagedRestoreTx(t)

	for _, q := range []string{
		`INSERT INTO main.mfa_recovery_codes (person_id, digest) VALUES ('prn-a', x'01')`,
		`INSERT INTO live.mfa_recovery_codes (person_id, digest) VALUES ('prn-a', x'02')`,
		`INSERT INTO live.mfa_recovery_codes (person_id, digest) VALUES ('prn-a', x'03')`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	n, err := clearRecoveryCodes(ctx, tx)
	if err != nil || n != 2 {
		t.Fatalf("clear = %d, %v; want 2 live codes, nil", n, err)
	}

	var left int64
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM main.mfa_recovery_codes`).
		Scan(&left)
	if err != nil || left != 0 {
		t.Fatalf("staged codes after the step = %d, %v; want 0", left, err)
	}
}

// seedForeignFactor puts a person and an agent into the staged file, with a
// TOTP factor for each.
func seedForeignFactor(ctx context.Context, t *testing.T, tx *sql.Tx) {
	t.Helper()

	for _, q := range []string{
		`INSERT INTO main.principals (id, kind) VALUES ('prn-a', 'person'), ('prn-agent', 'agent')`,
		`INSERT INTO main.mfa_totp_factors (id, person_id) VALUES ('tot-a', 'prn-a'), ('tot-agent', 'prn-agent')`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
}

// TestRefuseForeignTOTPFactorsRefusesAnAgent sends a staged file with a TOTP
// factor of an agent straight to the check: it must return ErrCorrupt. The
// test fails when the check is removed.
func TestRefuseForeignTOTPFactorsRefusesAnAgent(t *testing.T) {
	t.Parallel()

	ctx, tx := stagedRestoreTx(t)
	seedForeignFactor(ctx, t, tx)

	err := refuseForeignTOTPFactors(ctx, tx)
	if !errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("err = %v, want backup.ErrCorrupt", err)
	}
}

// TestRefuseForeignTOTPFactorsAllowsPersons checks that a staged file whose
// factors all belong to persons passes.
func TestRefuseForeignTOTPFactorsAllowsPersons(t *testing.T) {
	t.Parallel()

	ctx, tx := stagedRestoreTx(t)

	for _, q := range []string{
		`INSERT INTO main.principals (id, kind) VALUES ('prn-a', 'person')`,
		`INSERT INTO main.mfa_totp_factors (id, person_id) VALUES ('tot-a', 'prn-a')`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	err := refuseForeignTOTPFactors(ctx, tx)
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
}

// TestReplaceAccessFactorsRefusesAnAgentFactor sends the same staged file to
// the step of the swap: the step must fail closed with ErrCorrupt before it
// carries or clears anything. The test fails when the step does not call the
// check.
func TestReplaceAccessFactorsRefusesAnAgentFactor(t *testing.T) {
	t.Parallel()

	ctx, tx := stagedRestoreTx(t)
	seedForeignFactor(ctx, t, tx)

	if _, err := replaceAccessFactors(ctx, tx); !errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("err = %v, want backup.ErrCorrupt", err)
	}
}
