package codec_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/codec"
)

// TestSameJobHostile sends jobs straight to SameJob. Two empty jobs are not the
// same job.
func TestSameJobHostile(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		claim, origin string
		want          bool
	}{
		"the job of the claim": {"job-a", "job-a", true},
		"another job":          {"job-a", "job-b", false},
		"a write with no job":  {"job-a", "", false},
		"a claim with no job":  {"", "job-a", false},
		"no job on both sides": {"", "", false},
	} {
		if got := codec.SameJob(tc.claim, tc.origin); got != tc.want {
			t.Errorf("%s: SameJob(%q, %q) = %t, want %t", name, tc.claim, tc.origin, got, tc.want)
		}
	}
}
