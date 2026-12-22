package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// endSession ends the session with the process ID pid, as a failover does.
func endSession(ctx context.Context, s *Store, pid uint32) error {
	if _, err := s.pool.Exec(ctx, "SELECT pg_terminate_backend($1)", int64(pid)); err != nil {
		return fmt.Errorf("end session %d: %w", pid, err)
	}

	return nil
}

// TestLongTransactionInAGap proves that a long transaction whose session dies
// ends with a gap, also when its function returns only its own sentinel, and
// that an error of the function in a live session stays as it is.
func TestLongTransactionInAGap(t *testing.T) {
	t.Parallel()

	s := openStoreURL(t, pgtest.MigratedURL(t, testURL(t)))

	run := func(before func(ctx context.Context, tx pgx.Tx) error) error {
		return s.inLongTx(t.Context(), backupBound(), defaultTx(), func(tx pgx.Tx) error {
			if err := before(t.Context(), tx); err != nil {
				return err
			}

			var n int
			if err := tx.QueryRow(t.Context(), "SELECT 1").Scan(&n); err != nil || n == 1 {
				return fmt.Errorf("read rows: %w", backup.ErrExportRead)
			}

			return nil
		})
	}

	dead := run(func(ctx context.Context, tx pgx.Tx) error { return endSession(ctx, s, tx.Conn().PgConn().PID()) })
	if !errors.Is(dead, namespace.ErrUnreachable) || !errors.Is(dead, backup.ErrExportRead) {
		t.Errorf("long transaction whose session died = %v, want ErrUnreachable and ErrExportRead", dead)
	}

	alive := run(func(context.Context, pgx.Tx) error { return nil })
	if errors.Is(alive, namespace.ErrUnavailable) || !errors.Is(alive, backup.ErrExportRead) {
		t.Errorf("long transaction in a live session = %v, want only ErrExportRead", alive)
	}
}

// TestExportInAGap proves that a backup whose export loses its session in the
// first table reports a gap.
func TestExportInAGap(t *testing.T) {
	t.Parallel()

	s := openStoreURL(t, pgtest.MigratedURL(t, testURL(t)))

	sink := func(string) (io.WriteCloser, error) {
		_, err := s.pool.Exec(t.Context(), `SELECT pg_terminate_backend(pid) FROM pg_stat_activity
			WHERE pid <> pg_backend_pid() AND datname = current_database()
			AND pid IN (SELECT pid FROM pg_locks l JOIN pg_class c ON c.oid = l.relation
				WHERE c.relnamespace = current_schema()::regnamespace)`)
		if err != nil {
			return nil, fmt.Errorf("end the session of the export: %w", err)
		}

		return discardCloser{Writer: io.Discard}, nil
	}

	if _, _, err := s.ExportPortable(t.Context(), sink); !errors.Is(err, namespace.ErrUnreachable) {
		t.Fatalf("export whose session died = %v, want ErrUnreachable", err)
	}
}

type discardCloser struct{ io.Writer }

func (discardCloser) Close() error { return nil }

// TestMaintenanceReadsKeepTheGap proves that the reads and writes of a restore
// that report maintenance.ErrUnavailable also report the gap behind it.
func TestMaintenanceReadsKeepTheGap(t *testing.T) {
	t.Parallel()

	s := openStoreURL(t, pgtest.MigratedURL(t, testURL(t)))

	for name, call := range map[string]func(ctx context.Context, tx pgx.Tx) error{
		"leave at the end": func(ctx context.Context, tx pgx.Tx) error {
			return leaveAtRestoreEnd(ctx, db.New(tx), backup.MintRestoreID())
		},
		"minimum in a transaction": s.checkTxMinimum,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tx, err := s.pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin: %v", err)
			}

			t.Cleanup(func() { rollbackQuietly(context.WithoutCancel(t.Context()), tx) })

			if err := endSession(t.Context(), s, tx.Conn().PgConn().PID()); err != nil {
				t.Fatal(err)
			}

			checkMaintenanceGap(t, call(t.Context(), tx))
		})
	}
}

// TestBinaryMinimumKeepsTheGap proves the same for the check at the start of a
// restore, which takes its connection from the pool.
func TestBinaryMinimumKeepsTheGap(t *testing.T) {
	t.Parallel()

	proxy, proxied := startHoldProxy(t, pgtest.MigratedURL(t, testURL(t)))
	s := openStoreURL(t, proxied)
	s.reads.rt.deadline = shortDeadline

	proxy.hold()
	t.Cleanup(proxy.close)

	checkMaintenanceGap(t, s.CheckBinaryMinimum(t.Context()))
}

func checkMaintenanceGap(t *testing.T, err error) {
	t.Helper()

	if !errors.Is(err, maintenance.ErrUnavailable) || !errors.Is(err, namespace.ErrUnreachable) {
		t.Errorf("call in a gap = %v, want maintenance.ErrUnavailable and ErrUnreachable", err)
	}
}
