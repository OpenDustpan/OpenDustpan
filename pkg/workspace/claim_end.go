package workspace

import (
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Causes that a claim end records in its audit entry.
const (
	// ClaimEndedByJob is the cause of an end that follows the end of the job
	// of the claim.
	ClaimEndedByJob = "the job ended"
	// ClaimEndedByExpiry is the cause of an end by lease expiry.
	ClaimEndedByExpiry = "the lease expired"
	// ClaimEndedByLostRun is the cause of an end that follows the end of the
	// durable claim of the current phase of the job: the runner stopped, its
	// lease expired or it gave the job back, and the job did not end.
	ClaimEndedByLostRun = "the durable claim of the job ended"
	// ClaimEndedByNewPlan is the cause of an end that follows a new plan of the
	// job of the claim: the job registered a claim for its newer plan.
	ClaimEndedByNewPlan = "the job planned again"
	// ClaimEndedByWholeClaim is the cause of an end that follows the claim of the
	// whole workspace that the server makes for the same plan of the job.
	ClaimEndedByWholeClaim = "the server claimed the whole workspace for the job"
)

// ValidClaimEndCause reports whether cause is one of the causes of an
// automatic end of a claim. Each other text is refused, so that an audit
// entry never holds a cause that the code did not write.
func ValidClaimEndCause(cause string) bool {
	switch cause {
	case ClaimEndedByJob, ClaimEndedByExpiry, ClaimEndedByLostRun, ClaimEndedByNewPlan, ClaimEndedByWholeClaim:
		return true
	default:
		return false
	}
}

// SupersededCause returns the cause of the end of a claim of a job for the plan
// old, when the claim for the plan next replaces it.
func SupersededCause(old, next string) string {
	if old == next {
		return ClaimEndedByWholeClaim
	}

	return ClaimEndedByNewPlan
}

// ClaimEnd names one automatic end of a claim: where it was, which claim and
// job, why it ended and when.
type ClaimEnd struct {
	Namespace namespace.Name
	Workspace Name
	ClaimID   string
	JobID     string
	Cause     string
	At        time.Time
}

// ClaimEndEntry returns the audit entry of the automatic end of a claim: the
// server subject, the action that registered the claim, the unit, the claim,
// the job and the cause. The adapters of ClaimStore, and the store of jobs,
// append it in the transaction that ends the claim, so no claim ends without
// its record. The entry holds IDs and names, never a secret.
func ClaimEndEntry(c *ClaimEnd) (audit.Entry, error) {
	// Defense in depth: the registry checks the cause before the store is
	// called, and each store passes only a cause of the code. This check stays
	// so that a new caller of a store cannot write another text into the
	// reason of the entry, and it does not rely on them.
	if !ValidClaimEndCause(c.Cause) {
		return audit.Entry{}, fmt.Errorf("%w: unknown cause of the end of claim %s", ErrClaimInvalid, c.ClaimID)
	}

	unit, err := identity.UnitObject("opentofu", c.Namespace, c.Workspace.String())
	if err != nil {
		return audit.Entry{}, fmt.Errorf("unit of the claim %s: %w", c.ClaimID, err)
	}

	end := "accepted"
	to := string(ClaimEnded)

	return audit.Entry{
		At: c.At.UTC(), Namespace: c.Namespace, Subject: history.ServerSubject, IDPSubject: "", TokenID: "",
		Action: string(identity.ActionUnitClaimRegister), Object: unit.String(), Version: "", ValuePath: "",
		ValueCount: nil,
		Changes: []audit.Change{
			{Key: "state", Old: &end, New: to, Layer: "", TakesEffect: ""},
		},
		SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: c.ClaimID, PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: audit.PrincipalKindService, JobID: c.JobID,
		Reason: "claim ended: " + c.Cause, Origin: nil,
	}, nil
}

// ClaimRefusalEntry returns the audit entry of the refusal of a claim: the
// server subject, the unit, the refused claim, the job, the blocking claim, and
// the overlapping address or the strict case. The registry appends it in the transaction that
// stores the refused claim, so no refusal goes without its record. The address
// is in a change, not in the reason, so that a hostile address cannot make the
// reason invalid.
func ClaimRefusalEntry(ns namespace.Name, ws Name, c *Claim, at time.Time) (audit.Entry, error) {
	unit, err := identity.UnitObject("opentofu", ns, ws.String())
	if err != nil {
		return audit.Entry{}, fmt.Errorf("unit of the claim %s: %w", c.ID, err)
	}

	return audit.Entry{
		At: at.UTC(), Namespace: ns, Subject: history.ServerSubject, IDPSubject: "", TokenID: "",
		Action: string(identity.ActionUnitClaimRegister), Object: unit.String(), Version: "", ValuePath: "",
		ValueCount: nil,
		Changes: []audit.Change{
			{Key: "state", Old: nil, New: string(ClaimRefused), Layer: "", TakesEffect: ""},
			{Key: "blockerId", Old: nil, New: c.BlockerID, Layer: "", TakesEffect: ""},
			{Key: "overlapAddress", Old: nil, New: c.OverlapAddress, Layer: "", TakesEffect: ""},
			{Key: "refusalCase", Old: nil, New: string(c.RefusalCase), Layer: "", TakesEffect: ""},
			{Key: "strictCase", Old: nil, New: string(c.StrictCase), Layer: "", TakesEffect: ""},
		},
		SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: c.ID, PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: audit.PrincipalKindService, JobID: c.JobID,
		Reason: "claim " + c.ID + " refused: blocked by claim " + c.BlockerID, Origin: nil,
	}, nil
}
