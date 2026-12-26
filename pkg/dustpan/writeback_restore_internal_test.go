package dustpan

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/job"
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

	c.first = newBackupWorld(t, WithBackupTarget(target, "dir:test"))

	var backupID string

	c.first.committed = func() {
		backupID = c.first.background(t, "/api/dustpan/v1/backups", "{}")
	}
	c.id, c.branch = c.first.deliver(t)

	c.second = newBackupWorld(t,
		WithBackupTarget(target, "dir:test"), WithGitHostRootCAs(c.first.fake.CertPool()))

	c.second.request(t, http.MethodPost, "/api/dustpan/v1/maintenance/enter", "{}", http.StatusOK)
	c.first.fake.ResetRequests()
	c.second.background(t, "/api/dustpan/v1/restores", `{"backupID":"`+backupID+`"}`)

	var mode struct {
		State string `json:"state"`
	}

	body := c.second.request(t, http.MethodGet, "/api/dustpan/v1/maintenance", "", http.StatusOK)
	if err := json.Unmarshal(body, &mode); err != nil || mode.State != "maintenance" {
		t.Fatalf("mode after the restore = %s, %v; want maintenance", body, err)
	}

	return &c
}

// newBackupWorld starts a server that also runs backups and restores.
func newBackupWorld(t *testing.T, opts ...Option) *abandonWorld {
	t.Helper()

	w := newWriteBackWorld(t, func(srv *Server) { srv.writeBackExecutor = nil }, opts...)
	ctx, cancel := context.WithCancel(t.Context())
	wait := w.srv.startBackupWorker(ctx)

	t.Cleanup(func() {
		cancel()
		wait()
	})

	return w
}

// background starts a backup or a restore, waits for its end and returns its ID.
func (w *abandonWorld) background(t *testing.T, path, body string) string {
	t.Helper()

	var got struct {
		ID      string `json:"id"`
		State   string `json:"state"`
		EndedAt string `json:"endedAt"`
	}

	answer := w.request(t, http.MethodPost, path, body, http.StatusAccepted)
	if err := json.Unmarshal(answer, &got); err != nil {
		t.Fatalf("decode the start of %s: %v", path, err)
	}

	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()

	for end := time.Now().Add(abandonWait); time.Now().Before(end); {
		select {
		case <-t.Context().Done():
			t.Fatalf("wait for %s: %v", path, t.Context().Err())
		case <-tick.C:
		}

		answer = w.request(t, http.MethodGet, path+"/"+got.ID, "", http.StatusOK)
		if err := json.Unmarshal(answer, &got); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}

		if got.State == "succeeded" {
			return got.ID
		}
	}

	t.Fatalf("%s did not complete: %s", path, answer)

	return ""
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
