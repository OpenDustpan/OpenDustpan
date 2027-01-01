package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/backup"
)

const (
	stepsLive     = "steps_live"
	stepsPrevious = "steps_previous"
)

// stagedRestoreTx opens a transaction on a fresh database with the schema
// stepsLive (the restored data) and the schema stepsPrevious (the data
// before the swap), and creates the tables that the second-factor steps use
// in both. The transaction rolls back at the end of the test.
func stagedRestoreTx(t *testing.T) (context.Context, pgx.Tx) {
	t.Helper()

	ctx := t.Context()
	s := openMFAGuardStore(t)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	t.Cleanup(func() {
		if rbErr := tx.Rollback(context.WithoutCancel(ctx)); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
			t.Logf("rollback: %v", rbErr)
		}
	})

	for _, schema := range []string{stepsLive, stepsPrevious} {
		for _, ddl := range []string{
			`CREATE SCHEMA ` + schema,
			`CREATE TABLE ` + schema + `.mfa_totp_factors (id text PRIMARY KEY, person_id text NOT NULL,
				failures bigint NOT NULL DEFAULT 0, locked_until_ms bigint NOT NULL DEFAULT 0,
				disabled boolean NOT NULL DEFAULT false, last_step bigint NOT NULL DEFAULT 0,
				sign_in_failures bigint NOT NULL DEFAULT 0, sign_in_locked_until_ms bigint NOT NULL DEFAULT 0)`,
			`CREATE TABLE ` + schema + `.mfa_recovery_codes (person_id text NOT NULL, digest bytea NOT NULL)`,
			`CREATE TABLE ` + schema + `.principals (id text PRIMARY KEY, kind text NOT NULL)`,
		} {
			_, execErr := tx.Exec(ctx, ddl)
			if execErr != nil {
				t.Fatalf("create in %s: %v", schema, execErr)
			}
		}
	}

	return ctx, tx
}

func execAll(ctx context.Context, t *testing.T, tx pgx.Tx, queries ...string) {
	t.Helper()

	for _, q := range queries {
		if _, err := tx.Exec(ctx, q); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
}

// TestCarryTOTPLocksKeepsTheHigherLiveCounts gives the live factor of a
// person higher failure counts than the restored factor of the same person
// (and a different factor ID), and checks that the carry gives the live
// counts to the restored factor. The test fails when the carry is removed.
func TestCarryTOTPLocksKeepsTheHigherLiveCounts(t *testing.T) {
	t.Parallel()

	ctx, tx := stagedRestoreTx(t)

	execAll(
		ctx,
		t,
		tx,
		`INSERT INTO `+stepsLive+`.mfa_totp_factors (id, person_id, failures, sign_in_failures) VALUES ('tot-old', 'prn-a', 1, 1)`,
		`INSERT INTO `+stepsPrevious+`.mfa_totp_factors (id, person_id, failures, sign_in_failures) VALUES ('tot-new', 'prn-a', 3, 4)`,
		// A live person with no restored factor must not add a row.
		`INSERT INTO `+stepsPrevious+`.mfa_totp_factors (id, person_id, failures) VALUES ('tot-x', 'prn-b', 2)`,
	)

	n, err := carryTOTPLocks(ctx, tx, stepsLive, stepsPrevious)
	if err != nil || n != 1 {
		t.Fatalf("carry = %d, %v; want 1, nil", n, err)
	}

	var failures, signIn, rows int64
	err = tx.QueryRow(ctx,
		`SELECT failures, sign_in_failures FROM `+stepsLive+`.mfa_totp_factors WHERE id = 'tot-old'`,
	).Scan(&failures, &signIn)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if failures != 3 || signIn != 4 {
		t.Fatalf("restored factor failures = %d, sign_in_failures = %d; want the live 3 and 4", failures, signIn)
	}

	err = tx.QueryRow(ctx, `SELECT COUNT(*) FROM `+stepsLive+`.mfa_totp_factors`).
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

	execAll(
		ctx,
		t,
		tx,
		`INSERT INTO `+stepsLive+`.mfa_totp_factors (id, person_id, failures, sign_in_failures) VALUES ('tot-1', 'prn-a', 5, 6)`,
		`INSERT INTO `+stepsPrevious+`.mfa_totp_factors (id, person_id, failures, sign_in_failures) VALUES ('tot-1', 'prn-a', 1, 2)`,
	)

	n, err := carryTOTPLocks(ctx, tx, stepsLive, stepsPrevious)
	if err != nil || n != 0 {
		t.Fatalf("carry = %d, %v; want 0, nil", n, err)
	}

	var failures, signIn int64
	err = tx.QueryRow(ctx,
		`SELECT failures, sign_in_failures FROM `+stepsLive+`.mfa_totp_factors`,
	).Scan(&failures, &signIn)
	if err != nil || failures != 5 || signIn != 6 {
		t.Fatalf("restored counts = %d, %d, %v; want 5, 6, nil", failures, signIn, err)
	}
}

// TestClearRecoveryCodesEmptiesAStagedSchemaThatHoldsCodes puts a recovery
// code into the restored schema, as a hostile or damaged file would, and
// checks that the step removes it and counts only the codes before the swap.
// The test fails when the delete is removed.
func TestClearRecoveryCodesEmptiesAStagedSchemaThatHoldsCodes(t *testing.T) {
	t.Parallel()

	ctx, tx := stagedRestoreTx(t)

	execAll(
		ctx,
		t,
		tx,
		`INSERT INTO `+stepsLive+`.mfa_recovery_codes (person_id, digest) VALUES ('prn-a', '\x01')`,
		`INSERT INTO `+stepsPrevious+`.mfa_recovery_codes (person_id, digest) VALUES ('prn-a', '\x02'), ('prn-a', '\x03')`,
	)

	n, err := clearRecoveryCodes(ctx, tx, stepsLive, stepsPrevious)
	if err != nil || n != 2 {
		t.Fatalf("clear = %d, %v; want 2 codes before the swap, nil", n, err)
	}

	var left int64
	err = tx.QueryRow(ctx, `SELECT COUNT(*) FROM `+stepsLive+`.mfa_recovery_codes`).
		Scan(&left)
	if err != nil || left != 0 {
		t.Fatalf("restored codes after the step = %d, %v; want 0", left, err)
	}
}

func seedForeignFactor(ctx context.Context, t *testing.T, tx pgx.Tx) {
	t.Helper()

	execAll(
		ctx,
		t,
		tx,
		`INSERT INTO `+stepsLive+`.principals (id, kind) VALUES ('prn-a', 'person'), ('prn-agent', 'agent')`,
		`INSERT INTO `+stepsLive+`.mfa_totp_factors (id, person_id) VALUES ('tot-a', 'prn-a'), ('tot-agent', 'prn-agent')`,
	)
}

// TestRefuseForeignTOTPFactorsRefusesAnAgent sends a restored schema with a
// TOTP factor of an agent straight to the check: it must return ErrCorrupt.
// The test fails when the check is removed.
func TestRefuseForeignTOTPFactorsRefusesAnAgent(t *testing.T) {
	t.Parallel()

	ctx, tx := stagedRestoreTx(t)
	seedForeignFactor(ctx, t, tx)

	err := refuseForeignTOTPFactors(ctx, tx, stepsLive)
	if !errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("err = %v, want backup.ErrCorrupt", err)
	}
}

// TestRefuseForeignTOTPFactorsAllowsPersons checks that a restored schema
// whose factors all belong to persons passes.
func TestRefuseForeignTOTPFactorsAllowsPersons(t *testing.T) {
	t.Parallel()

	ctx, tx := stagedRestoreTx(t)

	execAll(ctx, t, tx,
		`INSERT INTO `+stepsLive+`.principals (id, kind) VALUES ('prn-a', 'person')`,
		`INSERT INTO `+stepsLive+`.mfa_totp_factors (id, person_id) VALUES ('tot-a', 'prn-a')`,
	)

	err := refuseForeignTOTPFactors(ctx, tx, stepsLive)
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
}

// TestSecondFactorStepRefusesAnAgentFactor sends the same restored schema to
// the step of the swap: the step must fail closed with ErrCorrupt before it
// carries or clears anything. The test fails when the step does not call the
// check.
func TestSecondFactorStepRefusesAnAgentFactor(t *testing.T) {
	t.Parallel()

	ctx, tx := stagedRestoreTx(t)
	seedForeignFactor(ctx, t, tx)

	_, err := secondFactorStep(ctx, tx, serverAuditTx{q: db.New(tx), open: auditlock.Open{}}, stepsLive, stepsPrevious)
	if !errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("err = %v, want backup.ErrCorrupt", err)
	}
}

// dropRestoredPrincipals removes the principals table of the restored
// schema, so that each query that reads it fails.
func dropRestoredPrincipals(ctx context.Context, t *testing.T, tx pgx.Tx) {
	t.Helper()

	execAll(ctx, t, tx, `DROP TABLE `+stepsLive+`.principals`)
}

// TestRefuseForeignTOTPFactorsFailsClosedOnAReadError makes the count fail
// and checks that the check returns the error, so that a factor of an agent
// cannot pass when the count cannot run. The test fails when the check
// returns nil on a read error.
func TestRefuseForeignTOTPFactorsFailsClosedOnAReadError(t *testing.T) {
	t.Parallel()

	ctx, tx := stagedRestoreTx(t)
	seedForeignFactor(ctx, t, tx)
	dropRestoredPrincipals(ctx, t, tx)

	err := refuseForeignTOTPFactors(ctx, tx, stepsLive)
	if err == nil {
		t.Fatal("err = nil, want the read error")
	}

	if errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("err = %v, want a read error that is not a verdict on the file", err)
	}
}

// TestSecondFactorStepFailsClosedOnAReadError makes the check of the step
// fail and checks that the step returns the error before it carries a lock or
// clears a code: the restored factor keeps its counts, the restored code
// stays, and the live code stays. The step runs in a savepoint, because a
// failed statement aborts its transaction. The test fails when the step
// ignores the error of the check, or when the check returns nil on a read
// error.
func TestSecondFactorStepFailsClosedOnAReadError(t *testing.T) {
	t.Parallel()

	ctx, tx := stagedRestoreTx(t)

	execAll(ctx, t, tx,
		`INSERT INTO `+stepsLive+`.principals (id, kind) VALUES ('prn-a', 'person')`,
		`INSERT INTO `+stepsLive+`.mfa_totp_factors (id, person_id, failures) VALUES ('tot-a', 'prn-a', 0)`,
		`INSERT INTO `+stepsPrevious+`.mfa_totp_factors (id, person_id, failures) VALUES ('tot-a', 'prn-a', 7)`,
		`INSERT INTO `+stepsLive+`.mfa_recovery_codes (person_id, digest) VALUES ('prn-a', '\x01')`,
		`INSERT INTO `+stepsPrevious+`.mfa_recovery_codes (person_id, digest) VALUES ('prn-a', '\x02')`,
	)
	dropRestoredPrincipals(ctx, t, tx)

	sp, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("savepoint: %v", err)
	}

	_, stepErr := secondFactorStep(
		ctx,
		sp,
		serverAuditTx{q: db.New(sp), open: auditlock.Open{}},
		stepsLive,
		stepsPrevious,
	)
	if stepErr == nil || !strings.Contains(stepErr.Error(), "count TOTP factors of other principals") {
		t.Fatalf("err = %v, want the read error of the check", stepErr)
	}

	if err = sp.Rollback(ctx); err != nil {
		t.Fatalf("roll back the savepoint: %v", err)
	}

	var failures, restored, previous int64
	err = tx.QueryRow(ctx, `SELECT failures FROM `+stepsLive+`.mfa_totp_factors`).Scan(&failures)
	if err != nil || failures != 0 {
		t.Fatalf("restored factor failures = %d, %v; want 0 (no carry)", failures, err)
	}

	err = tx.QueryRow(ctx, `SELECT COUNT(*) FROM `+stepsLive+`.mfa_recovery_codes`).Scan(&restored)
	if err != nil || restored != 1 {
		t.Fatalf("restored codes = %d, %v; want 1 (no clear)", restored, err)
	}

	err = tx.QueryRow(ctx, `SELECT COUNT(*) FROM `+stepsPrevious+`.mfa_recovery_codes`).Scan(&previous)
	if err != nil || previous != 1 {
		t.Fatalf("live codes = %d, %v; want 1", previous, err)
	}
}
