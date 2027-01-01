package workspacetest

import (
	"context"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// plannedJobSeeder is the part of a backend that seeds the job of a claim.
type plannedJobSeeder interface {
	// CreatePlannedJob stores j, a job of JobWithPlan, for the cases of a job
	// that plans again.
	CreatePlannedJob(ctx context.Context, j *job.Job, fence namespace.Fence) error
}

// JobWithPlan returns a queued runner job of the workspace ws whose newest plan
// phase stored the plan planID, or no plan when planID is empty.
func JobWithPlan(t *testing.T, ns namespace.Name, ws workspace.ID, jobID, planID string) *job.Job {
	t.Helper()

	unit, err := identity.UnitObject("opentofu", ns, "network")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	phases, err := job.DefaultPhases(job.ExecutorRunner, job.OperationApply)
	if err != nil {
		t.Fatalf("DefaultPhases = %v", err)
	}

	j := job.Job{
		ID: job.ID(jobID), State: job.StateQueued, Wait: job.WaitNone, Reason: "", Current: 0,
		StartedBy: "al", Source: job.SourceAPI, Agent: "", AgentMode: "", BreakGlass: nil, Trigger: nil,
		Intent: nil, Cleanup: nil, WaitsFor: "",
		Delivery: nil, Closed: nil, Restored: nil, Verification: job.VerificationNone, VerificationNote: nil,
		IdempotencyKey: "", RequestHash: "",
		Version: 0, CreatedAt: time.Time{}, UpdatedAt: time.Time{}, StateChangedAt: time.Time{}, NamespaceID: "",
		Spec: job.Spec{
			Unit: unit.WithUnitID(string(ws)), Operation: job.OperationApply, Purpose: job.PurposeNone,
			Executor:       job.ExecutorRunner,
			Location:       job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: "abc123"},
			LocationSource: job.LocationSourceRequest,
			Steps: []job.Step{{
				Name: "apply", Role: job.RoleTool, Phase: job.PhaseApply, Args: []string{"tofu", "apply"}, Env: nil,
				Dir: "", Timeout: 0, AllowFailure: false, ChangesResources: true, Outputs: nil,
			}},
			Pool: "rpl-default", Profile: "prf-default", Edits: nil, Delivery: "", Defaulted: nil,
			RefProtected: false,
		},
		Phases:      make([]job.Phase, len(phases)),
		StartedByID: "",
		StartedWith: "",
		NoPush:      nil,
	}

	for i, kind := range phases {
		j.Phases[i].Kind = kind

		if kind == job.PhasePlan {
			j.Current = i

			if planID != "" {
				j.Phases[i].Plan = &job.PlanRef{
					ID: planID, ItemKey: secret.ItemKeyID(""), StateVersion: "", Parts: nil,
					CreatedAt: claimNow(), ExpiresAt: claimNow().Add(time.Hour), RedactedAt: time.Time{},
				}
			}
		}
	}

	return &j
}

// JobEntry returns the audit entry of the create of j.
func JobEntry(j *job.Job) audit.Entry {
	return audit.Entry{
		At: claimNow(), Namespace: j.Spec.Unit.Namespace(), Subject: "al", IDPSubject: "",
		TokenID: "", Action: string(job.ActionUnitRunApply), Object: j.Spec.Unit.String(), Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "",
		Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "",
		Origin: nil,
	}
}
