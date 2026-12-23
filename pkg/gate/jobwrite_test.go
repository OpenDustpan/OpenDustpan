package gate_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestGuardJobWrite sends each write under a held lock straight to the job
// model. A deny gate matches each unit: a write that the job model allows
// passes it, because the gates ran at the lock. No write gets a decision
// record.
func TestGuardJobWrite(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, subject, unit string
		credential          identity.Credential
		jobID               string
		planLock            bool
		denied              bool
		// claimed is true when the refusal must name the job.
		claimed bool
	}{
		{
			name: "a phase that passed apply writes its unit", subject: "runner-apply", unit: "web",
			credential: identity.CredentialJobToken, jobID: "42", planLock: false, denied: false, claimed: false,
		},
		{
			name: "a plan phase writes no state", subject: "runner-plan", unit: "web",
			credential: identity.CredentialJobToken, jobID: "42", planLock: false, denied: true, claimed: true,
		},
		{
			name: "a plan phase that says its write is the plan lock", subject: "runner-plan", unit: "web",
			credential: identity.CredentialJobToken, jobID: "42", planLock: true, denied: true, claimed: true,
		},
		{
			name: "a unit outside the job", subject: "runner-apply", unit: "other",
			credential: identity.CredentialJobToken, jobID: "42", planLock: false, denied: true, claimed: true,
		},
		{
			name: "a job token with no claim", subject: "runner", unit: "web",
			credential: identity.CredentialJobToken, jobID: "42", planLock: false, denied: true, claimed: false,
		},
		{
			name: "a job token with no job ID", subject: "runner", unit: "web",
			credential: identity.CredentialJobToken, jobID: "", planLock: false, denied: true, claimed: false,
		},
		{
			name: "a job that does not resolve", subject: "runner-canceled", unit: "web",
			credential: identity.CredentialJobToken, jobID: "42", planLock: false, denied: true, claimed: false,
		},
		{
			name: "a job ID on an access token", subject: "alice", unit: "web",
			credential: identity.CredentialAccessToken, jobID: "42", planLock: false, denied: true, claimed: false,
		},
		{
			name: "a job claim with an access token", subject: "mixed", unit: "web",
			credential: identity.CredentialAccessToken, jobID: "42", planLock: false, denied: true, claimed: false,
		},
		{
			name: "a job token that the subject source names an access token", subject: "mixed", unit: "web",
			credential: identity.CredentialJobToken, jobID: "", planLock: false, denied: true, claimed: false,
		},
		{
			name: "a person", subject: "alice", unit: "web",
			credential: identity.CredentialAccessToken, jobID: "", planLock: false, denied: false, claimed: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := newSWEnv(t, swUnits{collections: nil, labels: nil}, nil)
			e.putGate(t, newSWGate(atUnit, "deny-all", "", gate.OutcomeDeny, "x"))

			w := swWrite(t, tt.subject, tt.unit, gate.OperationApply)
			w.PlanLock = tt.planLock
			w.Principal.Credential = tt.credential
			w.Principal.JobID = tt.jobID

			err := e.svc.GuardJobWrite(t.Context(), w)

			if tt.denied != errors.Is(err, identity.ErrDenied) || (!tt.denied && err != nil) {
				t.Fatalf("GuardJobWrite() = %v, want denied = %v", err, tt.denied)
			}

			refusal, ok := errors.AsType[*gate.RefusalError](err)
			if named := ok && refusal.Job != nil; named != tt.claimed {
				t.Fatalf("GuardJobWrite() = %v names a job: %v, want %v", err, named, tt.claimed)
			}

			if recs := e.records(t); len(recs) != 0 {
				t.Fatalf("records = %d, want none", len(recs))
			}
		})
	}
}
