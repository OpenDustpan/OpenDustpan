package sqlite //nolint:testpackage // The white-box template state is unexported, so the exporter must stay in that package.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/registry"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/stack"
)

// RunWithoutForeignKeys runs query with args on one connection of sqlDB with
// the foreign key checks off, as a restore or a failover changes a row.
func RunWithoutForeignKeys(ctx context.Context, sqlDB *sql.DB, query string, args ...any) error {
	pinned, err := sqlDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("take a connection: %w", err)
	}

	runErr := func() error {
		if _, err := pinned.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
			return fmt.Errorf("turn foreign key checks off: %w", err)
		}

		if _, err := pinned.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("%s: %w", query, err)
		}

		return nil
	}()
	if closeErr := pinned.Close(); closeErr != nil {
		return fmt.Errorf("release the connection: %w", errors.Join(runErr, closeErr))
	}

	return runErr
}

// HoldSwapLock takes the lock that the online restore swap of s takes, and
// returns the function that ends it.
func HoldSwapLock(s *Store) func() {
	s.mu.Lock()

	return s.mu.Unlock
}

// DB returns the database handle of s, so a test can read or change rows
// with direct SQL.
func DB(s *Store) *sql.DB {
	return s.conn
}

// RemoveInternalTemplates removes the white-box template directory built for
// this test binary. It skips removal when the template was never built.
func RemoveInternalTemplates() error {
	if internalTemplateState.dir == "" {
		return nil
	}

	if err := os.RemoveAll(internalTemplateState.dir); err != nil {
		return fmt.Errorf("remove store template: %w", err)
	}

	return nil
}

// CheckSettingFence runs the comparison of the fence and the namespace that
// SetSetting makes before it opens a transaction.
func CheckSettingFence(ns namespace.Name, fence namespace.Fence) error {
	return settingFenceBinds(ns, fence)
}

// MarkSupersededCheckpointInTx runs the mark of the replaced checkpoint in its
// own transaction. cp names the write, and readKey is the key that the sequence
// check read.
func MarkSupersededCheckpointInTx(
	ctx context.Context, s *Store, stackID stack.ID, cp stack.Checkpoint, readKey blob.Key,
) error {
	return s.inTx(ctx, func(q *db.Queries) error {
		return markSuperseded(ctx, q, cp, stackID.String(), readKey)
	})
}

// AgeSupersededMarks moves every mark of the stack before at, with a direct
// SQL update. The cases of the superseded sweep need marks older than the
// grace period without a wait.
func (s *Store) AgeSupersededMarks(ctx context.Context, stackID stack.ID, at time.Time) error {
	const stmt = `UPDATE checkpoint_supersedes SET superseded_at_ms = ? WHERE stack_id = ?`

	if _, err := s.conn.ExecContext(ctx, stmt, at.UnixMilli(), stackID.String()); err != nil {
		return fmt.Errorf("age superseded marks: %w", err)
	}

	return nil
}

// AgeCancel sets the time of the cancel of the operation id to age before the
// clock of the database, with a direct SQL update. The cases of the renewal of
// a job session need a cancel older than the bound without a wait.
func (s *Store) AgeCancel(ctx context.Context, id durable.ID, age time.Duration) error {
	now, err := s.DatabaseNow(ctx)
	if err != nil {
		return fmt.Errorf("age cancel: %w", err)
	}

	at := now.Add(-age)

	const stmt = `UPDATE durable_operations SET cancel_requested_at_ms = ? WHERE id = ?`

	if _, err = s.conn.ExecContext(ctx, stmt, at.UnixMilli(), string(id)); err != nil {
		return fmt.Errorf("age cancel: %w", err)
	}

	return nil
}

// ClearCancelTime sets the time of the cancel of the operation id to 0, as a row
// that a server of another version wrote has it, with a direct SQL update.
func (s *Store) ClearCancelTime(ctx context.Context, id durable.ID) error {
	const stmt = `UPDATE durable_operations SET cancel_requested_at_ms = 0 WHERE id = ?`

	if _, err := s.conn.ExecContext(ctx, stmt, string(id)); err != nil {
		return fmt.Errorf("clear cancel time: %w", err)
	}

	return nil
}

// SettingWrite is the input of WriteSettingInTx.
type SettingWrite struct {
	Namespace namespace.Name
	Value     outputshare.Default
	Fence     namespace.Fence
	Entry     audit.Entry
}

// WriteSettingInTx writes the setting through the transaction of SetSetting
// and skips the pre-check, so a test reaches the layer inside the
// transaction alone.
func WriteSettingInTx(ctx context.Context, s *Store, w SettingWrite) error {
	return outputSharingSettings{s: s}.writeSetting(ctx, w.Namespace, w.Value, w.Fence, w.Entry)
}

// SetSettingRow writes the row of the installation setting key with value. It
// is a fixture: it skips the checks and the audit entry of the setting store.
func SetSettingRow(ctx context.Context, s *Store, key, value string) error {
	const stmt = `INSERT INTO settings (scope_id, key, value, updated_at_ms) VALUES (?, ?, ?, ?)
ON CONFLICT (scope_id, key) DO UPDATE SET value = excluded.value, updated_at_ms = excluded.updated_at_ms`

	updatedAtMs := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	if _, err := s.conn.ExecContext(ctx, stmt, serverScopeID, key, value, updatedAtMs); err != nil {
		return fmt.Errorf("write setting %s: %w", key, err)
	}

	return nil
}

// ReadSettingInTx reads the installation setting key through the read
// transaction of the job stores, so a test reaches the Tx read alone.
func ReadSettingInTx(ctx context.Context, s *Store, key string) (string, bool, error) {
	var (
		value string
		found bool
	)

	err := jobRunner{s: s}.Read(ctx, func(tx jobstore.Tx) error {
		v, ok, err := tx.SettingValue(ctx, key)
		if err != nil {
			return fmt.Errorf("read setting %s: %w", key, err)
		}

		value, found = v, ok

		return nil
	})

	return value, found, err
}

// SourceFilterWrite is the input of WriteSourceFilterInTx.
type SourceFilterWrite struct {
	Namespace namespace.Name
	Text      string
	Fence     namespace.Fence
	Entry     audit.Entry
}

// WriteSourceFilterInTx writes the source filter through the transaction of
// SetFilter and skips the pre-check, so a test reaches the layer inside the
// transaction alone.
func WriteSourceFilterInTx(ctx context.Context, s *Store, w SourceFilterWrite) error {
	return SourceFilterStore{s: s}.writeFilter(ctx, w.Namespace, w.Text, w.Fence, w.Entry)
}

// SetBetweenPageReads sets the hook that QueryStacks and QueryUnits run after
// the statement of the page and before the statement of its tags or labels.
func SetBetweenPageReads(s *Store, hook func(ctx context.Context)) {
	s.betweenPageReads = hook
}

// SetBetweenDeletedFactsReads sets the hook that GetDeletedUnitFacts runs
// after the collection select and before the labels select, inside the
// read-only transaction. Nil in production.
func SetBetweenDeletedFactsReads(s *Store, hook func(ctx context.Context)) {
	s.betweenDeletedFactsReads = hook
}

// runnerControlStatement is one write of the control rows of the runner
// protocol of the test hook: the SQL and its arguments.
type runnerControlStatement struct {
	stmt string
	args []any
}

// runnerControlStatements returns one row for each control table of the
// runner protocol, for the runner runnerID in the rows that name one. The
// control rows of a live session need a durable operation, so the test writes
// them through SQL.
func runnerControlStatements(runnerID string) []runnerControlStatement {
	return []runnerControlStatement{
		{
			stmt: `INSERT INTO runner_claims (operation_id, token, claimed_at_ms, job_id, phase) ` +
				`VALUES ('op-control', 1, 1, '', 0)`,
			args: nil,
		},
		{
			stmt: `INSERT INTO runner_handoff_tokens (sha256, operation_id, token, runner_id, kind, issued_at_ms, ` +
				`expires_at_ms, used_at_ms) VALUES ('control-hash', 'op-control', 1, ?, 'launcher', 1, 2, 0)`,
			args: []any{runnerID},
		},
		{
			stmt: `INSERT INTO runner_sessions (id, operation_id, token, runner_id, kind, key_public, ` +
				`key_created_at_ms, created_at_ms) VALUES ('control-session', 'op-control', 1, ?, 'launcher', X'00', 1, 1)`,
			args: []any{runnerID},
		},
		{
			stmt: `INSERT INTO runner_nonces (subject, nonce, expires_at_ms) VALUES ('control', 'nonce', 2)`,
			args: nil,
		},
	}
}

// runnerControlTableNames lists the control tables that SeedRunnerControlRows
// writes and CountRunnerControlRows counts.
//
//nolint:gochecknoglobals // Fixed table names of the test hook, read only.
var runnerControlTableNames = []string{"runner_claims", "runner_handoff_tokens", "runner_sessions", "runner_nonces"}

// SeedRunnerControlRows writes one row in each control table of the runner
// protocol, for the runner runnerID in the rows that name one.
func SeedRunnerControlRows(ctx context.Context, s *Store, runnerID string) error {
	for _, stmt := range runnerControlStatements(runnerID) {
		if _, err := s.conn.ExecContext(ctx, stmt.stmt, stmt.args...); err != nil {
			return fmt.Errorf("seed runner control row: %w", err)
		}
	}

	return nil
}

// SeedHeartbeatRow writes one durable_heartbeats row with exactly the given
// time and lease, as the upsert of Beat writes it. It is a test hook for the
// ordering cases of the heartbeat suite, which cannot wait on the clock of
// the store.
func SeedHeartbeatRow(ctx context.Context, s *Store, owner string, at time.Time, lease time.Duration) error {
	const stmt = `INSERT INTO durable_heartbeats (owner, at_ms, lease_ms)
		VALUES (?, ?, ?)
		ON CONFLICT (owner) DO UPDATE SET at_ms = excluded.at_ms, lease_ms = excluded.lease_ms`

	if _, err := s.conn.ExecContext(ctx, stmt, owner, at.UnixMilli(), lease.Milliseconds()); err != nil {
		return fmt.Errorf("seed heartbeat row: %w", err)
	}

	return nil
}

// CountRunnerControlRows returns the number of rows in each control table of
// the runner protocol.
func CountRunnerControlRows(ctx context.Context, s *Store) (map[string]int64, error) {
	counts := make(map[string]int64, len(runnerControlTableNames))

	for _, table := range runnerControlTableNames {
		var n int64
		if err := s.conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
			return nil, fmt.Errorf("count rows of %s: %w", table, err)
		}

		counts[table] = n
	}

	return counts, nil
}

// ColumnsForTest returns the names of the columns of table.
func ColumnsForTest(ctx context.Context, s *Store, table string) ([]string, error) {
	return s.liveColumns(ctx, table)
}

// DumpTable returns the rows of table as text, in the order of the text.
func DumpTable(ctx context.Context, s *Store, table string) ([]string, error) {
	columns, err := s.liveColumns(ctx, table)
	if err != nil {
		return nil, err
	}

	fields := make([]string, 0, len(columns))
	for _, column := range columns {
		fields = append(fields, `quote("`+column+`")`)
	}

	query := `SELECT json_group_array(line) FROM (SELECT ` + strings.Join(fields, ` || ',' || `) +
		` AS line FROM "` + table + `" ORDER BY 1)`

	var text string
	if err := statementOf(query).queryRow(ctx, s.conn).Scan(&text); err != nil {
		return nil, fmt.Errorf("read table %s: %w", table, err)
	}

	var lines []string
	if err := json.Unmarshal([]byte(text), &lines); err != nil {
		return nil, fmt.Errorf("decode the rows of table %s: %w", table, err)
	}

	return lines, nil
}

// SetItemKeyAttemptDeadline makes the attempt deadline of each item key
// transaction that starts after the call d after its start, for the late
// commit cases of the conformance suite.
func SetItemKeyAttemptDeadline(s *Store, d time.Duration) {
	s.attemptDeadline = func(_ context.Context, start time.Time) time.Time {
		return start.Add(d)
	}
}

// RollBackItemKey inserts the prepared key and returns cause to abort the transaction.
func (s *Store) RollBackItemKey(
	ctx context.Context, p secret.PreparedItemKey, fence namespace.Fence, cause error,
) error {
	return jobRunner{s: s}.Write(ctx, fence, func(tx jobstore.Tx) error {
		if _, err := tx.ItemKeys(fence).CreateItemKey(ctx, p); err != nil {
			return err
		}
		return cause
	})
}

// SeedItemKey stores the record of p with no item, for the suites that need a
// record. It runs in the write transaction of the job stores, as the record of a
// new plan does, so the fence and the attempt deadline bound it. It returns the
// stored record, also with secret.ErrShredded.
func (s *Store) SeedItemKey(
	ctx context.Context, p secret.PreparedItemKey, fence namespace.Fence,
) (secret.ItemKey, error) {
	var stored secret.ItemKey

	err := jobRunner{s: s}.Write(ctx, fence, func(tx jobstore.Tx) error {
		var createErr error

		stored, createErr = tx.ItemKeys(fence).CreateItemKey(ctx, p)

		return createErr
	})
	if err != nil && !errors.Is(err, secret.ErrShredded) {
		return secret.ItemKey{}, err
	}

	return stored, err
}

// SetNowForTest replaces the clock of the item key attempt code of s.
func SetNowForTest(s *Store, now func() time.Time) {
	s.now = now
}

// OpenAtForTest opens a store whose clock starts at at, so a test decides the
// install time of the housekeeping grants.
func OpenAtForTest(ctx context.Context, path string, at time.Time) (*Store, error) {
	return Open(ctx, path, func(s *Store) { s.now = func() time.Time { return at } })
}

// JobWrite runs fn in one write transaction of the job stores of s.
func JobWrite(ctx context.Context, s *Store, fence namespace.Fence, fn func(jobstore.Tx) error) error {
	return jobRunner{s: s}.Write(ctx, fence, fn)
}

// JobRead runs fn in one read transaction of the job stores of s.
func JobRead(ctx context.Context, s *Store, fn func(jobstore.Tx) error) error {
	return jobRunner{s: s}.Read(ctx, fn)
}

// MarkBreakGlassForTest sets the break-glass flag of the principal
// principalID with direct SQL, as a restored row of a backup can hold it. No
// port sets the flag on a principal that exists.
func (s *Store) MarkBreakGlassForTest(t *testing.T, principalID string) {
	t.Helper()

	res, err := s.conn.ExecContext(t.Context(), `UPDATE principals SET break_glass = 1 WHERE id = ?`, principalID)
	if err != nil {
		t.Fatalf("mark %s as a break-glass account: %v", principalID, err)
	}

	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("mark %s as a break-glass account: %d rows, %v; want 1 row", principalID, n, err)
	}
}

// FlagRegistryFileSQL runs the file flag update of the registry with no check
// in front of it, so that a test can send a digest that the store refuses.
func FlagRegistryFileSQL(ctx context.Context, s *Store, addr registry.Address, version, digest string) (int64, error) {
	return s.queries.FlagRegistryFile(ctx, db.FlagRegistryFileParams{
		Digest: digest, Namespace: addr.Namespace.String(), Name: addr.Name, Version: version,
	})
}

// RegistryFileFlagsText reads the stored text of the file flags of a release.
func RegistryFileFlagsText(ctx context.Context, s *Store, addr registry.Address, version string) (string, error) {
	return s.queries.GetRegistryFileFlags(ctx, db.GetRegistryFileFlagsParams{
		Namespace: addr.Namespace.String(), Kind: string(addr.Kind), Name: addr.Name, System: addr.System,
		Version: version,
	})
}

var errTraceConnection = errors.New("unexpected connection for statement trace")

// TraceStatements records the SQL that the store runs on its single connection.
func TraceStatements(t *testing.T, s *Store, statements *[]string) {
	t.Helper()
	s.conn.SetMaxOpenConns(1)
	conn, err := s.conn.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = conn.Raw(func(raw any) error {
		guarded, ok := raw.(*guardedConn)
		if !ok {
			return fmt.Errorf("%w: %T", errTraceConnection, raw)
		}
		inner, ok := guarded.inner.(driver.Conn)
		if !ok {
			return fmt.Errorf("%w: %T", errTraceConnection, guarded.inner)
		}
		return inner.Raw().Trace(sqlite3.TRACE_STMT, func(_ sqlite3.TraceEvent, _, detail any) error {
			if stmt, ok := detail.(string); ok {
				*statements = append(*statements, stmt)
			}
			return nil
		})
	})
	if err = errors.Join(err, conn.Close()); err != nil {
		t.Fatal(err)
	}
}

// SetHoldSwapFailure injects a failure after the opening writes and before commit.
func SetHoldSwapFailure(s *Store, err error) {
	if err == nil {
		s.swapBeforeCommitHook = nil
		return
	}
	s.swapBeforeCommitHook = func(context.Context) error { return err }
}
