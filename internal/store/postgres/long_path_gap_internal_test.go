package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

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

// closeSocket closes the connection of tx with no word from the server, as a
// lost network path does.
func closeSocket(_ context.Context, _ *Store, tx pgx.Tx) error {
	if err := tx.Conn().PgConn().Conn().Close(); err != nil {
		return fmt.Errorf("close the connection: %w", err)
	}

	return nil
}

// terminate ends the session of tx, as a failover does.
func terminate(ctx context.Context, s *Store, tx pgx.Tx) error {
	return endSession(ctx, s, tx.Conn().PgConn().PID())
}

// outlive waits until the server ended the session of tx on its own.
func outlive(ctx context.Context, s *Store, tx pgx.Tx) error {
	const query = `SELECT count(*) FROM pg_stat_activity WHERE pid = $1`

	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()

	for left := 1; left > 0; <-tick.C {
		if err := s.pool.QueryRow(ctx, query, int64(tx.Conn().PgConn().PID())).Scan(&left); err != nil {
			return fmt.Errorf("read the session: %w", err)
		}
	}

	return nil
}

// limitTransaction gives tx a transaction timeout and waits for its end.
func limitTransaction(ctx context.Context, s *Store, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, "SET LOCAL transaction_timeout = '300ms'"); err != nil {
		return fmt.Errorf("set the transaction timeout: %w", err)
	}

	return outlive(ctx, s, tx)
}

// stayAlive leaves the session of tx open.
func stayAlive(context.Context, *Store, pgx.Tx) error { return nil }

// readRows makes one statement in tx and fails with the sentinel of an export
// only, also when the statement ran.
func readRows(ctx context.Context, tx pgx.Tx) error {
	var n int
	if err := tx.QueryRow(ctx, "SELECT 1").Scan(&n); err != nil {
		return fmt.Errorf("read a row: %w", backup.ErrExportRead)
	}

	return fmt.Errorf("read row %d: %w", n, backup.ErrExportRead)
}

// TestLongTransactionInAGap proves that a long transaction ends with a gap only
// when its session died because the database cannot be reached, also when its
// function returns only its own sentinel. A session that the server ended at
// one of its bounds is no gap, and neither is an error in a live session.
func TestLongTransactionInAGap(t *testing.T) {
	t.Parallel()

	s := openStoreURL(t, pgtest.MigratedURL(t, testURL(t)))

	long := backupBound()
	short := long
	short.idle = shortDeadline

	cases := []struct {
		name  string
		bound longBound
		end   func(ctx context.Context, s *Store, tx pgx.Tx) error
		gap   bool
	}{
		{name: "the server stops", bound: long, end: terminate, gap: true},
		{name: "the connection closes", bound: long, end: closeSocket, gap: true},
		{name: "the idle bound", bound: short, end: outlive, gap: false},
		{name: "the transaction bound", bound: long, end: limitTransaction, gap: false},
		{name: "a live session", bound: long, end: stayAlive, gap: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := s.inLongTx(t.Context(), tc.bound, defaultTx(), func(tx pgx.Tx) error {
				if err := tc.end(t.Context(), s, tx); err != nil {
					return err
				}

				return readRows(t.Context(), tx)
			})

			if errors.Is(err, namespace.ErrUnreachable) != tc.gap || !errors.Is(err, backup.ErrExportRead) {
				t.Errorf("long transaction = %v, want ErrExportRead and a gap: %t", err, tc.gap)
			}
		})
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

// lateGap ends the session of its transaction before the read of the wait of the
// audit chain, so that the read before it still succeeds.
type lateGap struct {
	db.DBTX

	store *Store
	tx    pgx.Tx
}

func (g lateGap) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if strings.Contains(query, "LockAuditChainWait") {
		if err := endSession(ctx, g.store, g.tx.Conn().PgConn().PID()); err != nil {
			return failedRow{err: err}
		}
	}

	return g.DBTX.QueryRow(ctx, query, args...)
}

// TestMaintenanceReadsKeepTheGap proves that the reads and writes of a restore
// that report maintenance.ErrUnavailable also report the gap behind it.
func TestMaintenanceReadsKeepTheGap(t *testing.T) {
	t.Parallel()

	s := openStoreURL(t, pgtest.MigratedURL(t, testURL(t)))

	for name, call := range map[string]func(ctx context.Context, tx pgx.Tx) error{
		"leave at the end": func(ctx context.Context, tx pgx.Tx) error {
			return s.leaveAtRestoreEnd(ctx, db.New(tx), backup.MintRestoreID())
		},
		"the wait of the audit chain": func(ctx context.Context, tx pgx.Tx) error {
			return s.leaveAtRestoreEnd(ctx, db.New(lateGap{DBTX: tx, store: s, tx: tx}), backup.MintRestoreID())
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

			if name != "the wait of the audit chain" {
				if err := endSession(t.Context(), s, tx.Conn().PgConn().PID()); err != nil {
					t.Fatal(err)
				}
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
