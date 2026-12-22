package profile_test

import (
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/profile"
)

// TestInUseErrorCountsJobs proves that the text gives no exact number above the
// limit, because the store stops its count there, and that it says when it does
// not name a job.
func TestInUseErrorCountsJobs(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		names, count int
		want         string
		hidden       bool
	}{
		{0, 1, "read it: 1 (", true},
		{1, 1, "read it: 1, for example job-0:", false},
		{1, 2, "read it: 2, for example job-0 (", true},
		{profile.MaxNamedJobs, profile.MaxNamedJobs + 1, "read it: more than 10, for example", false},
	} {
		jobs := map[job.ID]identity.Object{}
		for i := range c.names {
			jobs[job.ID(fmt.Sprintf("job-%d", i))] = identity.Object{}
		}

		err := profile.InUseError{
			Profile: "aws", Referrers: nil, Attached: nil, AttachedCount: 0, Jobs: jobs, JobsCount: c.count,
			JobsUnchecked: false,
		}

		got := err.Error()
		if !strings.Contains(got, c.want) || strings.Contains(got, "you cannot read") != c.hidden {
			t.Errorf("%d names of %d jobs: %q, want %q, hidden %t", c.names, c.count, got, c.want, c.hidden)
		}
	}
}

// TestInUseErrorUnchecked proves that the text names no job when the server could
// not check them all.
func TestInUseErrorUnchecked(t *testing.T) {
	t.Parallel()

	err := profile.InUseError{
		Profile: "aws", Referrers: nil, Attached: nil, AttachedCount: 0, Jobs: nil, JobsCount: 0, JobsUnchecked: true,
	}

	if got := err.Error(); !strings.Contains(got, "cannot check all jobs") || strings.Contains(got, "read it") {
		t.Errorf("text = %q", got)
	}
}
