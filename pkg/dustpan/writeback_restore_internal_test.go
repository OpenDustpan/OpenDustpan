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

const restoreCollection = "/api/dustpan/v1/restores"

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
	c.first = newWriteBackWorld(t, func(srv *Server) {
		srv.writeBackExecutor, srv.writeBackReviews = nil, nil
	}, WithBackupTarget(target, "dir:test"))
	c.first.startBackupWorker(t)

	var backupID string

	c.first.committed = func() {
		backupID = c.first.background(t, "/api/dustpan/v1/backups", "{}")
	}
	c.id, c.branch = c.first.deliver(t)

	c.second = newWriteBackWorld(t, func(srv *Server) { srv.writeBackExecutor = nil },
		WithBackupTarget(target, "dir:test"), WithGitHostRootCAs(c.first.fake.CertPool()))
	c.second.startBackupWorker(t)

	c.second.request(t, http.MethodPost, "/api/dustpan/v1/maintenance/enter", "{}", http.StatusOK)
	c.first.fake.ResetRequests()
	c.second.background(t, restoreCollection, `{"backupID":"`+backupID+`"}`)

	var mode struct {
		State string `json:"state"`
	}

	body := c.second.request(t, http.MethodGet, "/api/dustpan/v1/maintenance", "", http.StatusOK)
	if err := json.Unmarshal(body, &mode); err != nil || mode.State != "maintenance" {
		t.Fatalf("mode after the restore = %s, %v; want maintenance", body, err)
	}

	return &c
}

// startBackupWorker runs backups and restores until the test ends.
func (w *abandonWorld) startBackupWorker(t *testing.T) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	wait := w.srv.startBackupWorker(ctx)

	t.Cleanup(func() {
		cancel()
		wait()
	})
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

	ctx, cancel := context.WithTimeout(t.Context(), abandonWait)
	defer cancel()

	const interval = 50 * time.Millisecond
	tick := time.NewTimer(interval)
	defer tick.Stop()
	poll := path + "/" + got.ID

	for got.State != "succeeded" {
		select {
		case <-ctx.Done():
			t.Fatalf("%s did not complete: %v: %s", path, ctx.Err(), answer)
		case <-tick.C:
		}

		status, header, bodyBytes := w.exchange(ctx, t, http.MethodGet, poll, "")
		answer = bodyBytes
		if restoreGap(path, status, header, answer) {
			tick.Reset(5 * time.Second)
			continue
		}
		if status != http.StatusOK {
			t.Fatalf("GET %s = %d %s, want %d", poll, status, answer, http.StatusOK)
		}
		tick.Reset(interval)
		if err := json.Unmarshal(answer, &got); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
	}

	return got.ID
}

// restoreGap accepts only the documented database gap during the restore swap.
func restoreGap(path string, status int, header http.Header, answer []byte) bool {
	if path != restoreCollection || status != http.StatusServiceUnavailable || header.Get("Retry-After") != "5" {
		return false
	}
	var problem struct {
		Code string `json:"errorCode"`
	}
	return json.Unmarshal(answer, &problem) == nil && problem.Code == "namespace.unavailable"
}

func TestRestoreGap(t *testing.T) {
	t.Parallel()
	const gap = `{"errorCode":"namespace.unavailable"}`
	for name, tc := range map[string]struct {
		path        string
		status      int
		retry, body string
		want        bool
	}{
		"swap":          {restoreCollection, 503, "5", gap, true},
		"backup":        {"/api/dustpan/v1/backups", 503, "5", gap, false},
		"status":        {restoreCollection, 500, "5", gap, false},
		"missing delay": {restoreCollection, 503, "", gap, false},
		"other delay":   {restoreCollection, 503, "1", gap, false},
		"other error":   {restoreCollection, 503, "5", `{"errorCode":"other"}`, false},
		"malformed":     {restoreCollection, 503, "5", "{", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			header := make(http.Header)
			if tc.retry != "" {
				header.Set("Retry-After", tc.retry)
			}
			if got := restoreGap(tc.path, tc.status, header, []byte(tc.body)); got != tc.want {
				t.Fatalf("restore gap = %t, want %t", got, tc.want)
			}
		})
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
