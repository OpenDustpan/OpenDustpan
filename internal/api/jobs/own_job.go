//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package jobs

import "opendustpan.org/opendustpan/internal/api/holdername"

// withoutPersons returns the document of a job for the job token of that job. A
// step of a plan runs code of the unit before a person approves the change, so the
// document has no login, no group and no text that a person wrote.
//
// The function names each field that it keeps, and the zero value of each field
// that it does not keep. So a new field of the document is not in the answer until
// a change decides about it here. It copies some parts as a whole, for example the
// unit, the steps and the plan. A new field of these parts is in the answer.
func withoutPersons(in *jobResponse) jobResponse {
	return jobResponse{
		ID:             in.ID,
		Namespace:      in.Namespace,
		Unit:           in.Unit,
		Operation:      in.Operation,
		Purpose:        in.Purpose,
		Executor:       in.Executor,
		State:          in.State,
		Outcome:        in.Outcome,
		OutcomeCode:    in.OutcomeCode,
		ChangeHold:     in.ChangeHold,
		Wait:           in.Wait,
		WaitsFor:       in.WaitsFor,
		Location:       in.Location,
		Pool:           in.Pool,
		PoolID:         in.PoolID,
		Profile:        in.Profile,
		Defaulted:      in.Defaulted,
		RefProtected:   in.RefProtected,
		RequiredLabels: in.RequiredLabels,
		MissingLabels:  in.MissingLabels,
		LabelWait:      in.LabelWait,
		Steps:          in.Steps,
		Phases:         phasesWithoutPersons(in.Phases),
		Current:        in.Current,
		Source:         in.Source,
		Delivery:       in.Delivery,
		Closed:         in.Closed,
		TokenLimit:     in.TokenLimit,
		Verification:   in.Verification,
		Version:        in.Version,
		CreatedAt:      in.CreatedAt,
		UpdatedAt:      in.UpdatedAt,
		Trigger:        triggerWithoutPersons(in.Trigger),
		BreakGlass:     breakGlassWithoutPersons(in.BreakGlass),
		// The reason can name the person who rejected or canceled the job.
		Execution:          nil,
		Restored:           nil,
		VerifiedBy:         "",
		VerificationReason: "",
		Reason:             "",
		StartedBy:          "",
		Agent:              "",
		AgentMode:          "",
		// A step needs nothing of a write-back: its files, its branch or the text about them.
		WriteBack: nil,
		Notice:    "",
		Cleanup:   nil,
	}
}

// phasesWithoutPersons returns the phases with the counts of each gate and with no
// approver, no approver group and no comment.
func phasesWithoutPersons(in []phaseResponse) []phaseResponse {
	out := make([]phaseResponse, 0, len(in))

	for i := range in {
		p := &in[i]
		phase := phaseResponse{
			Kind: p.Kind, Claims: p.Claims, Executor: p.Executor, StateVersion: p.StateVersion, Steps: p.Steps,
			Plan: p.Plan, Decision: nil, Gates: make([]gateResponse, 0, len(p.Gates)),
			Approvals: make([]approvalResponse, 0, len(p.Approvals)), StartedAt: p.StartedAt, FinishedAt: p.FinishedAt,
			// A step does not need the runners and plans of earlier attempts.
			EarlierAttempts: nil,
			// A step must not learn if the server has each record of its connections.
			ProxyRecords: nil,
			// A refusal names another runner of the pool, and why that runner refused the
			// phase. A step has no use for it. The list is empty, as for no refusal.
			Refusals: []refusalResponse{},
		}

		for j := range p.Gates {
			g := &p.Gates[j]
			phase.Gates = append(phase.Gates, gateResponse{
				Type: g.Type, Name: g.Name, Filled: g.Filled, Approvals: g.Approvals, Groups: nil, Users: nil,
				MachineIDs: nil, MachineEligibility: nil, HumansOnly: g.HumansOnly,
				FreshAuthSeconds: g.FreshAuthSeconds, FreshAuthEnforced: g.FreshAuthEnforced,
				UnitOwners: g.UnitOwners, AllowSelf: g.AllowSelf, BindPlan: g.BindPlan,
			})
		}

		for j := range p.Approvals {
			a := &p.Approvals[j]
			phase.Approvals = append(phase.Approvals, approvalResponse{
				Gate:    a.Gate,
				For:     a.For,
				Subject: holdername.Other,
				Machine: a.Machine,
				Agent:   "",
				Verdict: a.Verdict,
				Comment: "",
				At:      a.At,
			})
		}

		out = append(out, phase)
	}

	return out
}

// triggerWithoutPersons returns the trigger with no login of its last saver.
func triggerWithoutPersons(in *triggerResponse) *triggerResponse {
	if in == nil {
		return nil
	}

	return &triggerResponse{ID: in.ID, Saver: holdername.Other}
}

// breakGlassWithoutPersons returns the freeze that the job passed, with no text of
// the person who passed it.
func breakGlassWithoutPersons(in *breakGlassBody) *breakGlassBody {
	if in == nil {
		return nil
	}

	return &breakGlassBody{Reason: "", Freeze: in.Freeze}
}
