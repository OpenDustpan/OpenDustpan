package postgres

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
)

// planRecorder is a db.DBTX that sends each statement of a replay query to a
// transaction as EXPLAIN (VERBOSE), and keeps the plan text of the last one.
// The plan names each relation with its schema, so the test reads from it which
// schema the statement resolved.
type planRecorder struct {
	tx   pgx.Tx
	plan string
	err  error
}

func (r *planRecorder) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	r.explain(ctx, sql, args)

	return pgconn.CommandTag{}, r.err
}

func (r *planRecorder) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.explain(ctx, sql, args)

	return nil, fmt.Errorf("explain only: %w", r.err)
}

func (r *planRecorder) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	r.explain(ctx, sql, args)

	return errRow{r.err}
}

func (r *planRecorder) explain(ctx context.Context, sql string, args []any) {
	rows, err := r.tx.Query(ctx, "EXPLAIN (VERBOSE) "+sql, args...)
	if err != nil {
		r.err = err

		return
	}

	defer rows.Close()

	var plan strings.Builder

	for rows.Next() {
		var line string
		if scanErr := rows.Scan(&line); scanErr != nil {
			r.err = scanErr

			return
		}

		plan.WriteString(line + "\n")
	}

	r.plan, r.err = plan.String(), rows.Err()
}

type errRow struct{ err error }

func (e errRow) Scan(...any) error { return e.err }

// replayQueryCase is one query of the replay, or the read of the journal, with
// the table that it changes or reads. The journal read is served by the control
// schema, and every other query by the live schema.
type replayQueryCase struct {
	name    string
	table   string
	control bool
	run     func(ctx context.Context, q *db.Queries) error
}

// changed returns f as a function that drops the count of changed rows.
func changed(f func(context.Context, *db.Queries) (int64, error)) func(context.Context, *db.Queries) error {
	return func(ctx context.Context, q *db.Queries) error {
		_, err := f(ctx, q)

		return err
	}
}

// replayQueryCases lists every query of the replay and of the journal read.
func replayQueryCases() []replayQueryCase {
	return []replayQueryCase{
		{
			name: "ReplayDisablePrincipal", table: "principals", control: false,
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayDisablePrincipal(ctx, db.ReplayDisablePrincipalParams{AtMs: 1, Target: "x"})
			}),
		},
		{
			name: "ReplayDisableProvider", table: "sign_in_providers", control: false,
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayDisableProvider(ctx, db.ReplayDisableProviderParams{AtMs: 1, Target: "x"})
			}),
		},
		{
			name: "ReplayEndProviderSessions", table: "sessions", control: false,
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayEndProviderSessions(ctx, db.ReplayEndProviderSessionsParams{
					AtMs: 1, EndReason: "x", Target: "x",
				})
			}),
		},
		{
			name: "ReplayEndSession", table: "sessions", control: false,
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayEndSession(ctx, db.ReplayEndSessionParams{AtMs: 1, EndReason: "x", Target: "x"})
			}),
		},
		{
			name: "ReplayEndTempAdmin", table: "temp_admins", control: false,
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayEndTempAdmin(ctx, db.ReplayEndTempAdminParams{AtMs: 1, Target: "x"})
			}),
		},
		{
			name: "ReplayReleaseRunnerClaims", table: "durable_operations", control: false,
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayReleaseRunnerClaims(ctx, "x")
			}),
		},
		{
			name: "ReplayRetireRunner", table: "runners", control: false,
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayRetireRunner(ctx, db.ReplayRetireRunnerParams{AtMs: 1, Target: "x"})
			}),
		},
		{
			name: "ReplayRevokeGrant", table: "grants", control: false,
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayRevokeGrant(ctx, db.ReplayRevokeGrantParams{AtMs: 1, RevokedBy: "x", Target: "x"})
			}),
		},
		{
			name: "ReplayRevokeJoinToken", table: "runner_join_tokens", control: false,
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayRevokeJoinToken(ctx, db.ReplayRevokeJoinTokenParams{AtMs: 1, Target: "x"})
			}),
		},
		{
			name: "ReplayRevokeToken", table: "access_tokens", control: false,
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayRevokeToken(ctx, db.ReplayRevokeTokenParams{AtMs: 1, Target: "x"})
			}),
		},
		{
			name: "ReplayTempAdminDisablePrincipal", table: "principals", control: false,
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayTempAdminDisablePrincipal(ctx, db.ReplayTempAdminDisablePrincipalParams{
					AtMs: 1, Target: "x",
				})
			}),
		},
		{
			name: "ReplayTempAdminRemoveMemberships", table: "group_members", control: false,
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayTempAdminRemoveMemberships(ctx, db.ReplayTempAdminRemoveMembershipsParams{
					AtMs: 1, Target: "x",
				})
			}),
		},
		{
			name: "ReplayTempAdminRevokeGrants", table: "grants", control: false,
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayTempAdminRevokeGrants(ctx, db.ReplayTempAdminRevokeGrantsParams{
					AtMs: 1, RevokedBy: "x", Target: "x",
				})
			}),
		},
		{
			name: "ReplayTempAdminRevokeTokens", table: "access_tokens", control: false,
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayTempAdminRevokeTokens(ctx, db.ReplayTempAdminRevokeTokensParams{AtMs: 1, Target: "x"})
			}),
		},
		{
			name: "CountEnabledBreakGlassTarget", table: "principals", control: false,
			run: func(ctx context.Context, q *db.Queries) error {
				_, err := q.CountEnabledBreakGlassTarget(ctx, "x")

				return err
			},
		},
		{
			name: "ReadMaintenanceRevocations", table: "maintenance_revocations", control: true,
			run: func(ctx context.Context, q *db.Queries) error {
				_, err := q.ReadMaintenanceRevocations(ctx)

				return err
			},
		},
	}
}

// TestReplayQueriesResolveOnlyInTheirSchema sends hostile shadows to each query
// of the replay and to the read of the journal. A table of the same name sits
// in pg_temp, and in the schema that the query must not use: the control schema
// for a replay query, the live schema for the journal read. With the search
// path that the replay sets, each statement still names the right schema in its
// plan, and no other. A replay that resolved to a shadow would skip each
// revocation in silence, so this is the fail-closed check of the search path.
func TestReplayQueriesResolveOnlyInTheirSchema(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s := openKeepLockStore(t, testPostgresURL(t))
	live := liveSchema(ctx, t, s)
	control := live + controlSuffix

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	t.Cleanup(func() {
		if rbErr := tx.Rollback(context.WithoutCancel(ctx)); rbErr != nil {
			t.Logf("rollback: %v", rbErr)
		}
	})

	plantShadows(ctx, t, tx, live, control)

	rec := &planRecorder{tx: tx, plan: "", err: nil}

	// The queries share one transaction, so they run one after the other.
	for _, tc := range replayQueryCases() {
		schema, other := live, control
		if tc.control {
			schema, other = control, live
		}

		if setErr := setReplaySearchPath(ctx, db.New(tx), schema); setErr != nil {
			t.Fatalf("%s: set the search path: %v", tc.name, setErr)
		}

		rec.plan, rec.err = "", nil

		// The recorder returns no rows: the plan is the result.
		if runErr := tc.run(ctx, db.New(rec)); runErr != nil && rec.plan == "" {
			t.Fatalf("%s: explain: %v", tc.name, runErr)
		}

		requirePlanSchema(t, tc, rec.plan, schema, other)
	}
}

// requirePlanSchema checks that plan names the table in schema, and names no
// shadow in pg_temp or in the other schema.
func requirePlanSchema(t *testing.T, tc replayQueryCase, plan, schema, other string) {
	t.Helper()

	name, table := tc.name, tc.table

	if !strings.Contains(plan, schema+"."+table) {
		t.Errorf("%s: plan does not name %s.%s:\n%s", name, schema, table, plan)
	}

	for _, bad := range []string{"pg_temp", other + "." + table} {
		if strings.Contains(plan, bad) {
			t.Errorf("%s: plan names %q, a shadow of the table:\n%s", name, bad, plan)
		}
	}
}

// plantShadows makes, in the transaction tx, a table of the name of each table
// of the cases in pg_temp and in the schema that the query must not use. The
// transaction rolls back at the end of the test.
func plantShadows(ctx context.Context, t *testing.T, tx pgx.Tx, live, control string) {
	t.Helper()

	seen := map[string]bool{}

	for _, tc := range replayQueryCases() {
		if seen[tc.table] {
			continue
		}

		seen[tc.table] = true

		source, wrong := pgx.Identifier{live, tc.table}, pgx.Identifier{control, tc.table}
		if tc.control {
			source, wrong = pgx.Identifier{control, tc.table}, pgx.Identifier{live, tc.table}
		}

		for _, stmt := range []string{
			"CREATE TEMP TABLE " + pgx.Identifier{tc.table}.Sanitize() + " (LIKE " + source.Sanitize() + ")",
			"CREATE TABLE IF NOT EXISTS " + wrong.Sanitize() + " (LIKE " + source.Sanitize() + ")",
		} {
			if _, execErr := tx.Exec(ctx, stmt); execErr != nil {
				t.Fatalf("plant a shadow with %q: %v", stmt, execErr)
			}
		}
	}
}

// TestReplayIgnoresTheSessionSearchPath sends a hostile search path to the
// replay: the session of the swap has a search path that holds only a schema
// with empty tables of the names of the journal and of the tables of the replay.
// Without the search path that the replay sets, it reads the empty journal and
// skips the revocation in silence. With it, the replay reads the real journal,
// disables the provider in the live schema, and sets the search path of the
// session back.
func TestReplayIgnoresTheSessionSearchPath(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s := openKeepLockStore(t, testPostgresURL(t))
	live := liveSchema(ctx, t, s)
	control := live + controlSuffix

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	t.Cleanup(func() {
		if rbErr := tx.Rollback(context.WithoutCancel(ctx)); rbErr != nil {
			t.Logf("rollback: %v", rbErr)
		}
	})

	const shadow = "shadow_replay"

	for _, stmt := range []string{
		"INSERT INTO " + pgx.Identifier{live, "sign_in_providers"}.Sanitize() + ` (provider_id, issuer, display_name,
 client_id, client_secret, scopes, auto_create, enabled, created_at_ms, updated_at_ms, version)
 VALUES ('idp', 'https://idp.example', 'idp', 'c', '\x00', 'openid', false, true, 1, 1, 1)`,
		"INSERT INTO " + pgx.Identifier{control, "maintenance_revocations"}.Sanitize() +
			` (kind, target, end_reason, actor, object, at_ms) VALUES ('provider', 'idp', '', 'admin', 'provider:idp', 1700000000000)`,
		"CREATE SCHEMA " + shadow,
		"CREATE TABLE " + shadow + ".maintenance_revocations (LIKE " + pgx.Identifier{control, "maintenance_revocations"}.Sanitize() + ")",
		"CREATE TABLE " + shadow + ".sign_in_providers (LIKE " + pgx.Identifier{live, "sign_in_providers"}.Sanitize() + ")",
		"SET LOCAL search_path TO " + shadow,
	} {
		if _, execErr := tx.Exec(ctx, stmt); execErr != nil {
			t.Fatalf("prepare with %q: %v", stmt, execErr)
		}
	}

	srv := serverAuditTx{q: db.New(tx), open: auditlock.Open{}}
	if replayErr := s.replayRevocations(ctx, srv, tx, live, ""); replayErr != nil {
		t.Fatalf("replayRevocations: %v", replayErr)
	}

	var enabled bool

	providers := pgx.Identifier{live, "sign_in_providers"}.Sanitize()
	row := tx.QueryRow(ctx, "SELECT enabled FROM "+providers+" WHERE provider_id = 'idp'")
	if scanErr := row.Scan(&enabled); scanErr != nil {
		t.Fatalf("read the provider: %v", scanErr)
	}

	if enabled {
		t.Error("the provider is still enabled: the replay used the search path of the session and skipped the journal")
	}

	if got := showSearchPath(ctx, t, tx); got != shadow {
		t.Errorf("search path after the replay = %q, want %q (the path before it)", got, shadow)
	}
}
