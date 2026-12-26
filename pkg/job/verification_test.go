package job_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
)

// TestVerificationResultValidate has the results that no caller may store.
func TestVerificationResultValidate(t *testing.T) {
	t.Parallel()

	type note = job.VerificationNote

	for name, tt := range map[string]struct {
		state job.Verification
		note  note
		ok    bool
	}{
		"verified":                  {job.VerificationVerified, note{Rule: job.RuleContent, Reason: ""}, true},
		"unverified":                {job.VerificationUnverified, note{Rule: "", Reason: "no commit"}, true},
		"unknown":                   {job.VerificationUnknown, note{Rule: "", Reason: strings.Repeat("a", 500)}, true},
		"verified with no rule":     {job.VerificationVerified, note{Rule: "", Reason: ""}, false},
		"verified, unknown rule":    {job.VerificationVerified, note{Rule: "guess", Reason: ""}, false},
		"verified with a reason":    {job.VerificationVerified, note{Rule: job.RuleContent, Reason: "x"}, false},
		"unverified with a rule":    {job.VerificationUnverified, note{Rule: job.RuleContent, Reason: "x"}, false},
		"unverified with no reason": {job.VerificationUnverified, note{Rule: "", Reason: ""}, false},
		"a long reason":             {job.VerificationUnknown, note{Rule: "", Reason: strings.Repeat("a", 501)}, false},
		"a line break":              {job.VerificationUnknown, note{Rule: "", Reason: "a\nb"}, false},
		"a text direction":          {job.VerificationUnknown, note{Rule: "", Reason: "a\u202eb"}, false},
		"a wrong encoding":          {job.VerificationUnknown, note{Rule: "", Reason: "a\xff"}, false},
		"pending":                   {job.VerificationPending, note{Rule: "", Reason: "x"}, false},
		"none":                      {job.VerificationNone, note{Rule: "", Reason: "x"}, false},
		"a different state":         {"done", note{Rule: "", Reason: "x"}, false},
	} {
		err := job.VerificationResult{State: tt.state, Note: tt.note}.Validate()
		if (err == nil) != tt.ok || err != nil && !errors.Is(err, job.ErrInvalid) {
			t.Errorf("%s: Validate = %v, want ok %t", name, err, tt.ok)
		}
	}
}

func TestVerifiedJob(t *testing.T) {
	t.Parallel()

	for key, want := range map[string]job.ID{
		job.VerifyKey("job-1", time.UnixMilli(7)):  "job-1",
		job.AbandonKey("job-1", time.UnixMilli(7)): "",
		job.FollowUpKey("job-1", job.KindVerify):   "",
		"job-1/job.verify/x":                       "",
		"/job.verify/7":                            "",
		"job-1":                                    "",
	} {
		if got, ok := job.VerifiedJob(key); ok != (want != "") || ok && got != want {
			t.Errorf("VerifiedJob(%q) = %q, %t; want %q", key, got, ok, want)
		}
	}

	// A restore can bring back a job that is not closed, so each close has a key.
	if job.VerifyKey("job-1", time.UnixMilli(7)) == job.VerifyKey("job-1", time.UnixMilli(8)) {
		t.Error("two closes of one job have the same key")
	}
}
