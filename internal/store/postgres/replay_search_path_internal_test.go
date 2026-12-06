package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
)

// TestSetReplaySearchPathRefusesHostileNames sends hostile schema names
// straight to setReplaySearchPath, as if Open and the configuration had
// checked nothing. Each name is refused, and no statement reaches the server.
func TestSetReplaySearchPathRefusesHostileNames(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	recorder := &sqlRecorder{sql: ""}
	s := openKeepLockStore(t, testPostgresURL(t))
	conn := genericPlanConn(ctx, t, s, recorder)

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	t.Cleanup(func() {
		if rbErr := tx.Rollback(ctx); rbErr != nil {
			t.Logf("rollback: %v", rbErr)
		}
	})

	for name, schema := range map[string]string{
		"quote":                `live"; DROP SCHEMA live; --`,
		"closing quote":        `live"`,
		"semicolon":            "live;DROP TABLE grants",
		"comma":                "live,public",
		"space":                "live public",
		"empty":                "",
		"dot":                  "live.control",
		"newline":              "live\nx",
		"multi-byte":           "liveé",
		"pg_temp injection":    "live, pg_temp",
		"leading digit":        "1live",
		"dash":                 "live-1",
		"backslash":            `live\`,
		"nul":                  "live\x00",
		"control suffix quote": `x"_control`,
	} {
		before := recorder.sql

		err := setReplaySearchPath(ctx, db.New(tx), schema)
		if err == nil || !errors.Is(err, errReplaySchema) {
			t.Errorf("%s: setReplaySearchPath(%q) = %v, want errReplaySchema", name, schema, err)
		}

		if recorder.sql != before {
			t.Errorf("%s: a statement ran for the name %q: %q", name, schema, recorder.sql)
		}
	}

	// A plain name of any length is accepted: PostgreSQL cuts a name that is
	// longer than 63 bytes in the same way at each use, as for the search path of
	// the pool, and a store that Open accepts must restore.
	for _, n := range []int{55, 56, 63, 64, 100} {
		name := strings.Repeat("a", n)
		if err := setReplaySearchPath(ctx, db.New(tx), name); err != nil {
			t.Errorf("setReplaySearchPath(%d bytes) = %v, want nil", n, err)
		}
	}
}

// TestReplaySearchPathEndsWithTheTransaction proves that the search path of the
// replay is SET LOCAL: the next transaction on the same connection, after a
// commit and after a rollback, has the default search path of the pool.
func TestReplaySearchPathEndsWithTheTransaction(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s := openKeepLockStore(t, testPostgresURL(t))

	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}

	t.Cleanup(conn.Release)

	want := showSearchPath(ctx, t, conn.Conn())

	for name, end := range map[string]func(pgx.Tx, context.Context) error{
		"commit":   func(tx pgx.Tx, ctx context.Context) error { return tx.Commit(ctx) },
		"rollback": func(tx pgx.Tx, ctx context.Context) error { return tx.Rollback(ctx) },
	} {
		replayTransaction(ctx, t, conn.Conn(), end)

		if got := showSearchPath(ctx, t, conn.Conn()); got != want {
			t.Errorf("search path after the %s = %q, want %q", name, got, want)
		}
	}
}

// replayTransaction sets the replay search path in a transaction on conn,
// checks it inside, and ends the transaction with end: a commit or a rollback.
func replayTransaction(ctx context.Context, t *testing.T, conn *pgx.Conn, end func(pgx.Tx, context.Context) error) {
	t.Helper()

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	if setErr := setReplaySearchPath(ctx, db.New(tx), "replay_probe"); setErr != nil {
		t.Fatalf("setReplaySearchPath: %v", setErr)
	}

	if inside := showSearchPath(ctx, t, tx); !strings.Contains(inside, "replay_probe") {
		t.Fatalf("search path in the transaction = %q, want the replay schema", inside)
	}

	if err = end(tx, ctx); err != nil {
		t.Fatalf("end the transaction: %v", err)
	}
}

// showSearchPath returns the search path that q sees.
func showSearchPath(ctx context.Context, t *testing.T, q rowQuerier) string {
	t.Helper()

	var path string
	if err := q.QueryRow(ctx, "SHOW search_path").Scan(&path); err != nil {
		t.Fatalf("show the search path: %v", err)
	}

	return path
}

// rowQuerier is the part of a connection and of a transaction that reads one row.
type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}
