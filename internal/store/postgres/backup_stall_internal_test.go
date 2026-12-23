package postgres

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/internal/store/jobcheck"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/installation"
)

// stalledTarget is a backup target that stops answering: each Put reads take
// bytes and then waits. With hold at zero it waits until the caller cancels
// it. Otherwise it goes on after hold, when the database already ended the
// transaction of the export.
type stalledTarget struct {
	blob.Store

	take int64
	hold time.Duration
	puts atomic.Int64
}

func (s *stalledTarget) Put(ctx context.Context, _ blob.Key, r io.Reader) error {
	s.puts.Add(1)

	if _, err := io.CopyN(io.Discard, r, s.take); err != nil {
		return fmt.Errorf("read the first bytes: %w", err)
	}

	var end <-chan time.Time

	if s.hold > 0 {
		timer := time.NewTimer(s.hold)
		defer timer.Stop()

		end = timer.C
	}

	select {
	case <-ctx.Done():
		return fmt.Errorf("wait: %w", ctx.Err())
	case <-end:
		if _, err := io.Copy(io.Discard, r); err != nil {
			return fmt.Errorf("read the rest: %w", err)
		}

		return nil
	}
}

// openFiles opens a blob store in a new directory.
func openFiles(t *testing.T) *fs.Store {
	t.Helper()

	store, err := fs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := store.Close(); closeErr != nil {
			t.Errorf("close blob store: %v", closeErr)
		}
	})

	return store
}

// TestBackupWithAStalledTargetEnds proves through the durable runner that a
// backup whose target stops answering ends failed with a reason at the idle
// bound of its transaction, after one attempt.
func TestBackupWithAStalledTargetEnds(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		take int64
		hold time.Duration
		want string
	}{
		{name: "it never answers", take: 0, hold: 0, want: errSinkStalled.Error()},
		{name: "it stops in a file", take: 1, hold: 0, want: errSinkStalled.Error()},
		{name: "it answers after the bound", take: 0, hold: 2 * shortDeadline, want: errSinkStalled.Error()},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openStoreURL(t, pgtest.MigratedURL(t, testURL(t)))
			s.exportBound.idle = shortDeadline

			target := &stalledTarget{Store: openFiles(t), take: tc.take, hold: tc.hold, puts: atomic.Int64{}}
			row, op := runStalledBackup(t, s, target)

			if row.State != backup.StateFailed || !strings.Contains(row.Error, tc.want) {
				t.Errorf("backup = %q with %q, want failed with %q", row.State, row.Error, tc.want)
			}

			if op.State != durable.StateFailed || op.Attempt != 1 || target.puts.Load() != 1 {
				t.Errorf("operation = %q after %d attempts and %d writes, want failed after 1 and 1",
					op.State, op.Attempt, target.puts.Load())
			}
		})
	}
}

// runStalledBackup runs one backup of s to target and returns its row and its
// operation.
func runStalledBackup(t *testing.T, s *Store, target blob.Store) (backup.Record, durable.Operation) {
	t.Helper()

	if _, err := s.ClaimKind(t.Context(), installation.KindProduction); err != nil {
		t.Fatalf("claim the installation kind: %v", err)
	}

	ops := s.DurableOperationsPort()

	backups, err := backup.NewService(backup.Config{
		Jobs: jobcheck.Checker{}, Exporter: s, Registry: s, Kinds: s, Blobs: openFiles(t), StateOpener: nil,
		Target: target, TargetName: "dir:test", Now: nil, Version: "test", MaxSQLBytes: 0, Operations: ops,
		Owner: "backup", Lease: 0, Logger: nil,
	})
	if err != nil {
		t.Fatalf("backup service: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	id := backup.ID("bkp-stalled")
	if _, runErr := backups.Run(ctx, id); runErr == nil || ctx.Err() != nil {
		t.Fatalf("run of the backup = %v, %v, want an error before the end of the test", runErr, ctx.Err())
	}

	row, err := s.GetBackup(t.Context(), id)
	if err != nil {
		t.Fatalf("read the backup: %v", err)
	}

	list, err := ops.List(t.Context(), durable.Filter{Kind: "", States: nil, Limit: 0})
	if err != nil || len(list) != 1 {
		t.Fatalf("operations = %d, %v, want 1", len(list), err)
	}

	return row, list[0]
}
