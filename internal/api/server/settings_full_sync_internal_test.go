package server

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

var errFullSyncDecision = errors.New("the decision failed")

// fixedAuthorizer answers each question with err.
type fixedAuthorizer struct {
	identity.Authorizer

	err error
}

func (a fixedAuthorizer) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return a.err
}

// TestCheckFullSyncCaller sends each caller straight to the check of full sync,
// as if the route, the authorizer and the recorder let the caller through.
func TestCheckFullSyncCaller(t *testing.T) {
	t.Parallel()

	var person, job, adminJob, marked identity.Principal

	person.Subject = "ann"
	job.JobID = "job-a"
	adminJob.Admin, adminJob.JobID = true, "job-a"
	marked.Admin, marked.Credential = true, identity.CredentialJobToken

	tests := []struct {
		name   string
		caller identity.Principal
		authz  error
		want   error
	}{
		{name: "a site administrator", caller: person, authz: nil, want: nil},
		{name: "a caller with less", caller: person, authz: identity.ErrDenied, want: identity.ErrDenied},
		{name: "a decision that fails", caller: person, authz: errFullSyncDecision, want: errFullSyncDecision},
		{name: "a job that may do all", caller: job, authz: nil, want: identity.ErrJobTokenPhase},
		{name: "a job as an administrator", caller: adminJob, authz: nil, want: identity.ErrJobTokenPhase},
		{name: "a job credential with no job", caller: marked, authz: nil, want: identity.ErrJobTokenPhase},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := new(Handler)
			h.authz = fixedAuthorizer{Authorizer: nil, err: tt.authz}

			if err := h.checkFullSyncCaller(t.Context(), tt.caller); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}
