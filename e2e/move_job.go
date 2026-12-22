//go:build e2e

package e2e

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// sqliteFileScheme is the URL scheme of a SQLite database file.
const sqliteFileScheme = "file"

// StackRef names a Pulumi stack of the scenario namespace: its project, its
// name and its stable ID.
type StackRef struct {
	Project, Name, ID string
}

// MoveJobToStack makes the stored job id a job of the Pulumi stack stack, with
// direct SQL in the database of the in-process server. It changes the unit of
// the spec in the body and the unit_id column, and nothing else. The
// namespace of the job stays.
//
// The server starts no job of a Pulumi stack: no runner runs the Pulumi CLI
// yet. The tests of the job token on the Pulumi Cloud-compatible API start a
// plan job of a workspace and move it to a stack with this helper, before a
// runner claims the job.
func (e *Env) MoveJobToStack(ctx context.Context, tb testing.TB, id string, stack StackRef) {
	tb.Helper()

	switch e.store {
	case StoreSQLite:
		e.moveSQLiteJob(ctx, tb, id, stack)
	case StorePostgres:
		e.movePostgresJob(ctx, tb, id, stack)
	default:
		tb.Fatalf("unknown store: %s", e.store)
	}
}

// moveSQLiteJob is MoveJobToStack on SQLite.
func (e *Env) moveSQLiteJob(ctx context.Context, tb testing.TB, id string, stack StackRef) {
	tb.Helper()

	query := url.Values{}
	query.Add("_pragma", "busy_timeout(10000)")

	u := url.URL{Scheme: sqliteFileScheme, Path: strings.TrimPrefix(e.dbURL, "sqlite:"), RawQuery: query.Encode()}

	conn, err := sql.Open("sqlite3", u.String())
	if err != nil {
		tb.Fatalf("open the database: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			tb.Errorf("close the database: %v", closeErr)
		}
	}()

	var stored string

	err = conn.QueryRowContext(ctx, `SELECT body FROM jobs WHERE id = ?`, id).Scan(&stored)
	if err != nil {
		tb.Fatalf("read job %s: %v", id, err)
	}

	moved := movedJobBody(tb, stored, stack)

	_, err = conn.ExecContext(ctx, `UPDATE jobs SET body = ?, unit_id = ? WHERE id = ?`, moved, stack.ID, id)
	if err != nil {
		tb.Fatalf("move job %s: %v", id, err)
	}
}

// movePostgresJob is MoveJobToStack on PostgreSQL.
func (e *Env) movePostgresJob(ctx context.Context, tb testing.TB, id string, stack StackRef) {
	tb.Helper()

	conn, err := pgx.Connect(ctx, e.dbURL)
	if err != nil {
		tb.Fatalf("connect to the database: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(ctx); closeErr != nil {
			tb.Errorf("close the database: %v", closeErr)
		}
	}()

	var stored string

	err = conn.QueryRow(ctx, `SELECT body FROM jobs WHERE id = $1`, id).Scan(&stored)
	if err != nil {
		tb.Fatalf("read job %s: %v", id, err)
	}

	moved := movedJobBody(tb, stored, stack)

	_, err = conn.Exec(ctx, `UPDATE jobs SET body = $1, unit_id = $2 WHERE id = $3`, moved, stack.ID, id)
	if err != nil {
		tb.Fatalf("move job %s: %v", id, err)
	}
}

// movedJobBody returns the stored job body with the unit of its spec set to
// the Pulumi stack stack. The namespace of the unit stays.
func movedJobBody(tb testing.TB, stored string, stack StackRef) string {
	tb.Helper()

	// UseNumber keeps each number as the body wrote it, for example the
	// timeouts of the steps in nanoseconds.
	dec := json.NewDecoder(strings.NewReader(stored))
	dec.UseNumber()

	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		tb.Fatalf("decode the job body: %v", err)
	}

	spec, ok := doc["spec"].(map[string]any)
	if !ok {
		tb.Fatal("the job body has no spec")
	}

	unit, ok := spec["unit"].(map[string]any)
	if !ok {
		tb.Fatal("the spec of the job body has no unit")
	}

	unit["tool"] = ToolPulumi
	unit["name"] = stack.Project + "/" + stack.Name
	unit["unitID"] = stack.ID

	out, err := json.Marshal(doc)
	if err != nil {
		tb.Fatalf("encode the job body: %v", err)
	}

	return string(out)
}
