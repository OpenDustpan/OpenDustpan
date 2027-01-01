package dustpan

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/backup"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/job"
)

const (
	// A restore also takes a backup. Its database swap can delay renewal
	// past the default lease on a busy runner.
	copyLimit = 2 * time.Minute

	restoreCollection = "/api/dustpan/v1/restores"
	backupCollection  = "/api/dustpan/v1/backups"
)

// restoredCopy is a second installation that restored the backup of the first
// one with the same Git host connection. It is still in maintenance mode. In
// the backup the write-back runs. After the backup the first installation
// finished it, so its review request waits for the merge.
type restoredCopy struct {
	first, second *abandonWorld
	id            job.ID
	branch        string
}

func newRestoredCopy(t *testing.T) *restoredCopy {
	t.Helper()

	target, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open the backup target: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := target.Close(); closeErr != nil {
			t.Errorf("close the backup target: %v", closeErr)
		}
	})

	var c restoredCopy

	// Delivery starts a background review read on the source. It can reach
	// the shared Git host during the restore and look like a call from the
	// copy. Only the copy should run that watcher in this test.
	// Start only the write-back loops. Unrelated scheduled work on the two
	// installations would contend with the backup and the database swap.
	c.first = writeBackWorldWithLoops(t, (*Server).startWriteBack, func(srv *Server) {
		srv.writeBackExecutor, srv.writeBackReviews = nil, nil
	}, WithBackupTarget(target, "dir:test"))

	var backupID backup.ID

	c.first.committed = func() {
		backupID = c.first.backupCopy(t)
	}
	c.id, c.branch = c.first.deliver(t)

	c.second = writeBackWorldWithLoops(t, (*Server).startWriteBack, func(srv *Server) {
		srv.writeBackExecutor = nil
	}, WithOperationLease(copyLimit),
		WithBackupTarget(target, "dir:test"), WithGitHostRootCAs(c.first.fake.CertPool()))

	c.second.request(t, http.MethodPost, "/api/dustpan/v1/maintenance/enter", "{}", http.StatusOK)
	c.first.fake.ResetRequests()
	c.second.restoreCopy(t, backupID)

	var mode struct {
		State string `json:"state"`
	}

	body := c.second.request(t, http.MethodGet, "/api/dustpan/v1/maintenance", "", http.StatusOK)
	if err := json.Unmarshal(body, &mode); err != nil || mode.State != "maintenance" {
		t.Fatalf("mode after the restore = %s, %v; want maintenance", body, err)
	}

	return &c
}

// backupCopy captures the job between the commit and the review request.
// Await runs the accepted backup through the same runner as the worker.
func (w *abandonWorld) backupCopy(t *testing.T) backup.ID {
	t.Helper()

	id, err := backup.ParseID(w.startCopyOperation(t, backupCollection, "{}"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), abandonWait)
	defer cancel()
	if _, err = w.srv.backups.Await(ctx, id); err != nil {
		t.Fatalf("run backup %s: %v", id, err)
	}
	w.checkCopyOperation(t, backupCollection, id.String(), "")

	return id
}

// restoreCopy lets the worker finish before the status GET. During the
// database swap the GET can return 503 or block until the poll deadline.
// The restore also runs its own backup, so give it a separate bound.
func (w *abandonWorld) restoreCopy(t *testing.T, backupID backup.ID) {
	t.Helper()

	body := `{"backupID":"` + backupID.String() + `"}`
	id, err := backup.ParseRestoreID(w.startCopyOperation(t, restoreCollection, body))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), copyLimit)
	defer cancel()
	if err = w.srv.restores.RunOnce(ctx); err != nil {
		t.Fatalf("run restore %s: %v", id, err)
	}
	w.checkCopyOperation(t, restoreCollection, id.String(), backupID.String())
}

func (w *abandonWorld) startCopyOperation(t *testing.T, path, body string) string {
	t.Helper()

	var start struct {
		ID string `json:"id"`
	}
	answer := w.request(t, http.MethodPost, path, body, http.StatusAccepted)
	if err := json.Unmarshal(answer, &start); err != nil {
		t.Fatalf("start %s: %v", path, err)
	}
	return start.ID
}

// RunOnce reports claim errors. The record carries the actual outcome.
func (w *abandonWorld) checkCopyOperation(t *testing.T, path, id, backupID string) {
	t.Helper()

	var got struct {
		ID       string `json:"id"`
		State    string `json:"state"`
		EndedAt  string `json:"endedAt"`
		BackupID string `json:"backupID"`
	}
	answer := w.request(t, http.MethodGet, path+"/"+id, "", http.StatusOK)
	if err := json.Unmarshal(answer, &got); err != nil || got.ID != id ||
		got.State != "succeeded" || got.EndedAt == "" || got.BackupID != backupID {
		t.Fatalf("GET %s/%s = %+v, error %v, want success for backup %q", path, id, got, err, backupID)
	}
}

// leave leaves maintenance mode in the second installation.
func (c *restoredCopy) leave(t *testing.T) {
	t.Helper()

	// The mode held the cleanup back.
	if calls := c.first.fake.Calls(); calls != 0 {
		t.Fatalf("the Git host got %d calls in maintenance mode, want 0", calls)
	}

	c.second.request(t, http.MethodPost, "/api/dustpan/v1/maintenance/leave", "{}", http.StatusOK)
}

// TestRestoredCopyClosesTheReviewRequest proves the danger that the guide warns
// of: the cleanup of the copy closes a review request of the first installation.
func TestRestoredCopyClosesTheReviewRequest(t *testing.T) {
	t.Parallel()

	c := newRestoredCopy(t)
	c.leave(t)
	c.second.cleaned(t, c.id, job.CleanupDeleted)

	// A branch deletion can close the review request too. Check that the
	// restored copy explicitly closed it through the Git host.
	const review = "/repos/" + abandonRepo + "/pulls/1"
	closed := 0
	for _, req := range c.first.fake.Requests() {
		if req.Method == http.MethodPatch && req.URI == review && req.Status == http.StatusOK {
			closed++
		}
	}
	if closed != 1 {
		t.Errorf("the copy closed the review request %d times, want once", closed)
	}

	if _, err := c.first.fake.Head(abandonRepo, c.branch); err == nil {
		t.Fatal("the branch still exists, want that the cleanup of the copy deleted it")
	}
}

// TestRestoredCopyWithoutTheCleanupGrant proves the steps of the guide: the mode
// from before the restore stays, the revocation works in it, and the cleanup
// then makes no call to the Git host.
func TestRestoredCopyWithoutTheCleanupGrant(t *testing.T) {
	t.Parallel()

	c := newRestoredCopy(t)
	c.second.revokeCleanup(t)
	c.leave(t)

	got := c.second.cleaned(t, c.id, job.CleanupKept)
	if !strings.Contains(got.Cleanup.Reason, "may not job:clean-up") {
		t.Fatalf("reason = %q", got.Cleanup.Reason)
	}

	if calls := c.first.fake.Calls(); calls != 0 {
		t.Fatalf("the Git host got %d calls, want 0", calls)
	}

	if _, err := c.first.fake.Head(abandonRepo, c.branch); err != nil {
		t.Fatalf("the branch is gone: %v", err)
	}
}
