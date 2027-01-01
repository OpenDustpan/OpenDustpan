//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	iofs "io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
)

// TestFailedBackupIsVisible proves that a person sees why a backup failed: in
// the API, in the metrics and in the audit log. It proves the same for a restore
// that stops at its backup of the live data, and that the next backup succeeds
// when the cause is gone. It runs only with E2E_SERVER=binary, on every store
// under test.
func TestFailedBackupIsVisible(t *testing.T) {
	t.Parallel()

	if !e2e.UseBinaryServer() {
		t.Skip("needs E2E_SERVER=binary: the restore worker runs in the server binary")
	}

	if e2e.UseS3Blobs(t) {
		t.Skip("needs the blob directory: the case breaks the files of the blob store")
	}

	if runtime.GOOS != "linux" {
		// OpenTofu must trust the test server's certificate, and Go honors
		// SSL_CERT_FILE only on Linux.
		t.Skipf("the OpenTofu suite needs Linux, not %s", runtime.GOOS)
	}

	cli := installOneVersion(t, e2e.OpenTofu())

	for _, store := range databasesUnderTest(t) {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			failedBackupScenario(t, cli, store)
		})
	}
}

// failedBackupScenario runs the steps of TestFailedBackupIsVisible on store.
func failedBackupScenario(t *testing.T, cli e2e.Install, store e2e.Store) {
	t.Helper()

	ctx := t.Context()
	env := e2e.NewEnv(ctx, t, cli, store)
	env.WriteRemoteProject(t)

	for _, s := range []e2e.StepSpec{
		failStep("remote init", outputContains("No existing workspaces"), "init", "-input=false", "-no-color"),
		step("workspace new prod", nil, "workspace", "new", e2e.RemoteProd, "-no-color"),
		step("remote apply prod", nil, "apply", "-input=false", "-auto-approve", "-no-color"),
	} {
		env.RemoteStep(ctx, t, s)
	}

	earlier := haStartBackup(ctx, t, env)
	waitBackupSucceeded(ctx, t, env, earlier)

	good := metricLine(ctx, t, env, "dustpan_backup_last_success_timestamp_seconds")
	if good == "0" {
		t.Fatal("the metric of the last good backup is 0 after a good backup")
	}

	repair := breakBlobs(t, env.BlobDir(t))

	failed := haStartBackup(ctx, t, env)

	row := waitBackupEnd(ctx, t, env, failed)
	if row.State != "failed" || !strings.Contains(row.Error, remoteProdName) {
		t.Fatalf(
			"backup = %q with %q, want failed with the name of the workspace %s",
			row.State,
			row.Error,
			remoteProdName,
		)
	}

	requireBackupEntry(ctx, t, env, failed)

	repair()

	// The target takes no new file, and it still gives the files of the earlier
	// backup. So only the backup of the live data fails.
	repair = breakTarget(t, env.BackupTargetDir(t))

	restore := endKeptRestore(ctx, t, env, env.TokenA(), `{"backupID":"`+earlier+`"}`)
	if restore.State != "failed" || restore.ErrorCode != "restore.pre-backup-failed" ||
		!strings.HasPrefix(restore.Error, "the restore stopped at its backup of the live data: ") ||
		!strings.HasSuffix(restore.Error, "The live data did not change.") {
		t.Fatalf("restore = %+v, want failed with the step and that the live data did not change", restore)
	}

	for _, cause := range []string{"state-unreadable", "target"} {
		series := `dustpan_backup_failures_total{cause="` + cause + `"}`
		if got := metricLine(ctx, t, env, series); got != "1" {
			t.Errorf("%s = %s, want 1", series, got)
		}
	}

	if got := metricLine(ctx, t, env, "dustpan_backup_last_success_timestamp_seconds"); got != good {
		t.Errorf("time of the last good backup = %s after two failures, want %s", got, good)
	}

	repair()
	waitBackupSucceeded(ctx, t, env, haStartBackup(ctx, t, env))
	readProd(ctx, t, env, "the failed restore")
}

// breakTarget puts a file in the place of the directory of the uploads that run
// in the backup target dir, so that each write fails. The returned function puts
// the directory back.
func breakTarget(t *testing.T, dir string) func() {
	t.Helper()

	uploads, aside := filepath.Join(dir, ".tmp"), filepath.Join(t.TempDir(), "uploads")

	if err := os.Rename(uploads, aside); err != nil {
		t.Fatalf("move the directory of the uploads: %v", err)
	}

	if err := os.WriteFile(uploads, nil, 0o600); err != nil {
		t.Fatalf("break the backup target: %v", err)
	}

	return func() {
		if err := os.Remove(uploads); err != nil {
			t.Fatalf("remove the broken directory: %v", err)
		}

		if err := os.Rename(aside, uploads); err != nil {
			t.Fatalf("put the directory of the uploads back: %v", err)
		}
	}
}

// breakBlobs puts a directory in the place of each file of the blob directory
// dir, so that each read of a blob fails. The returned function puts the files
// back.
func breakBlobs(t *testing.T, dir string) func() {
	t.Helper()

	aside := t.TempDir()

	var files []string

	err := filepath.WalkDir(dir, func(path string, d iofs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, path)
		}

		return err
	})
	if err != nil || len(files) == 0 {
		t.Fatalf("list the blob directory: %d files, %v", len(files), err)
	}

	held := func(i int) string { return filepath.Join(aside, strconv.Itoa(i)) }

	for i, path := range files {
		if err := errors.Join(os.Rename(path, held(i)), os.Mkdir(path, 0o700)); err != nil {
			t.Fatalf("break a blob: %v", err)
		}
	}

	return func() {
		for i, path := range files {
			if err := errors.Join(os.Remove(path), os.Rename(held(i), path)); err != nil {
				t.Fatalf("put a blob back: %v", err)
			}
		}
	}
}

// waitBackupEnd waits for the end of the backup id and returns it.
func waitBackupEnd(ctx context.Context, t *testing.T, env *e2e.Env, id string) backupDoc {
	t.Helper()

	deadline, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		status, body, err := env.ServerAPIStatus(ctx, http.MethodGet, "/api/dustpan/v1/backups/"+id, "")
		if err != nil || status != http.StatusOK {
			t.Fatalf("get backup %s answers %d %v (%s), want 200", id, status, err, body)
		}

		var doc backupDoc
		if err := json.Unmarshal([]byte(body), &doc); err != nil {
			t.Fatalf("decode backup %s: %v", id, err)
		}

		if doc.State != "running" {
			return doc
		}

		select {
		case <-deadline.Done():
			t.Fatalf("backup %s stays in %q", id, doc.State)
		case <-ticker.C:
		}
	}
}

// metricLine returns the value of the series name of the metrics of the server.
func metricLine(ctx context.Context, t *testing.T, env *e2e.Env, name string) string {
	t.Helper()

	status, body, err := env.ServerAPIStatus(ctx, http.MethodGet, "/api/server/metrics", "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("get the metrics answers %d %v, want 200", status, err)
	}

	for line := range strings.SplitSeq(body, "\n") {
		if value, ok := strings.CutPrefix(line, name+" "); ok {
			return value
		}
	}

	t.Fatalf("the metrics have no series %s", name)

	return ""
}

// requireBackupEntry fails unless the audit log of the installation has one
// entry of the failed backup id with its cause.
func requireBackupEntry(ctx context.Context, t *testing.T, env *e2e.Env, id string) {
	t.Helper()

	const path = "/api/audit/entries?organization=@server&pageSize=200"

	status, body, err := env.ServerAPIStatus(ctx, http.MethodGet, path, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("GET %s = %d, %v: %s", path, status, err, body)
	}

	type entry struct {
		Object  string `json:"object"`
		Outcome string `json:"outcome"`
		Reason  string `json:"reason"`
	}

	var doc struct {
		Entries []entry `json:"entries"`
	}

	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode the audit list: %v", err)
	}

	found := 0

	for _, e := range doc.Entries {
		if e.Object == "backup "+id && e.Outcome == "failure" && e.Reason == "cause state-unreadable" {
			found++
		}
	}

	if found != 1 {
		t.Fatalf("audit entries of the failed backup %s = %d, want 1", id, found)
	}
}
