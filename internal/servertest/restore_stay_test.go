package servertest_test

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/servertest"
	"opendustpan.org/opendustpan/internal/stucktest"
	"opendustpan.org/opendustpan/pkg/backup"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

// TestRestoreKeepsAWriteBetweenALeaveAndAnEnter proves with the routes of one
// server that a restore does not replace the live data when maintenance mode
// ended after the enter of the restore, also when somebody entered it again:
// the server accepted a write in between, and the backup before the restore
// does not hold it.
func TestRestoreKeepsAWriteBetweenALeaveAndAnEnter(t *testing.T) {
	t.Parallel()

	inner, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open backup target: %v", err)
	}

	target := &writeGatedTarget{
		Store: inner, mu: sync.Mutex{}, armed: false, held: false,
		entered: make(chan struct{}), open: make(chan struct{}),
	}
	c := servertest.Start(t, 1, dustpan.WithBackupTarget(target, "test"))

	id := startBackup(t, c, 0)
	if got := waitSessionBackup(t, c, id); got.State != string(backup.StateSucceeded) {
		t.Fatalf("backup ended %q (%s), want succeeded", got.State, got.Error)
	}

	// The gate holds the backup that the restore makes before it applies.
	target.arm()

	restore := startRestore(t, c, id)

	deadline := stucktest.Start(t)
	wait, cancel := deadline.Context()
	defer cancel()

	select {
	case <-target.entered:
	case <-wait.Done():
		t.Fatal("the restore did not reach the backup before the apply")
	}

	wantInstallation(t, c, maintenance.StateMaintenance)

	mustPost(t, c, "/api/dustpan/v1/maintenance/leave", "", http.StatusOK)
	mustPost(t, c, "/api/server/namespaces", `{"name":"written-in-between"}`, http.StatusCreated)
	mustPost(t, c, "/api/dustpan/v1/maintenance/enter", `{"force":false}`, http.StatusOK)

	close(target.open)

	got := waitRestoreEnd(t, c, restore, deadline)

	_, body := c.Do(t, 0, http.MethodGet, "/api/server/namespaces", "")
	if !strings.Contains(body, "written-in-between") {
		t.Fatalf("restore = %q (%s), and the accepted write is gone: %s", got.State, got.Error, body)
	}

	if got.State != string(backup.RestoreFailed) || !strings.Contains(got.Error, "maintenance mode ended") {
		t.Fatalf("restore = %q (%s), want failed because maintenance mode ended", got.State, got.Error)
	}

	// The operator entered this maintenance mode, so the restore keeps it.
	wantInstallation(t, c, maintenance.StateMaintenance)
}

// mustPost sends a POST request to server 0 and fails unless it answers want.
func mustPost(t *testing.T, c *servertest.Cluster, path, body string, want int) {
	t.Helper()

	if status, answer := c.Do(t, 0, http.MethodPost, path, body); status != want {
		t.Fatalf("POST %s = %d %s, want %d", path, status, answer, want)
	}
}

// wantInstallation fails unless the stored state of the installation is want.
func wantInstallation(t *testing.T, c *servertest.Cluster, want maintenance.State) {
	t.Helper()

	if got, err := c.Store(t, 0).GetState(t.Context()); err != nil || got != want {
		t.Fatalf("installation state = %q, %v; want %q", got, err, want)
	}
}
