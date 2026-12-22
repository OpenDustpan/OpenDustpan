package servertest_test

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/servertest"
	"opendustpan.org/opendustpan/pkg/backup"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/dustpan"
)

// ringKeyDoc is one session key version of the API.
type ringKeyDoc struct {
	ID string `json:"id"`
}

// ringKeysOf returns the IDs of the session key versions that server i lists.
// The read reloads the ring of that server.
func ringKeysOf(t *testing.T, c *servertest.Cluster, i int) []string {
	t.Helper()

	status, body := c.Do(t, i, http.MethodGet, "/api/dustpan/v1/session-keys", "")

	var ring struct {
		Keys []ringKeyDoc `json:"keys"`
	}

	if err := json.Unmarshal([]byte(body), &ring); err != nil || status != http.StatusOK {
		t.Fatalf("session keys of server %d = %d %s, %v", i, status, body, err)
	}

	ids := make([]string, 0, len(ring.Keys))
	for _, k := range ring.Keys {
		ids = append(ids, k.ID)
	}

	return ids
}

// restoreInMaintenance makes a backup, enters maintenance mode and restores the
// backup.
func restoreInMaintenance(t *testing.T, c *servertest.Cluster) {
	t.Helper()

	id := startBackup(t, c, 0)
	if got := waitBackup(t, c, 0, id, restoreLimit); got.State != string(backup.StateSucceeded) {
		t.Fatalf("backup ended %q (%s), want succeeded", got.State, got.Error)
	}

	if status, body := c.Do(t, 0, http.MethodPost, "/api/dustpan/v1/maintenance/enter", ""); status != http.StatusOK {
		t.Fatalf("enter maintenance mode: status %d, body %s", status, body)
	}

	if got := runRestore(t, c, id); got.State != string(backup.RestoreSucceeded) {
		t.Fatalf("restore ended %q (%s), want succeeded", got.State, got.Error)
	}
}

// leaveWhileOneStarts leaves maintenance mode on server 1 while server 2
// starts and the servers 0 and 1 reload their rings.
func leaveWhileOneStarts(t *testing.T, c *servertest.Cluster) {
	t.Helper()

	var wg sync.WaitGroup

	wg.Go(func() { c.Restart(t, 2) })

	status, body := c.Do(t, 1, http.MethodPost, "/api/dustpan/v1/maintenance/leave", "")

	for i := range 2 {
		wg.Go(func() {
			if ids := ringKeysOf(t, c, i); len(ids) != 1 {
				t.Errorf("server %d lists the session keys %v after the leave, want one", i, ids)
			}
		})
	}

	wg.Wait()

	if status != http.StatusOK {
		t.Fatalf("leave maintenance mode: status %d, body %s", status, body)
	}
}

// TestEveryInstanceRestartsAfterARestoreInMaintenance proves that instances
// start after a restore while the installation is in maintenance mode, that
// none of them writes a session key in the mode, and that after a leave they
// share one new version, also with an instance that starts in the moment of
// the leave.
func TestEveryInstanceRestartsAfterARestoreInMaintenance(t *testing.T) {
	t.Parallel()

	target, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open backup target: %v", err)
	}

	c := servertest.Start(t, 3, dustpan.WithBackupTarget(target, "test"))
	before := ringKeysOf(t, c, 0)

	restoreInMaintenance(t, c)

	for i := range 3 {
		c.Stop(t, i)
	}

	c.Restart(t, 0)
	c.Restart(t, 1)

	for i := range 2 {
		if got := ringKeysOf(t, c, i); len(got) != 0 {
			t.Fatalf("server %d lists the session keys %v in maintenance mode, want none", i, got)
		}
	}

	leaveWhileOneStarts(t, c)

	keys, err := c.Store(t, 0).ListKeys(t.Context())
	if err != nil || len(keys) != 1 || keys[0].ID == before[0] {
		t.Fatalf("ListKeys = %d versions, %v, want one that is not %s", len(keys), err, before[0])
	}

	for i := range 3 {
		if got := ringKeysOf(t, c, i); len(got) != 1 || got[0] != keys[0].ID {
			t.Fatalf("server %d lists the session keys %v, want only %s", i, got, keys[0].ID)
		}
	}
}
