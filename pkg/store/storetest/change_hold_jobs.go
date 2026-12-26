package storetest

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// planJob is the job that lockTestWorkspace gives to the lock of the holder "plan".
const planJob = "job-plan"

// storedJob is the row of a job, as a check of the phase of the job reads it.
type storedJob struct {
	id      string
	state   string
	changes bool
	// elsewhere is true for a job of another unit.
	elsewhere bool
}

// statement returns the statement that stores the row of j.
func (j storedJob) statement(w workspace.Workspace) string {
	unit := w.ID.String()
	if j.elsewhere {
		unit = "ws-other"
	}

	return fmt.Sprintf(
		"INSERT INTO jobs (id, namespace_id, unit_id, seq, state, wait, current_phase, current_changes, "+
			"current_operation, idempotency_key, version, body, created_at_ms, updated_at_ms) VALUES "+
			"('%s', '%s', '%s', 1, '%s', '', 0, %t, '', '%s', 1, '{}', 1, 1)",
		j.id,
		w.NamespaceID,
		unit,
		j.state,
		j.changes,
		j.id,
	)
}

// liveHoldStatements returns the statements that store a hold of the job jobID
// that runs now under the claim token.
func liveHoldStatements(unitID, jobID, emptyBytes string, token int) []string {
	const farFuture = 9_000_000_000_000

	return []string{
		fmt.Sprintf("INSERT INTO durable_operations (id, start_key, kind, input, version, state, attempt, last_error, "+
			"claim_owner, claim_token, claim_expires_at_ms, cancel_requested, not_before_ms, created_at_ms, updated_at_ms) "+
			"VALUES ('op-lost', 'op-lost', 'job', %s, 1, 'running', 1, '', 'runner', %d, %d, false, 1, 1, 1)",
			emptyBytes, token, farFuture),
		fmt.Sprintf(holdRow("NULL", "''", "NULL", "'', '', ''"), unitID, jobID),
	}
}

// testHoldOfJobs proves which locks and which state writes of a job a hold lets
// through. The phase comes from the stored job.
func testHoldOfJobs(t *testing.T, newWorld ChangeHoldFactory) {
	t.Helper()

	for _, tc := range []struct {
		want error
		name string
		job  storedJob
	}{
		{nil, "a job that plans", storedJob{planJob, "running", false, false}},
		{changehold.ErrHeld, "a job that changes", storedJob{planJob, "running", true, false}},
		{changehold.ErrHeld, "a plan that does not run", storedJob{planJob, "succeeded", false, false}},
		{changehold.ErrHeld, "a plan of another unit", storedJob{planJob, "running", false, true}},
		{changehold.ErrHeld, "an unknown job", storedJob{"job-other", "running", false, false}},
	} {
		t.Run("lock of "+tc.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			ns, ws := holdWorkspace(t, w)
			w.Exec(t, tc.job.statement(ws))
			w.Exec(t, OpenHoldStatement(ws.ID.String()))

			ws.Lock = workspace.Lock{
				LockedAt: now(), ID: "lock-1", Holder: "ci", Reason: "plan", TokenID: "tok-1", JobID: planJob,
			}
			ws.UpdatedAt = now().Add(time.Hour)
			ws.Revision++

			if err := w.Workspaces.SaveWorkspace(t.Context(), ws, ns.Fence()); !errors.Is(err, tc.want) {
				t.Fatalf("lock = %v, want %v", err, tc.want)
			}
		})
	}

	for _, tc := range []struct {
		want  error
		name  string
		job   string
		token int
	}{
		{nil, "the job of the hold", planJob, 1},
		{changehold.ErrHeld, "another job", lostJob, 1},
		{changehold.ErrHeld, "the job of the hold after a takeover", planJob, 2},
	} {
		t.Run("live hold and a lock of "+tc.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			ns, ws := holdWorkspace(t, w)

			for _, statement := range liveHoldStatements(ws.ID.String(), tc.job, w.EmptyBytes, tc.token) {
				w.Exec(t, statement)
			}

			ws.Lock = workspace.Lock{
				LockedAt: now(), ID: "lock-1", Holder: "ci", Reason: "apply", TokenID: "tok-1", JobID: planJob,
			}
			ws.UpdatedAt = now().Add(time.Hour)
			ws.Revision++

			if err := w.Workspaces.SaveWorkspace(t.Context(), ws, ns.Fence()); !errors.Is(err, tc.want) {
				t.Fatalf("lock = %v, want %v", err, tc.want)
			}
		})
	}

	testStateOfPlan(t, newWorld)
}

// testStateOfPlan proves that the lock of a plan writes no state while a hold of
// another job stands, and that the late write of a job under its lock goes on.
func testStateOfPlan(t *testing.T, newWorld ChangeHoldFactory) {
	t.Helper()

	for _, tc := range []struct {
		want    error
		name    string
		holder  string
		changes bool
	}{
		{changehold.ErrHeld, "a plan under the hold of another job", lostJob, false},
		{nil, "a change under the hold of another job", lostJob, true},
		{nil, "the job of the hold", planJob, false},
	} {
		for _, finalize := range []bool{false, true} {
			t.Run(fmt.Sprintf("state write of %s/finalize %t", tc.name, finalize), func(t *testing.T) {
				t.Parallel()

				w := newWorld(t)
				ns, ws := holdWorkspace(t, w)
				ws = lockTestWorkspace(t, w.Workspaces, ns, ws, "plan")
				w.Exec(t, storedJob{planJob, "running", tc.changes, false}.statement(ws))

				sv := newPendingVersion(t, ws, ws.Lock.ID, stateInput("l1", "v1", 1))
				hold := OpenHoldOfJobStatement(ws.ID.String(), tc.holder)

				var err error

				if finalize {
					createPendingVersion(t, w.Workspaces, ns, sv)
					w.Exec(t, hold)
					err = finalizeRecorded(t, w.Workspaces, ns.Fence(), finalizedVersion(sv, now(), "v1"))
				} else {
					w.Exec(t, hold)
					err = w.Workspaces.CreateStateVersion(t.Context(), sv, ns.Fence(), generousPendingCap)
				}

				if !errors.Is(err, tc.want) {
					t.Fatalf("state write = %v, want %v", err, tc.want)
				}
			})
		}
	}
}
