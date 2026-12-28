package remoterun_test

import (
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/remoterun"
	"opendustpan.org/opendustpan/internal/remoterun/remoteruntest"
	"opendustpan.org/opendustpan/internal/token"
)

func TestMemoryStoreConformance(t *testing.T) {
	t.Parallel()

	remoteruntest.RunStore(t, func(t *testing.T) remoteruntest.Backend {
		t.Helper()

		return remoteruntest.NewMemoryBackend()
	})
}

func TestRunAndJobNameEachOther(t *testing.T) {
	t.Parallel()

	id, err := remoterun.IDOfJob("job-0123456789abcdefghij")
	if err != nil || id != "run-0123456789abcdefghij" || id.JobID() != "job-0123456789abcdefghij" {
		t.Errorf("run of the job = %q, %v, and its job = %q", id, err, id.JobID())
	}

	for _, bad := range []string{"", "job-", "run-0123", "job-../x", "job-A", "0123"} {
		if got, badErr := remoterun.IDOfJob(bad); badErr == nil {
			t.Errorf("run of the job %q = %q, want an error", bad, got)
		}

		if got := remoterun.ID(bad).JobID(); got != "" && bad != "run-0123" {
			t.Errorf("job of the run %q = %q, want none", bad, got)
		}
	}
}

// Layer: Finish. The store looks a version up by the ID of the upload, so only a
// direct call can give Finish an upload of another version.
func TestFinishRefusesAnotherVersion(t *testing.T) {
	t.Parallel()

	capability, err := token.New()
	if err != nil {
		t.Fatalf("new token: %v", err)
	}

	at := time.UnixMilli(1_700_000_000_000).UTC()

	var cv remoterun.ConfigVersion
	cv.ID, cv.Status, cv.Upload = "cv-a", remoterun.ConfigPending, capability.Digest()
	cv.CreatedAt, cv.UploadExpiresAt = at, at.Add(time.Minute)

	upload := remoterun.Upload{
		At: at, Capability: capability, Body: sha256.Sum256([]byte("content")), ID: "cv-a",
		FileSet: "sha256:" + strings.Repeat("a", 64), Reason: "",
	}

	if _, changed, finishErr := cv.Finish(&upload); finishErr != nil || !changed {
		t.Errorf("upload of the version = changed %v, %v", changed, finishErr)
	}

	upload.ID = "cv-b"

	if _, _, finishErr := cv.Finish(&upload); !errors.Is(finishErr, remoterun.ErrUploadDenied) {
		t.Errorf("upload of another version = %v, want ErrUploadDenied", finishErr)
	}
}
