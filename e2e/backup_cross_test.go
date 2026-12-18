//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
)

// TestBackupCrossDialect proves that a portable backup restores into the other
// database (ADR 42, decisions 8 and 9): a backup of SQLite restores into
// PostgreSQL, and a backup of PostgreSQL restores into SQLite. Both CLIs read
// the same state after the restore, the Pulumi secret decrypts, and the history
// is complete, as the exit state checks prove on each side.
func TestBackupCrossDialect(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		// OpenTofu must trust the test server's certificate, and Go honors
		// SSL_CERT_FILE only on Linux; elsewhere it uses the system store.
		t.Skipf("the cross-dialect restore test needs Linux, not %s", runtime.GOOS)
	}

	if !e2e.UseBinaryServer() {
		t.Skip("needs E2E_SERVER=binary")
	}

	if e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the cross-dialect restore test")
	}

	fetcher := sharedFetcher(t)

	pulumiVersions := e2e.Pulumi().Versions()
	tofuVersions := e2e.OpenTofu().Versions()

	if len(pulumiVersions) == 0 || len(tofuVersions) == 0 {
		t.Fatal("each tool needs at least one version in its matrix")
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	pulumiCLIs := installBackupCLIs(installCtx, t, fetcher, e2e.Pulumi(), pulumiVersions)
	tofuCLIs := installBackupCLIs(installCtx, t, fetcher, e2e.OpenTofu(), tofuVersions)

	directions := []struct {
		name     string
		from, to e2e.Store
	}{
		{name: "sqlite to postgres", from: e2e.StoreSQLite, to: e2e.StorePostgres},
		{name: "postgres to sqlite", from: e2e.StorePostgres, to: e2e.StoreSQLite},
	}

	for _, p := range pairBackupCLIs(pulumiCLIs, tofuCLIs) {
		for _, dir := range directions {
			t.Run(dir.name+" "+p.name, func(t *testing.T) {
				t.Parallel()
				runBackupCrossDialect(t, p, dir.from, dir.to)
			})
		}
	}
}

// runBackupCrossDialect backs up a server on from, copies the backup into the
// target of a server on to, restores it there, and proves the exit state of the
// source is the state of the destination. The destination then backs itself up,
// and that backup checks as complete.
func runBackupCrossDialect(t *testing.T, tools backupPair, from, to e2e.Store) {
	t.Helper()

	ctx := t.Context()

	source := e2e.NewEnv(ctx, t, tools.pulumi, from)
	writeExitTestState(ctx, t, source, tools.pulumi, tools.tofu)
	before := captureExitState(ctx, t, source, tools, "before cross backup")

	id := runBackupCommand(ctx, t, source)
	runBackupCheck(ctx, t, source, id)

	dest := e2e.NewEnv(ctx, t, tools.pulumi, to)
	copyBackupTree(t, source.BackupTargetDir(t), dest.BackupTargetDir(t))
	copyStackConfig(t, source.ProjectDir(), dest.ProjectDir())

	runRestoreCommand(ctx, t, dest, id)
	dest.NoteStep(t, "restore across dialects", "restored "+id+" from "+string(from)+" into "+string(to))

	selectRestoredState(ctx, t, dest, tools)

	restored := captureExitState(ctx, t, dest, tools, "after cross restore")
	checkExitStateMatches(t, before, restored)

	again := runBackupCommand(ctx, t, dest)
	runBackupCheck(ctx, t, dest, again)
}

// selectRestoredState logs the Pulumi CLI in to the destination, selects the
// restored stack, and initializes the OpenTofu configuration against it. The
// destination is a fresh environment, so it holds none of the workspace state
// that writeExitTestState leaves on the source.
func selectRestoredState(ctx context.Context, t *testing.T, env *e2e.Env, tools backupPair) {
	t.Helper()

	env.SetCLI(tools.pulumi)

	qualified := fmt.Sprintf("%s/%s/%s", e2e.Namespace, e2e.Project, stackName)

	for _, s := range []e2e.StepSpec{
		step("login", contains(env.URL), "login"),
		step("stack select", nil, "stack", "select", qualified),
	} {
		env.Step(ctx, t, s)
	}

	env.SetCLI(tools.tofu)

	env.Step(ctx, t, step("init", nil, "init", "-input=false", "-no-color"))
}

// copyBackupTree copies every object of the backup target src into dst, so the
// destination server reads the backup from its own target. Keys map to paths in
// the directory store, so copying the tree copies the keys.
func copyBackupTree(t *testing.T, src, dst string) {
	t.Helper()

	err := filepath.WalkDir(src, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		rel, relErr := filepath.Rel(src, path)
		if relErr != nil {
			return fmt.Errorf("relative path of %s: %w", path, relErr)
		}

		target := filepath.Join(dst, rel)

		if entry.IsDir() {
			return os.MkdirAll(target, 0o750)
		}

		return copyFile(path, target)
	})
	if err != nil {
		t.Fatalf("copy the backup from %s into %s: %v", src, dst, err)
	}
}

// copyStackConfig copies the stack configuration files of the project in src
// into the project in dst. The Pulumi CLI keeps the configuration of each stack
// in Pulumi.<stack>.yaml next to Pulumi.yaml, outside the server, so a restore
// alone does not move it. The encrypted values decrypt with the secret keys that
// the backup restores.
func copyStackConfig(t *testing.T, src, dst string) {
	t.Helper()

	names, err := filepath.Glob(filepath.Join(src, "Pulumi.*.yaml"))
	if err != nil {
		t.Fatalf("list stack configuration in %s: %v", src, err)
	}

	for _, name := range names {
		if filepath.Base(name) == "Pulumi.yaml" {
			continue
		}

		if copyErr := copyFile(name, filepath.Join(dst, filepath.Base(name))); copyErr != nil {
			t.Fatalf("copy stack configuration %s: %v", name, copyErr)
		}
	}
}

// copyFile copies one file, creating its parent directory.
func copyFile(src, dst string) error {
	in, err := os.Open(src) //nolint:gosec // The test copies the backup it wrote.
	if err != nil {
		return fmt.Errorf("open %s: %w", src, err)
	}

	defer func() {
		if closeErr := in.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	if mkErr := os.MkdirAll(filepath.Dir(dst), 0o750); mkErr != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(dst), mkErr)
	}

	out, err := os.Create(dst) //nolint:gosec // The test writes into its own backup target.
	if err != nil {
		return fmt.Errorf("create %s: %w", dst, err)
	}

	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()

	return errors.Join(copyErr, closeErr)
}

// TestRestoreRefusesChangedHousekeepingPrincipal drives the production server
// with its bootstrap administrator. The backup has valid checksums.
func TestRestoreRefusesChangedHousekeepingPrincipal(t *testing.T) {
	t.Parallel()
	t.Cleanup(http.DefaultClient.CloseIdleConnections)
	ctx := t.Context()
	bin := e2e.BuildBinaryWithVersion(ctx, t, t.TempDir(), "")
	dir := t.TempDir()
	server := startProduction(t, bin, dir, filepath.Join(t.TempDir(), "backups"))
	defer server.stop(t)

	path := filepath.Join(dir, "serve.db")
	const change = "UPDATE principals SET subject = ? WHERE id = 'prn-housekeeping-history-retention'"
	execServerSQLite(ctx, t, path, change, "untrusted-subject")
	out, err := runBinary(t, bin, "backup", "--server", server.url)
	if err != nil {
		t.Fatal("backup failed")
	}
	backupID := backupIDOf(t, out)
	execServerSQLite(ctx, t, path, change, "housekeeping:history-retention")

	id := startRestore(t, server, backupID)
	waitHousekeepingRefusal(t, server, id, backupID)
	conn := openServerSQLite(t, path)
	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
	}()
	var subject string
	const read = "SELECT subject FROM principals WHERE id = 'prn-housekeeping-history-retention'"
	err = conn.QueryRowContext(ctx, read).Scan(&subject)
	if err != nil || subject != "housekeeping:history-retention" {
		t.Fatal("restore changed the live principal")
	}
}

// The worker appends the failure entry after it records the terminal state.
func waitHousekeepingRefusal(t *testing.T, server *productionServer, id, backupID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	poll := time.NewTicker(100 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			t.Fatal("no restore refusal and audit entry")
		case <-poll.C:
		}
		if housekeepingRestoreFailed(t, server, id, backupID) && hasHousekeepingRefusal(t, server, id, backupID) {
			return
		}
	}
}

func housekeepingRestoreFailed(t *testing.T, server *productionServer, id, backupID string) bool {
	t.Helper()

	status, body := get(t, server.url, "/api/dustpan/v1/restores/"+id)
	var doc struct {
		ID          string          `json:"id"`
		BackupID    string          `json:"backupID"`
		Manifest    json.RawMessage `json:"manifest"`
		State       string          `json:"state"`
		Error       string          `json:"error"`
		PreBackupID string          `json:"preBackupID"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &doc) != nil {
		t.Fatal("cannot read restore")
	}
	if doc.State == "checking" {
		return false
	}
	if doc.ID != id || doc.BackupID != backupID || doc.Manifest != nil || doc.PreBackupID != "" {
		t.Fatal("unexpected restore metadata")
	}
	if doc.State != "failed" || doc.Error != "backup data is corrupt" ||
		strings.Contains(body, "untrusted-subject") {
		t.Fatal("expected a corrupt backup before the pre-restore backup")
	}
	return true
}

func hasHousekeepingRefusal(t *testing.T, server *productionServer, id, backupID string) bool {
	t.Helper()
	status, body := get(t, server.url, "/api/audit/entries?organization=@server")
	var page struct {
		Entries []auditListItem `json:"entries"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &page) != nil ||
		strings.Contains(body, "untrusted-subject") {
		t.Fatal("invalid server audit response")
	}
	return checkHousekeepingAudit(t, page.Entries, id, backupID)
}

func checkHousekeepingAudit(t *testing.T, entries []auditListItem, id, backupID string) bool {
	t.Helper()

	prefix := "restore " + id + " of backup " + backupID
	want := prefix + " failed before the swap. The live state, history and access tables did not change."
	requests, count := 0, 0
	for i := range entries {
		entry := &entries[i]
		if entry.Action != "server:restore" || !strings.Contains(entry.Object, id) {
			continue
		}
		if entry.Outcome == "success" &&
			strings.HasPrefix(entry.Object, prefix+" requested (the caller holds server:restore-access)") {
			requests++
			continue
		}
		if entry.Outcome != "failure" || entry.Object != want {
			t.Fatal("unexpected restore audit entry")
		}
		count++
	}
	if requests != 1 || count > 1 {
		t.Fatal("expected one request and at most one restore refusal")
	}
	return count == 1
}
