package identity_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

func TestNewJobAttempt(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		operation string
		token     int64
		want      identity.JobAttempt
	}{
		"an attempt":       {"op-1", 2, "op-1/2"},
		"no operation":     {"", 2, ""},
		"no token":         {"op-1", 0, ""},
		"a negative token": {"op-1", -1, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := identity.NewJobAttempt(tc.operation, tc.token)
			if got != tc.want || got.Known() != (tc.want != "") {
				t.Fatalf("NewJobAttempt = %q known %t, want %q", got, got.Known(), tc.want)
			}
		})
	}
}

// TestJobAttemptNeedsAJob proves that only a job token has an attempt, and only a
// write of a job stores one.
func TestJobAttemptNeedsAJob(t *testing.T) {
	t.Parallel()

	const attempt = identity.JobAttempt("op-1/1")

	for name, tc := range map[string]struct {
		credential identity.Credential
		job        string
		want       identity.JobAttempt
	}{
		"a job token":                    {identity.CredentialJobToken, "job-1", attempt},
		"a job token with no job":        {identity.CredentialJobToken, "", ""},
		"an access token that has a job": {identity.CredentialAccessToken, "job-1", ""},
		"a session that has a job":       {identity.CredentialSession, "job-1", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var p identity.Principal

			p.Credential, p.JobID = tc.credential, tc.job

			if got := p.WithJobAttempt(attempt).JobAttempt(); got != tc.want {
				t.Fatalf("JobAttempt = %q, want %q", got, tc.want)
			}
		})
	}

	if got := (identity.StateOrigin{Job: "job-1", Commit: ""}).WithAttempt(attempt).Attempt(); got != attempt {
		t.Fatalf("Attempt of a job = %q, want %q", got, attempt)
	}

	if got := (identity.StateOrigin{Job: "", Commit: ""}).WithAttempt(attempt).Attempt(); got != "" {
		t.Fatalf("Attempt of no job = %q, want none", got)
	}
}
