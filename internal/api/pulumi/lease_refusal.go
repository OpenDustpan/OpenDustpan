package pulumi

import (
	"errors"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
)

// leaseRequest is the kind of a lease request, as the audit entry of its refusal
// names it. It is never a value of the client.
type leaseRequest string

const (
	leaseCheckpoint leaseRequest = "checkpoint"
	leaseJournal    leaseRequest = "journal"
	leaseRenewal    leaseRequest = "renewal"
	leaseEvents     leaseRequest = "events"
	leaseEnd        leaseRequest = "end"
)

// leaseRefusal names a lease request that the update service refused.
type leaseRefusal struct {
	call    LeaseCall
	request leaseRequest
}

// writeLeaseError answers the error of a lease request. When the job that
// started the update lost its claim, it first writes the audit entry of the
// refusal, so that a person who examines the stack sees that the job tried to
// write after its end: the state can then miss changes that the job made.
func (h *Handler) writeLeaseError(w http.ResponseWriter, r *http.Request, l leaseRefusal, err error) {
	if errors.Is(err, stack.ErrJobClaimEnded) {
		h.auditJobClaimEnded(r, l)
	} else if errors.Is(err, stack.ErrJobWrite) {
		h.auditJobLeaseRefusal(r, l)
	}

	h.writeError(r.Context(), w, err)
}

// auditJobClaimEnded writes the denied entry of l. The request has only a lease
// token, so the entry names the creator, the access token and the job of the
// update. The refusal stays when the entry is lost: a lost entry is logged and
// counted.
func (h *Handler) auditJobClaimEnded(r *http.Request, l leaseRefusal) {
	ctx := r.Context()

	obj, err := unitObject(l.call.Ref)
	if err != nil {
		h.failAudit(ctx)

		return
	}

	u, err := h.updates.Get(ctx, l.call.Ref, l.call.ID)
	if err != nil {
		h.failAudit(ctx)

		return
	}

	// The recorder writes nothing for an empty subject, and reports no failure.
	if u.CreatedBy == "" {
		h.failAudit(ctx)

		return
	}

	p := identity.Principal{
		Subject: u.CreatedBy, DisplayName: "", Admin: false, TokenID: u.TokenID, TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "",
		Credential: identity.CredentialJobToken, JobID: u.JobID,
	}

	// One key for each kind of request: a flood of renewals must not hide a
	// refused write of state in the same window.
	// The recorder logs and counts a failed append. After repeated failures it
	// pauses, and the log line of the pause stands for the entries of the pause.
	h.guard.RecordVersion(ctx, r, p, refusal.Denial{
		Action: identity.ActionUnitWrite, Object: obj,
		Reason:       "the job phase that started the update ended: refused " + string(l.request),
		ReasonWithin: nil, Window: 0,
	}, refusal.VersionKey{
		Hint: refusal.KeyHint{
			Code:     "job-claim-ended/" + string(l.request),
			ByClient: false,
		},
		Version: l.call.ID.String(),
	})
}
