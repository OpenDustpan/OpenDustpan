//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// TestMaintenanceNamesChangingJobs proves the rule of maintenance mode for a
// job that a runner holds, on each store: an apply stops an enter and a restore
// without force, and each answer names the job and the ways out. An enter with
// force goes on, and its answer and the audit log name the job. A plan does not
// stop an enter.
func TestMaintenanceNamesChangingJobs(t *testing.T) {
	t.Parallel()

	for _, store := range databasesUnderTest(t) {
		t.Run("apply/"+string(store), func(t *testing.T) {
			t.Parallel()

			maintenanceWithAnApply(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
		})
		t.Run("plan/"+string(store), func(t *testing.T) {
			t.Parallel()

			env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)
			claimAPhase(t, env)

			if status, _, body := enterMaintenance(t.Context(), t, env, ""); status != http.StatusOK {
				t.Fatalf("enter while a plan runs = %d (%s), want 200", status, body)
			}

			leaveMaintenance(t.Context(), t, env)
			env.NoteStep(t, "maintenance mode during a plan", "the enter without force went on")
		})
	}
}

// maintenanceWithAnApply checks the enter and the restore while a runner holds
// an apply phase.
func maintenanceWithAnApply(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	backupID := ""

	if !env.InProcess() {
		backupID = runBackupCommand(ctx, t, env)
	}

	// This server refuses new apply claims while their prerequisites are
	// missing. Model an existing apply by changing the stored phase after
	// the runner has claimed a plan. The runner keeps its live lease.
	c := claimAPhase(t, env)
	env.ChangeToApplyPhase(ctx, t, c.job)
	name := "job " + c.job + " of opentofu:" + e2e.Namespace + "/" + jobsUnit + " (phase apply)"

	status, _, body := enterMaintenance(ctx, t, env, "")
	if status != http.StatusConflict || !strings.Contains(body, name) ||
		!strings.Contains(body, "wait until each job ends, or cancel it") {
		t.Fatalf("enter while an apply runs = %d (%s), want 409 that names %q and the ways out", status, body, name)
	}

	env.NoteStep(t, "maintenance mode refused during an apply", "the answer names the job and the ways out")

	if backupID != "" {
		runRestoreRefused(ctx, t, env, backupID, name)
		runRestoreRefused(ctx, t, env, backupID, "Use --force only when you accept that a job can lose its result")
		env.NoteStep(t, "restore refused during an apply", "the command names the job and the ways out")
	}

	status, _, body = enterMaintenance(ctx, t, env, `{"force":true}`)

	var doc struct {
		JobsLeft []string `json:"jobsLeft"`
	}

	if err := json.Unmarshal([]byte(body), &doc); err != nil || status != http.StatusOK ||
		!slices.Equal(doc.JobsLeft, []string{name}) {
		t.Fatalf("enter with force = %d, %v (%s), want 200 with the job %q", status, err, body, name)
	}

	leaveMaintenance(ctx, t, env)

	wantForcedEnterInTheLog(t, env, name)
	env.NoteStep(t, "maintenance mode with force during an apply", "the answer and the audit log name the job")
}

// wantForcedEnterInTheLog fails unless the audit log of the installation holds
// a forced enter that names job.
func wantForcedEnterInTheLog(t *testing.T, env *e2e.Env, job string) {
	t.Helper()

	status, body, err := env.APIStatus(
		t.Context(), http.MethodGet, "/api/audit/entries?organization=@server&pageSize=200", "",
	)
	if err != nil || status != http.StatusOK {
		t.Fatalf("audit log = %d, %v: %s, want 200", status, err, body)
	}

	if !strings.Contains(body, "maintenance mode started with force") || !strings.Contains(body, job) {
		t.Fatalf("audit log = %s, want the forced enter with the job %q", body, job)
	}
}
