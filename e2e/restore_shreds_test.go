//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// shredText is the output of the stack that the test purges.
const shredText = "purged-plain-text-4712"

var stackIDText = regexp.MustCompile(`"(stk-[a-z0-9]+)"`)

// shredRestore is one installation with a job log and a stack that a person
// removes after a backup.
type shredRestore struct {
	env     *e2e.Env
	job     string
	version string
}

// TestRestoreShreds restores a backup after a log redaction and after the purge
// of a stack, for both kinds of restore. Neither the text of the log nor the
// stack may come back, and the answer of the restore counts both.
func TestRestoreShreds(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			restoreShredsScenario(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
		})
	}
}

func restoreShredsScenario(t *testing.T, env *e2e.Env) {
	t.Helper()

	if env.InProcess() {
		t.Skip("needs E2E_SERVER=binary: the restore worker runs in the server binary")
	}

	ctx := t.Context()
	operator := makeOperatorToken(ctx, t, env, "operator")
	run := openLaunchedSession(t, env)
	run.writesTheStep(ctx, t, run.launcher.Assignment.Steps[0].Name, []byte("before "+redactSecret+" after\n"))
	endsThePhase(ctx, t, run)

	r := &shredRestore{env: env, job: run.job, version: currentLogVersion(ctx, t, env, run.job)}
	r.makeStack(t)

	backupID := haStartBackup(ctx, t, env)
	waitBackupSucceeded(ctx, t, env, backupID)

	r.remove(t)
	r.restore(t, operator, backupID)

	// The second kind of restore takes the access tables from the backup too.
	// The first restore brought the stack back and purged it again, so the
	// records are the same.
	read, _ := settingsRead(ctx, t, env, settingsRoute)

	status, body := env.FreshAdminMergePatch(
		ctx, t, settingsRoute, read.Header.Get("ETag"), `{"restore.replace-access-tables":true}`,
	)
	if status != http.StatusOK {
		t.Fatalf("set the kind of the restore = %d %s", status, body)
	}

	r.restore(t, operator, backupID)
}

func (r *shredRestore) call(t *testing.T, method, path, body string, want int) string {
	t.Helper()

	status, answer, err := r.env.APIStatus(t.Context(), method, path, body)
	if err != nil || status != want {
		t.Fatalf("%s %s = %d, %v: %s; want %d", method, path, status, err, answer, want)
	}

	return answer
}

func shredStackPath() string { return "/api/stacks/" + e2e.Namespace + "/shred/gone" }

func (r *shredRestore) makeStack(t *testing.T) {
	t.Helper()

	r.call(t, http.MethodPost, "/api/stacks/"+e2e.Namespace+"/shred", `{"stackName":"gone"}`, http.StatusOK)
	r.call(t, http.MethodPost, shredStackPath()+"/import", `{"version":3,"deployment":{"manifest":`+
		`{"time":"2026-12-22T00:00:00Z","magic":"","version":""},"resources":[{`+
		`"urn":"urn:pulumi:gone::shred::pulumi:pulumi:Stack::shred-gone","type":"pulumi:pulumi:Stack",`+
		`"custom":false,"outputs":{"text":"`+shredText+`"}}]}}`, http.StatusOK)

	// The call makes a data key of the stack, which the purge deletes. The key
	// check of the restore opens a data key of the backup.
	r.call(t, http.MethodPost, shredStackPath()+"/encrypt", `{"plaintext":"dGV4dA=="}`, http.StatusOK)

	out := r.call(t, http.MethodGet, shredStackPath()+"/export", "", http.StatusOK)
	if !strings.Contains(out, shredText) {
		t.Fatalf("export before the purge = %s, want the text", out)
	}
}

// remove redacts the log, and deletes and purges the stack.
func (r *shredRestore) remove(t *testing.T) {
	t.Helper()

	ctx := t.Context()
	r.call(t, http.MethodPost, jobPath(e2e.Namespace, r.job)+"/log-redactions", redactRequest(r.version), http.StatusOK)
	r.call(t, http.MethodDelete, shredStackPath()+"?force=true", "", http.StatusNoContent)

	units, err := listDeletedUnits(ctx, r.env, unitTarget{org: e2e.Namespace, tool: "pulumi", id: ""}, "")
	if err != nil {
		t.Fatalf("list the deleted units: %v", err)
	}

	raw, err := json.Marshal(units)
	if err != nil {
		t.Fatalf("encode the deleted units: %v", err)
	}

	ids := stackIDText.FindStringSubmatch(string(raw))
	if ids == nil {
		t.Fatalf("deleted units = %s, want one stack", raw)
	}

	purge := unitTarget{org: e2e.Namespace, tool: "pulumi", id: ids[1]}
	if err := checkPurge(ctx, r.env, purge, http.StatusNoContent); err != nil {
		t.Fatalf("purge the stack: %v", err)
	}
}

// restore restores the backup and checks that the removed content is gone.
func (r *shredRestore) restore(t *testing.T, operator, backupID string) {
	t.Helper()

	ctx := t.Context()
	restoreID := startRestoreAs(ctx, t, r.env, operator, backupID)
	waitRestoreSucceeded(ctx, t, r.env, restoreID)

	status, answer, err := r.env.ServerAPIStatus(ctx, http.MethodGet, "/api/dustpan/v1/restores/"+restoreID, "")
	want := `"shreds":{"purgedUnits":1,"redactedItems":1,"stoppedRecords":0}`

	if err != nil || status != http.StatusOK || !strings.Contains(answer, want) {
		t.Errorf("restore %s = %d, %v: %s; want %s", restoreID, status, err, answer, want)
	}

	r.call(t, http.MethodGet, shredStackPath(), "", http.StatusNotFound)

	// The route answers an empty deployment for a stack with no state.
	out := r.call(t, http.MethodGet, shredStackPath()+"/export", "", http.StatusOK)
	if strings.Contains(out, shredText) {
		t.Errorf("export after the restore = %s, want no text", out)
	}

	status, answer, err = r.env.APIStatus(ctx, http.MethodGet, jobPath(e2e.Namespace, r.job)+"/logs/plan", "")
	if err != nil || strings.Contains(answer, redactSecret) {
		t.Errorf("log after the restore = %d, %v: %s; want no redacted text", status, err, answer)
	}
}
