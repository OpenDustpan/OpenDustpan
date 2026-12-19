package runnerapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/runner"
)

// changeOperation is the key of the change that names the operation of a
// released claim.
const changeOperation = "operation"

// errNoReleaseAudit is the error of a handler that has no audit store, so it
// cannot record a released claim.
var errNoReleaseAudit = errors.New("the server has no audit store for the entry of a released claim")

// recordClaimRelease writes the entry claim-released after a plain release:
// the runner, the operation and the reason that the runner sent. The reason
// goes through runner.SafeReleaseReason. An append error is logged and
// returned, and the release stays. The append uses a context that the end of
// the request does not stop.
//
// Defense in depth: checkRelease refuses a reason that runner.CheckReleaseReason
// refuses before the release. The record cleans the reason again so that a new
// caller that skips the check writes no CR, LF, control rune or long text.
func (h *Handler) recordClaimRelease(r *http.Request, rn *runner.Runner, claim durable.Claim, reason string) error {
	// Defense in depth: NewHandler refuses a handler with no audit store. This
	// check stays so that a handler built another way never releases a claim
	// with no record of it.
	if h.audit == nil {
		return errNoReleaseAudit
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), refusalAuditTimeout)
	defer cancel()

	fence, err := h.fenceOf(r, rn.Namespace)
	if err != nil {
		faultlog.LogFault(ctx, h.logger, "no entry for a released claim: the fence failed", faultlog.Cause(err),
			"runnerapi.claim-released")

		return err
	}

	safe := runner.SafeReleaseReason(reason)

	e := h.entry(r, rn.Namespace, rn.ID, runner.AuditRules()[runner.EventClaimReleased], h.now())
	e.Outcome = audit.OutcomeSuccess
	e.Reason = safe
	e.Changes = []audit.Change{
		auditChange(changeEvent, string(runner.EventClaimReleased)),
		auditChange(changeOperation, string(claim.Operation)),
		auditChange(changeReason, safe),
	}

	if _, err = h.audit.Append(ctx, fence, e); err != nil {
		faultlog.LogFault(ctx, h.logger, "audit append failed for a released claim, and the release stays",
			faultlog.Cause(err), "runnerapi.claim-released")

		if h.onAuditErr != nil {
			h.onAuditErr()
		}

		return fmt.Errorf("append entry of a released claim: %w", err)
	}

	return nil
}
