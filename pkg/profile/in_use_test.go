package profile_test

import (
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/profile"
)

// TestInUseErrorCountsJobs checks that the text counts readers beyond the name limit.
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
		{profile.MaxNamedJobs, profile.MaxNamedJobs + 1, "read it: 11, for example", false},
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

// TestInUseErrorUnchecked checks that an incomplete read never implies an exact count.
func TestInUseErrorUnchecked(t *testing.T) {
	t.Parallel()

	err := profile.InUseError{
		Profile: "aws", Referrers: nil, Attached: nil, AttachedCount: 0, Jobs: nil, JobsCount: 0, JobsUnchecked: true,
	}

	if got := err.Error(); !strings.Contains(got, "cannot check all jobs") || strings.Contains(got, "read it") {
		t.Errorf("text = %q", got)
	}

	err.JobsCount = 1
	got := err.Error()
	if !strings.Contains(got, "read it: at least 1") || !strings.Contains(got, "cannot check all jobs") {
		t.Errorf("text = %q", got)
	}
}
