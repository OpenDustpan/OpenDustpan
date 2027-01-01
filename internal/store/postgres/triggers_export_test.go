package postgres //nolint:testpackage // The pool is unexported, so the exporter must stay in that package.

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// BeforeSwapCommitForTest makes hook run before the commit of each try of the
// swap of a restore. An error of hook fails the try. A nil hook removes it.
func (s *Store) BeforeSwapCommitForTest(hook func(context.Context) error) {
	s.swapBeforeCommitHook = hook
}

// ExecForTest runs one statement on the database with the given arguments. A
// test uses it to plant a row that no port writes, as a row of another version
// or a restore would bring in.
func (s *Store) ExecForTest(ctx context.Context, query string, args ...any) error {
	if _, err := s.pool.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("exec for test: %w", err)
	}

	return nil
}

// HoldForTest begins a transaction, runs query in it and returns the
// function that commits it. The row locks of query stay held until then.
func (s *Store) HoldForTest(ctx context.Context, query string) (func() error, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin for test: %w", err)
	}

	if _, err := tx.Exec(ctx, query); err != nil {
		return nil, errors.Join(fmt.Errorf("hold for test: %w", err), tx.Rollback(ctx))
	}

	return func() error { return tx.Commit(ctx) }, nil
}

// AppendBreakGlassNamespaceNoticeForTest runs the helper that appends the
// namespace copy of a break-glass disable notice in one write transaction of
// the store. A test calls it with an empty namespace ID, which the disable
// transaction never gives, to reach the check of the helper alone.
func AppendBreakGlassNamespaceNoticeForTest(
	ctx context.Context, s *Store, id namespace.ID, name namespace.Name, n notify.Notification,
) error {
	return s.inTx(ctx, func(q *db.Queries) error {
		return appendBreakGlassNamespaceNotice(ctx, q, id, name, n)
	})
}

// CountDisableNoticesForTest counts the break-glass.disabled notices of every
// scope with raw SQL.
func (s *Store) CountDisableNoticesForTest(ctx context.Context) (int64, error) {
	var n int64
	const query = "SELECT count(*) FROM notifications WHERE type = $1"

	row := s.pool.QueryRow(ctx, query, string(notify.BreakGlassDisabled))
	if err := row.Scan(&n); err != nil {
		return 0, fmt.Errorf("count disable notices: %w", err)
	}

	return n, nil
}

// HideReplayNamespace keeps the foreign key on the backing table. Only the
// lookup after the staged disable sees a missing namespace.
func (s *Store) HideReplayNamespace(t *testing.T, area backup.StagingArea) {
	t.Helper()
	schema, err := areaSchema(area)
	if err != nil {
		t.Fatal("resolve the staged schema")
	}
	ns := stagingTable(schema, "namespaces")
	query := "ALTER TABLE " + ns + " RENAME TO notice_owners; CREATE VIEW " + ns +
		" AS SELECT name, primary_installation, failover_version, created_at_ms, " +
		"allow_forced_writes, allow_unlocked_writes, id, output_sharing_default, " +
		"source_filter FROM " + stagingTable(schema, "notice_owners") +
		" WHERE name <> 'renamed' OR NOT EXISTS (SELECT 1 FROM " + stagingTable(schema, "principals") +
		" WHERE disabled_at_ms IS NOT NULL)"
	if _, err = s.pool.Exec(t.Context(), query); err != nil {
		t.Fatal("prepare the staged namespace lookup")
	}
}

// DisableNoticeCount counts every scope, including a row with an unknown owner.
func (s *Store) DisableNoticeCount(t *testing.T) int {
	t.Helper()
	const query = "SELECT COUNT(*) FROM notifications WHERE type = 'break-glass.disabled'"
	var count int
	if err := s.pool.QueryRow(t.Context(), query).Scan(&count); err != nil {
		t.Fatal("count disable notices")
	}
	return count
}
