package dustpan

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

func TestJobClaimCarriesTokenClaims(t *testing.T) {
	t.Parallel()

	web, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name         string
		ref          string
		refProtected bool
		source       job.SourceKind
	}{
		{name: "protected ref", ref: "main", refProtected: true, source: job.SourceAPI},
		{name: "unprotected ref", ref: "feature/x", refProtected: false, source: job.SourceForge},
		{name: "empty ref", ref: "", refProtected: false, source: job.SourceSchedule},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			j := testPlanJob("job-plan", 0)
			j.Spec.Location.Ref = tc.ref
			j.Spec.RefProtected = tc.refProtected
			j.Source = tc.source
			j.Spec.Unit = web

			src := newJobClaimSubjects(fakeJobReader{jobs: map[job.ID]job.Job{"job-plan": j}}, fakeInnerSubjects{})
			got, err := src.Subject(t.Context(), claimTestPrincipal("token-1", "job-plan"))
			if err != nil {
				t.Fatalf("Subject: %v", err)
			}
			if got.Job == nil {
				t.Fatal("Subject job = nil")
			}
			gotRef, gotProtected, gotSource := got.Job.Ref, got.Job.RefProtected, got.Job.EventSource
			if gotRef != tc.ref || gotProtected != tc.refProtected || gotSource != string(tc.source) {
				t.Fatalf("claim = %+v, want ref=%q protected=%v source=%q", got.Job, tc.ref, tc.refProtected, tc.source)
			}
		})
	}

	t.Run("missing job is denied", func(t *testing.T) {
		t.Parallel()
		src := newJobClaimSubjects(fakeJobReader{jobs: map[job.ID]job.Job{}}, fakeInnerSubjects{})
		_, err := src.Subject(t.Context(), claimTestPrincipal("token-1", "job-missing"))
		if err == nil {
			t.Fatal("Subject error = nil, want denied")
		}
	})
}

var _ = gate.JobClaim{
	Job: "", Phase: "", PassedApply: false, Units: nil,
	Ref: "", RefProtected: false, EventSource: "",
}
