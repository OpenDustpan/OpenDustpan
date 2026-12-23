package identity_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// TestJobMark proves that only a principal with no mark of a job token has an
// empty job mark, and that a principal with one mark never names a real job.
func TestJobMark(t *testing.T) {
	t.Parallel()

	person := withCredential(jobToken(), identity.CredentialAccessToken)
	person.JobID = ""

	onlyCredential := jobToken()
	onlyCredential.JobID = ""

	for _, tc := range []struct {
		name   string
		p      identity.Principal
		claims bool
		mark   string
	}{
		{"a job token", jobToken(), true, "job-1"},
		{"a person", person, false, ""},
		{
			"a job ID with an access token", withCredential(jobToken(), identity.CredentialAccessToken), true,
			"invalid-job-token",
		},
		{"a job token with no job ID", onlyCredential, true, "invalid-job-token"},
	} {
		if got := tc.p.ClaimsJob(); got != tc.claims {
			t.Errorf("%s: ClaimsJob = %t, want %t", tc.name, got, tc.claims)
		}

		if got := tc.p.JobMark(); got != tc.mark {
			t.Errorf("%s: JobMark = %q, want %q", tc.name, got, tc.mark)
		}
	}
}
