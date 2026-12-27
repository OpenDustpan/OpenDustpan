package runnerapi

import (
	"context"
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// stepReportKeyKind starts the kind of the limiter keys of the reports of a step
// end. The step follows it. The action of the key tells the reports of one step
// apart.
const stepReportKeyKind = "runner:step-report"

// stepReportKey returns the limiter key of the report with the action, for one
// step of the session of c. A held count goes to the installation log, with the job
// of the claim.
func stepReportKey(c *call, sp *sessionPhase, action identity.Action, step string) denylimit.Key {
	return denylimit.Key{
		Principal: c.session.ID, Action: string(action), Kind: stepReportKeyKind + ":" + step,
		Scope: handoffScope(""),
	}.ForJob(string(sp.claim.Job))
}

// recordStepReport calls write, which appends the entries of one report of a
// step end. key names the step and the report. suppressed is the
// number of earlier ends of the step whose report has no entry.
//
// A launcher can send the same step end again and again, and each one stores.
// So the limiter lets one end of a step write its entries in each window: a
// launcher that repeats the end does not fill the log. A failed append gives the
// write back and returns an error: the launcher sends the end again, and
// the retry writes each entry.
func (h *Handler) recordStepReport(
	r *http.Request, key denylimit.Key, write func(ctx context.Context, suppressed int) error,
) error {
	// A launcher can close the connection between two appends. With the context
	// of the request, that append would fail and give the write of the limiter
	// back, so aborted ends would fill the log. Only the store or the timeout
	// can make these appends fail.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), handoffAuditTimeout)
	defer cancel()

	decision := h.limiter.Allow(key)

	defer h.flushHandoffPending(ctx, r, decision.Flush)

	if !decision.Write {
		return nil
	}

	suppressed := decision.Suppressed
	if decision.Overflow {
		// The table of the limiter is full: its count stands for the reports
		// of other keys, so it gets an entry of its own below.
		suppressed = 0
	}

	if err := write(ctx, suppressed); err != nil {
		h.limiter.Release(key, decision)

		return fmt.Errorf("%w: append the entries of a step report: %w", namespace.ErrUnavailable, err)
	}

	// The entry of the count comes after the report. Before it, each retry of a
	// report that fails would write one more. When this entry fails, the limiter
	// keeps the count, and a later flush writes it.
	if decision.Overflow && decision.Suppressed > 0 {
		h.flushHandoffPending(ctx, r, []denylimit.Pending{{
			Key: key, Suppressed: decision.Suppressed, Overflow: true, Network: "", First: "",
		}})
	}

	return nil
}

// furtherReports returns the end of the reason of an entry for the earlier step
// ends that have no entry, or no text for none.
func furtherReports(suppressed int) string {
	if suppressed == 0 {
		return ""
	}

	return fmt.Sprintf("; %d further reports since the last entry", suppressed)
}

// appendStepReport appends the entry e of a report of a step end, with the
// fence of the namespace of the pool. It uses ctx and not the context of r.
func (h *Handler) appendStepReport(ctx context.Context, r *http.Request, sp *sessionPhase, e audit.Entry) error {
	fence, err := h.fenceOf(r.WithContext(ctx), sp.pool.Namespace)
	if err != nil {
		return err
	}

	if _, err = h.audit.Append(ctx, fence, e); err != nil {
		return fmt.Errorf("append entry: %w", err)
	}

	return nil
}
