package jobs_test

import (
	"net/http"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

func TestStartOpenJobLimits(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		body string
	}{
		{
			"unit", job.NewUnitLimitError("unt-1", 17),
			`{"message":"too many open jobs: unit unt-1 has 17 open jobs","code":429,"errorCode":"job.limit"}`,
		},
		{
			"namespace", job.NewNamespaceLimitError("acme", 1001),
			`{"message":"too many open jobs: namespace acme has 1001 open jobs","code":429,"errorCode":"job.limit"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			starter := newFakeStarter(t)
			starter.err = tt.err
			entries := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
			h := newStartHandler(t, newAuthorizer(startsPlan()...), newFakeJobs(), starter, entries)

			rec := post(t, h, testToken, goodBody)
			if rec.Code != http.StatusTooManyRequests || rec.Body.String() != tt.body+"\n" {
				t.Errorf("response = %d %q, want 429 %q", rec.Code, rec.Body.String(), tt.body)
			}

			if len(entries.entries) != 1 {
				t.Fatalf("audit entries = %d, want 1", len(entries.entries))
			}

			e := entries.entries[0]
			if e.Namespace != "acme" || e.Subject != "ada" || e.Action != string(identity.ActionUnitRunPlan) ||
				e.Object != "opentofu:acme/net" || e.Outcome != audit.OutcomeDenied ||
				e.Reason != "too many open jobs on POST "+jobsURLPattern {
				t.Errorf("unexpected refusal: %+v", e)
			}
		})
	}
}
