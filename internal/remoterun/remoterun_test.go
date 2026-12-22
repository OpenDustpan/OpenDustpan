package remoterun_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/remoterun"
	"opendustpan.org/opendustpan/internal/remoterun/remoteruntest"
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
