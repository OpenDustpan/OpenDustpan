package runnerapi

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// TestClaimCallerBinding sends hostile callers straight to the binding of the
// handler, as if the token service and the registry failed: the binding
// refuses by itself a job token with no job, with another job, and for another
// workspace, and an access token that names a job.
func TestClaimCallerBinding(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", namespace.Name("acme"), "network")
	if err != nil {
		t.Fatalf("unit: %v", err)
	}

	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}
	target := claimTarget{id: "ws-1", unit: unit.WithUnitID("ws-1"), fence: fence, deleted: nil}

	var person identity.Principal

	person.Subject = "ada"

	jobToken := func(job, unitID string) claimCaller {
		p := person
		p.JobID, p.Credential = job, identity.CredentialJobToken

		return claimCaller{principal: p, tokenUnit: unit.WithUnitID(unitID)}
	}
	accessToken := claimCaller{principal: person, tokenUnit: identity.Object{}}

	// A principal with a mark of a job token and no unit, as if a form of the
	// credential lost the unit.
	lost := accessToken
	lost.principal.JobID = "job-1"

	cases := []struct {
		name     string
		caller   claimCaller
		jobID    string
		register bool
		want     error
	}{
		{"job token of the job", jobToken("job-1", "ws-1"), "job-1", true, nil},
		{"job token, list", jobToken("job-1", "ws-1"), "", false, nil},
		{"job token that names no job and a request with none", jobToken("", "ws-1"), "", true, errClaimJobMismatch},
		{"job token with the request of no job", jobToken("job-1", "ws-1"), "", true, errClaimJobMismatch},
		{"job token with the request of another job", jobToken("job-1", "ws-1"), "job-2", true, errClaimJobMismatch},
		{
			"job token of another workspace, register",
			jobToken("job-1", "ws-2"),
			"job-1",
			true,
			workspace.ErrClaimNotFound,
		},
		{"job token of another workspace, list", jobToken("job-1", "ws-2"), "", false, workspace.ErrClaimNotFound},
		{"job token with no unit ID", jobToken("job-1", ""), "job-1", true, workspace.ErrClaimNotFound},
		{"job token that lost its unit, register", lost, "", true, workspace.ErrClaimNotFound},
		{"job token that lost its unit, list", lost, "", false, workspace.ErrClaimNotFound},
		{"access token, no job", accessToken, "", true, nil},
		{"access token that names a job", accessToken, "job-1", true, errClaimJobMismatch},
	}

	for _, c := range cases {
		got := c.caller.bindList(target)
		if got == nil && c.register {
			got = c.caller.bindJob(c.jobID)
		}

		if !errors.Is(got, c.want) && (c.want != nil || got != nil) {
			t.Errorf("%s: bind = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestApplyJobNeedsAReader calls the check of the handler with no job reader, as
// if the check of the configuration failed.
func TestApplyJobNeedsAReader(t *testing.T) {
	t.Parallel()

	var h Handler

	if err := h.applyJobError(t.Context(), "job-1"); !errors.Is(err, identity.ErrDenied) {
		t.Errorf("applyJobError with no reader = %v, want a denial", err)
	}
}

// TestApplyJobRefusesAMissingJob calls the check of the handler for a job that does not
// exist, as if the check for a restored job failed.
func TestApplyJobRefusesAMissingJob(t *testing.T) {
	t.Parallel()

	var h Handler

	h.jobs = restoredJobs{removed: true}

	if err := h.applyJobError(t.Context(), "job-1"); !errors.Is(err, identity.ErrDenied) {
		t.Errorf("applyJobError of a missing job = %v, want a denial", err)
	}
}

// TestClaimNameOf proves that each mark of a job token hides the name of a person
// alone, as if the other mark were missing.
func TestClaimNameOf(t *testing.T) {
	t.Parallel()

	var person identity.Principal

	person.Subject = "ada"

	jobID, credential := person, person
	jobID.JobID = "job-1"
	credential.Credential = identity.CredentialJobToken

	both := jobID
	both.Credential = identity.CredentialJobToken

	var claim workspace.Claim

	claim.Principal, claim.JobID = "bob", "job-2"

	for _, tc := range []struct {
		name   string
		caller identity.Principal
		want   string
	}{
		{"the credential only", credential, "job-2"},
		{"the job ID only", jobID, "job-2"},
		{"both marks", both, "job-2"},
		{"a person", person, "bob"},
	} {
		caller := claimCaller{principal: tc.caller, tokenUnit: identity.Object{}}
		if got := caller.nameOf(t.Context(), &claim); got != tc.want {
			t.Errorf("%s: name = %q, want %q", tc.name, got, tc.want)
		}
	}
}
