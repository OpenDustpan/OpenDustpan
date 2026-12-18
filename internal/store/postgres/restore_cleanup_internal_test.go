package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/pkg/backup"
)

func TestDropCleanSchemasRollsBackOnPreviousSchemaLock(t *testing.T) {
	t.Parallel()

	s := openKeepLockStore(t, testPostgresURL(t))
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	const stage = areaPrefix + "abcdefghijklmnopqrst_1"
	const previous = previousPrefix + "abcdefghijklmnopqrst"

	names := []string{stage, stage + "_control", previous}
	for _, name := range names {
		if _, err := s.pool.Exec(ctx, "CREATE SCHEMA "+pgIdent(name)); err != nil {
			t.Fatalf("create schema %q: %v", name, err)
		}
	}

	if _, err := s.pool.Exec(ctx, "CREATE TABLE "+pgIdent(previous)+".held (id integer)"); err != nil {
		t.Fatalf("create the previous table: %v", err)
	}

	drop := func() error {
		return s.inLongTx(ctx, backupBound(), readWriteOpts(), func(tx pgx.Tx) error {
			return dropCleanSchemas(ctx, tx, names, 100*time.Millisecond)
		})
	}

	// The lock blocks the last drop after the staging and control schemas drop.
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, lockErr := tx.Exec(ctx, "LOCK TABLE "+pgIdent(previous)+".held IN ACCESS SHARE MODE"); lockErr != nil {
			return fmt.Errorf("lock previous table: %w", lockErr)
		}

		if dropErr := drop(); !errors.Is(dropErr, backup.ErrRestoreBusy) {
			t.Fatalf("drop with the previous table locked: got %v, want ErrRestoreBusy", dropErr)
		}

		return nil
	})
	if err != nil {
		t.Fatalf("hold the previous table lock: %v", err)
	}

	assertRestoreSchemaCount(ctx, t, s, names, len(names))

	for attempt := 1; attempt <= 2; attempt++ {
		if dropErr := drop(); dropErr != nil {
			t.Fatalf("drop after unlock, attempt %d: %v", attempt, dropErr)
		}

		assertRestoreSchemaCount(ctx, t, s, names, 0)
	}
}

// TestDropCleanSchemasRefusesWrongSchema sends names that are not the name of
// a staging area or a previous schema direct to the drop, as if every caller
// check failed: names without a restore prefix, a partial prefix, a prefix
// with no ID, and IDs of a wrong length or alphabet. The drop refuses each
// one with ErrCorrupt, and the schema stays.
func TestDropCleanSchemasRefusesWrongSchema(t *testing.T) {
	t.Parallel()

	s := openKeepLockStore(t, testPostgresURL(t))
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	const unprefixed = "keep_me_abcdefghijklmnopqrst"
	if _, err := s.pool.Exec(ctx, "CREATE SCHEMA "+pgIdent(unprefixed)); err != nil {
		t.Fatalf("create schema %q: %v", unprefixed, err)
	}

	refused := []string{
		"public",
		unprefixed,
		`x"; DROP SCHEMA public; --`,
		"restore_pre",
		"restore_prev",
		"restore_prev_",
		"restore_stage_",
		"restore_stage_abcdefghijklmnopqrst",
		"restore_stage_abcdefghijklmnopqrst_",
		"restore_stage_abcdefghijklmnopqrst_0",
		"restore_stage_abcdefghijklmnopqrst_1_other",
		"restore_prev_abcdefghijklmnopqrs",
		"restore_prev_abcdefghijklmnopqrstu",
		"restore_prev_ABCDEFGHIJKLMNOPQRST",
		"restore_prev_abcdefghijklmnopqrst_control",
		"restore_prev_abcdefghijklmnopqrst\n",
	}

	for _, name := range refused {
		err := s.inLongTx(ctx, backupBound(), readWriteOpts(), func(tx pgx.Tx) error {
			return dropCleanSchemas(ctx, tx, []string{name}, 100*time.Millisecond)
		})
		if !errors.Is(err, backup.ErrCorrupt) {
			t.Fatalf("drop of schema %q: got %v, want ErrCorrupt", name, err)
		}
	}

	assertRestoreSchemaCount(ctx, t, s, []string{"public", unprefixed}, 2)
}

func assertRestoreSchemaCount(ctx context.Context, t *testing.T, s *Store, names []string, want int) {
	t.Helper()

	var got int

	const query = "SELECT count(*) FROM pg_namespace WHERE nspname = ANY($1::text[])"
	if countErr := s.pool.QueryRow(ctx, query, names).Scan(&got); countErr != nil {
		t.Fatalf("count the restore schemas: %v", countErr)
	}

	if got != want {
		t.Fatalf("found %d restore schemas, want %d", got, want)
	}
}
