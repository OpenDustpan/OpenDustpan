//go:build e2e

package e2e

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/pkg/job"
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

	e.editStoredJob(ctx, tb, id, jobEdit{
		unitID: stack.ID,
		body:   func(stored string) string { return movedJobBody(tb, stored, stack) },
	})
}

// jobEdit is a change of a stored job: the new unit ID, or "" to keep it, and
// the function that returns the new body from the stored one.
type jobEdit struct {
	unitID string
	body   func(stored string) string
}

// editStoredJob changes the stored job id with direct SQL in the database of
// the server.
func (e *Env) editStoredJob(ctx context.Context, tb testing.TB, id string, edit jobEdit) {
	tb.Helper()

	switch e.store {
	case StoreSQLite:
		e.editSQLiteJob(ctx, tb, id, edit)
	case StorePostgres:
		e.editPostgresJob(ctx, tb, id, edit)
	default:
		tb.Fatalf("unknown store: %s", e.store)
	}
}

// openSQLite opens the SQLite database of the server. The end of the test
// closes it.
func (e *Env) openSQLite(tb testing.TB) *sql.DB {
	tb.Helper()

	query := url.Values{}
	query.Add("_pragma", "busy_timeout(10000)")

	u := url.URL{Scheme: sqliteFileScheme, Path: strings.TrimPrefix(e.dbURL, "sqlite:"), RawQuery: query.Encode()}

	conn, err := sql.Open("sqlite3", u.String())
	if err != nil {
		tb.Fatalf("open the database: %v", err)
	}

	tb.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			tb.Errorf("close the database: %v", closeErr)
		}
	})

	return conn
}

// editSQLiteJob is editStoredJob on SQLite.
func (e *Env) editSQLiteJob(ctx context.Context, tb testing.TB, id string, edit jobEdit) {
	tb.Helper()

	conn := e.openSQLite(tb)

	var stored string

	err := conn.QueryRowContext(ctx, `SELECT body FROM jobs WHERE id = ?`, id).Scan(&stored)
	if err != nil {
		tb.Fatalf("read job %s: %v", id, err)
	}

	body := edit.body(stored)

	_, err = conn.ExecContext(ctx,
		`UPDATE jobs SET body = ?, unit_id = COALESCE(NULLIF(?, ''), unit_id) WHERE id = ?`, body, edit.unitID, id)
	if err != nil {
		tb.Fatalf("change job %s: %v", id, err)
	}
}

// openPostgres connects to the PostgreSQL database of the server. The end of
// the test closes the connection.
func (e *Env) openPostgres(ctx context.Context, tb testing.TB) *pgx.Conn {
	tb.Helper()

	conn, err := pgx.Connect(ctx, e.dbURL)
	if err != nil {
		tb.Fatalf("connect to the database: %v", err)
	}

	tb.Cleanup(func() {
		if closeErr := conn.Close(context.WithoutCancel(ctx)); closeErr != nil {
			tb.Errorf("close the database: %v", closeErr)
		}
	})

	return conn
}

// editPostgresJob is editStoredJob on PostgreSQL.
func (e *Env) editPostgresJob(ctx context.Context, tb testing.TB, id string, edit jobEdit) {
	tb.Helper()

	conn := e.openPostgres(ctx, tb)

	var stored string

	err := conn.QueryRow(ctx, `SELECT body FROM jobs WHERE id = $1`, id).Scan(&stored)
	if err != nil {
		tb.Fatalf("read job %s: %v", id, err)
	}

	body := edit.body(stored)

	_, err = conn.Exec(ctx,
		`UPDATE jobs SET body = $1, unit_id = COALESCE(NULLIF($2, ''), unit_id) WHERE id = $3`, body, edit.unitID, id)
	if err != nil {
		tb.Fatalf("change job %s: %v", id, err)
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

// AddApplyPhaseToJob makes the stored plan job id an apply job: it adds an apply
// phase after the plan phase, with direct SQL in the database of the server. The
// job stays in its plan phase, so it keeps its stored plan and writes no state.
// Only a job with an apply phase registers a claim, and the claim names the plan
// of the plan phase.
//
// The server starts only plan jobs on a runner. A test of a claim of a job that
// plans and then applies calls this helper before the claim.
func (e *Env) AddApplyPhaseToJob(ctx context.Context, tb testing.TB, id string) {
	tb.Helper()

	const phase = `{"kind":"apply"}`

	var (
		changed int64
		err     error
	)

	switch e.store {
	case StoreSQLite:
		var res sql.Result

		res, err = e.openSQLite(tb).ExecContext(ctx,
			`UPDATE jobs SET body = json_set(body, '$.phases[#]', json(?), '$.spec.operation', ?)
WHERE id = ? AND json_array_length(body, '$.phases') = 1 AND json_extract(body, '$.phases[0].kind') = 'plan'`,
			phase, string(job.OperationApply), id)
		if err == nil {
			changed, err = res.RowsAffected()
		}
	case StorePostgres:
		var tag pgconn.CommandTag

		tag, err = e.openPostgres(ctx, tb).Exec(ctx,
			`UPDATE jobs SET body = jsonb_set(
	jsonb_set(body::jsonb, '{phases}', (body::jsonb -> 'phases') || jsonb_build_array($1::text::jsonb)),
	'{spec,operation}', to_jsonb($2::text))::text
WHERE id = $3 AND jsonb_array_length(body::jsonb -> 'phases') = 1 AND body::jsonb #>> '{phases,0,kind}' = 'plan'`,
			phase, string(job.OperationApply), id)
		changed = tag.RowsAffected()
	default:
		tb.Fatalf("unknown store: %s", e.store)
	}

	if err != nil || changed != 1 {
		tb.Fatalf("add an apply phase to job %s: %d rows, %v", id, changed, err)
	}
}

// PassApplyOfJob makes the stored job id a refresh job in its apply phase, with
// direct SQL in the database of the in-process server. It changes the operation
// of the spec, the kind of the first phase and the phase of each plan step in the
// body, and marks the steps as steps that can change resources: a success of an
// apply phase needs such a step. The job then has this one phase, so the phase of
// AddApplyPhaseToJob goes away. It changes nothing else. The column
// current_changes keeps the value of the plan, so two jobs of one unit can be in
// this state at the same time.
//
// The server starts plan jobs only on a runner, and a job token writes state
// only after its job passed the apply decision. A test of a state write with a
// job token starts a plan job, gets the token and then calls this helper.
func (e *Env) PassApplyOfJob(ctx context.Context, tb testing.TB, id string) {
	tb.Helper()

	e.moveJobPhase(ctx, tb, id, phaseMove{operation: job.OperationRefresh, from: job.PhasePlan, to: job.PhaseApply})
}

// PassDestroyOfJob is PassApplyOfJob for a destroy job. The server starts no destroy
// job for a runner yet, because no launcher reads the plan of an apply phase.
func (e *Env) PassDestroyOfJob(ctx context.Context, tb testing.TB, id string) {
	tb.Helper()

	e.moveJobPhase(ctx, tb, id, phaseMove{operation: job.OperationDestroy, from: job.PhasePlan, to: job.PhaseApply})
}

// ReturnToPlanOfJob undoes PassApplyOfJob. The claim of the job names the plan of
// its plan phase, and the server refuses the end of an apply phase whose claim
// names another plan. A job that PassApplyOfJob changed has no plan phase, so a
// test calls this helper before it ends the phase.
func (e *Env) ReturnToPlanOfJob(ctx context.Context, tb testing.TB, id string) {
	tb.Helper()

	e.moveJobPhase(ctx, tb, id, phaseMove{operation: job.OperationPlan, from: job.PhaseApply, to: job.PhasePlan})
}

// phaseMove is the operation and the kind of the first phase that a stored job
// gets, and the kind that the phase has before. The steps move with the phase.
type phaseMove struct {
	operation job.Operation
	from      job.PhaseKind
	to        job.PhaseKind
}

// stepPhase is the phase of a step in the body of a job whose first phase has the
// kind kind. The text colon stands between a key and its value: a body that
// PostgreSQL normalized has a space after the colon.
func stepPhase(colon string, kind job.PhaseKind) string {
	return fmt.Sprintf(`"phase"%s%q`, colon, string(kind))
}

// stepChanges is the mark of the steps of a phase of the kind kind: only the steps
// of an apply phase can change resources.
func stepChanges(colon string, kind job.PhaseKind) string {
	return fmt.Sprintf(`"changesResources"%s%t`, colon, kind == job.PhaseApply)
}

// moveJobPhase makes the change m in the stored job id, and removes the phase that
// AddApplyPhaseToJob added.
func (e *Env) moveJobPhase(ctx context.Context, tb testing.TB, id string, m phaseMove) {
	tb.Helper()

	var (
		changed int64
		err     error
	)

	switch e.store {
	case StoreSQLite:
		changed, err = e.moveSQLitePhase(ctx, tb, id, m)
	case StorePostgres:
		changed, err = e.movePostgresPhase(ctx, tb, id, m)
	default:
		tb.Fatalf("unknown store: %s", e.store)
	}

	if err != nil || changed != 1 {
		tb.Fatalf("change the phase of job %s from %s to %s: %d rows, %v", id, m.from, m.to, changed, err)
	}
}

// moveSQLitePhase is moveJobPhase on SQLite.
func (e *Env) moveSQLitePhase(ctx context.Context, tb testing.TB, id string, m phaseMove) (int64, error) {
	tb.Helper()

	query := url.Values{}
	query.Add("_pragma", "busy_timeout(10000)")

	u := url.URL{Scheme: sqliteFileScheme, Path: strings.TrimPrefix(e.dbURL, "sqlite:"), RawQuery: query.Encode()}

	conn, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return 0, fmt.Errorf("open the database: %w", err)
	}

	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			tb.Errorf("close the database: %v", closeErr)
		}
	}()

	res, err := conn.ExecContext(ctx,
		`UPDATE jobs SET body = json_set(json_remove(replace(replace(body, ?, ?), ?, ?), '$.phases[1]'),
	'$.spec.operation', ?, '$.phases[0].kind', ?)
WHERE id = ? AND json_extract(body, '$.phases[0].kind') = ?`,
		stepPhase(":", m.from), stepPhase(":", m.to), stepChanges(":", m.from), stepChanges(":", m.to),
		string(m.operation), string(m.to), id, string(m.from))
	if err != nil {
		return 0, fmt.Errorf("update the job: %w", err)
	}

	changed, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count the updated jobs: %w", err)
	}

	return changed, nil
}

// movePostgresPhase is moveJobPhase on PostgreSQL.
func (e *Env) movePostgresPhase(ctx context.Context, tb testing.TB, id string, m phaseMove) (int64, error) {
	tb.Helper()

	conn, err := pgx.Connect(ctx, e.dbURL)
	if err != nil {
		return 0, fmt.Errorf("connect to the database: %w", err)
	}

	defer func() {
		if closeErr := conn.Close(ctx); closeErr != nil {
			tb.Errorf("close the database: %v", closeErr)
		}
	}()

	tag, err := conn.Exec(ctx,
		`UPDATE jobs SET body = jsonb_set(
	jsonb_set(replace(replace(body::jsonb::text, $1::text, $2::text), $3::text, $4::text)::jsonb #- '{phases,1}',
		'{spec,operation}', to_jsonb($5::text)), '{phases,0,kind}', to_jsonb($6::text))::text
WHERE id = $7 AND body::jsonb #>> '{phases,0,kind}' = $8`,
		stepPhase(": ", m.from), stepPhase(": ", m.to), stepChanges(": ", m.from), stepChanges(": ", m.to),
		string(m.operation), string(m.to), id, string(m.from))
	if err != nil {
		return 0, fmt.Errorf("update the job: %w", err)
	}

	return tag.RowsAffected(), nil
}
