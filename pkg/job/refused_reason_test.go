package job_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
)

// TestRefusedReasonNamesOnlyAKnownReason proves that no text of a runner reaches the
// reason of a job, as if no caller checked the reason before.
func TestRefusedReasonNamesOnlyAKnownReason(t *testing.T) {
	t.Parallel()

	for last, want := range map[job.ReleaseReason]string{
		job.ReleaseImagePullFailed:          job.ReasonRefused + " The last reason is image-pull-failed.",
		job.ReleaseGiveBack:                 job.ReasonRefused,
		"work-refused\nlevel=ERROR hostile": job.ReasonRefused,
		"":                                  job.ReasonRefused,
	} {
		if got := job.RefusedReason(last); got != want {
			t.Errorf("RefusedReason(%q) = %q, want %q", last, got, want)
		}
	}
}
