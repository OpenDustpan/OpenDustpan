package jobs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
)

const (
	// planRevealPath is the path of the readable plan with its plain values.
	planRevealPath = jobPath + "/plan/reveal"
	// maxPlanRevealBody bounds the body of a reveal, in bytes. The body holds
	// one ID, one number and one page token.
	maxPlanRevealBody = 8 << 10
	// planRevealReadTimeout is the longest time that the read of the body takes.
	planRevealReadTimeout = 10 * time.Second
	// reasonRevealStale is the reason of the audit entry of a reveal without a
	// fresh step.
	reasonRevealStale = "the reveal of a plan needs a fresh authentication step"
)

var (
	errPlanReplaced = errors.New("the job has another plan than the request names: read the summary of the plan again")
	errRevealStale  = errors.New(
		"the plain values of a plan need a console session with a fresh authentication step: " +
			"sign in again in the console with a passkey, with a second factor or with single sign-on",
	)
	errRevealAudit = errors.New("the audit entry of the reveal was not written")
)

// planRevealBody is the body of the request for the plain values of a plan. A
// field that is not in this type fails the request.
type planRevealBody struct {
	// Plan is the ID of the plan that the person looks at.
	Plan string `json:"plan"`
	// PageSize is the largest number of changes on the page. No value takes
	// the default.
	PageSize  *int   `json:"pageSize,omitempty"`
	PageToken string `json:"pageToken,omitempty"`
}

// planRevealRoute returns the route that answers a stored plan with its plain
// values.
func (h *Handler) planRevealRoute() Route {
	return Route{
		Method: http.MethodPost, Path: planRevealPath,
		Scope: ScopeAuthorized, Reads: []identity.Action{identity.ActionJobRead},
		Actions: []identity.Action{identity.ActionJobReadPlans, identity.ActionUnitReadSecrets},
		Filters: nil, Writes: nil, IdempotencyKey: false, ETag: false, ServesDamaged: false,
		Resolve: h.resolveJob, Serve: h.revealPlan,
	}
}

// revealPlan answers POST .../jobs/{job_id}/plan/reveal with one page of the
// summary of the stored plan, with its plain values. The route wrapper allowed
// job:read, job:read-plans and unit:read-secrets on the unit of the job. The
// handler writes the audit entry before it answers. Without the entry, it
// answers no value.
func (h *Handler) revealPlan(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()

	// Each answer is no-store, the errors too.
	w.Header().Set("Cache-Control", noStore)

	if h.refuseDamaged(ctx, w, t) {
		return
	}

	// The read of the body comes before the check of the step. A slow body must
	// not keep an old step fresh.
	planID, page, err := readRevealBody(w, r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if err = h.checkRevealFresh(ctx, p, t); err != nil {
		h.recordRevealDenial(r, p, t)
		h.writeError(ctx, w, err)

		return
	}

	// The slot covers the write of the answer too, because the answer can be as
	// large as the plan. A slow request body holds no slot.
	release, ok := h.planReads.acquire(p.Subject)
	if !ok {
		h.writeError(ctx, w, errPlanBusy)

		return
	}

	defer release()

	answer, err := h.revealAnswer(ctx, t, planID, page)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if err = h.recordReveal(r, p, t, answer.PlanBinding.Plan); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.writePlan(ctx, w, answer)
}

// revealAnswer reads the plan planID with its plain values.
func (h *Handler) revealAnswer(
	ctx context.Context, t *target, planID string, page planPage,
) (*planSummaryResponse, error) {
	plan, err := storedPlan(&t.job)
	if err != nil {
		return nil, err
	}

	// The person asks for the values of the plan on the screen, and never of
	// a plan that took its place.
	if planID != plan.ID {
		return nil, errPlanReplaced
	}

	revealer, ok := h.planRevealers[t.obj.Tool()]
	if !ok {
		return nil, errPlanFormat
	}

	answer, err := h.readPlanPage(ctx, t, plan, page, revealer.Reveal)
	if err != nil {
		return nil, err
	}

	answer.Revealed = true

	return answer, nil
}

// readRevealBody returns the plan and the page that the request asks for.
func readRevealBody(w http.ResponseWriter, r *http.Request) (string, planPage, error) {
	var none planPage

	// The route takes no idempotency key. Refuse it with an error, so the
	// server never ignores a key in silence.
	if len(apidesc.HeaderValues(r, idempotencyHeader)) > 0 {
		return "", none, fmt.Errorf("%w: this route takes no Idempotency-Key", idempotency.ErrInvalidKey)
	}

	rc := http.NewResponseController(w)

	// The grants of the caller were checked before the body. The time limit
	// keeps that check recent.
	err := rc.SetReadDeadline(time.Now().Add(planRevealReadTimeout))
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		return "", none, fmt.Errorf("set the time limit of the body: %w", err)
	}

	var body planRevealBody

	err = textbody.Decode(w, r, maxPlanRevealBody, &body, textbody.Object())
	if err != nil {
		return "", none, err
	}

	// The connection can serve another request.
	err = rc.SetReadDeadline(time.Time{})
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		return "", none, fmt.Errorf("remove the time limit of the body: %w", err)
	}

	if body.Plan == "" {
		return "", none, fmt.Errorf("%w: plan must be the ID of the plan", errUnprocessable)
	}

	size := defaultPageSize

	if body.PageSize != nil {
		size, err = parsePageSize(strconv.Itoa(*body.PageSize))
		if err != nil {
			return "", none, fmt.Errorf("%w: pageSize must be a number from 1 to %d", errUnprocessable, maxPageSize)
		}
	}

	page, err := parsePlanToken(body.PageToken, size)

	return body.Plan, page, err
}

// checkRevealFresh refuses a reveal without a fresh authentication step when
// the installation asks for one. An access token never gives a step, also when
// the request holds the cookie of a session.
//
// Defense in depth: proofOf gives a proof only for the session of a person.
// The checks of the principal stay so that a proof never serves another
// credential.
func (h *Handler) checkRevealFresh(ctx context.Context, p identity.Principal, t *target) error {
	if !h.freshGuard.Required(ctx) {
		return nil
	}

	proof := t.proof
	if proof == nil || p.Kind != identity.KindPerson || p.Credential != identity.CredentialSession ||
		p.TokenID != "" || !sessionauth.Fresh(h.clock(), proof.at, proof.window) {
		return errRevealStale
	}

	return nil
}

// recordRevealDenial writes the entry of a reveal without a fresh step. The
// entry names the job and its plan.
func (h *Handler) recordRevealDenial(r *http.Request, p identity.Principal, t *target) {
	version := ""
	if plan, err := storedPlan(&t.job); err == nil {
		version = plan.ID
	}

	h.guard.RecordVersion(r.Context(), r, p, refusal.Denial{
		Action: identity.ActionUnitReadSecrets, Object: t.obj,
		Reason: reasonRevealStale + ", job " + string(t.job.ID), ReasonWithin: nil, Window: 0,
	}, refusal.VersionKey{Hint: refusal.KeyHint{Code: "plan-reveal-stale", ByClient: false}, Version: version})
}

// recordReveal writes the audit entry of a reveal of the plan. The value path
// is empty, because the reveal is of the whole document.
func (h *Handler) recordReveal(r *http.Request, p identity.Principal, t *target, plan string) error {
	ctx := r.Context()
	facts := requestfacts.Read(r, sessionauth.AuditChannel(r, channelHeader))

	_, err := h.audit.Append(ctx, t.ns.Fence(), audit.Entry{
		At: time.Now().UTC(), Namespace: t.ns.Name, Subject: p.Subject, IDPSubject: "", TokenID: p.TokenID,
		Action: string(identity.ActionUnitReadSecrets), Object: t.obj.String(), Version: plan, ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: facts.SourceIP(), UserAgent: facts.UserAgent(),
		Channel: facts.Channel(), Kind: audit.KindReveal, Outcome: audit.OutcomeSuccess,
		RequestID: facts.RequestID(), ObjectID: t.obj.UnitID(), PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, Reason: "plain values of the plan of job " + string(t.job.ID),
		PrincipalKind: string(p.Kind), JobID: p.JobID, Origin: nil,
	})
	if err != nil {
		faultlog.LogFault(ctx, h.logger, "reveal audit append failed", faultlog.Cause(err), "reveal.audit")

		if h.onAuditFailure != nil {
			h.onAuditFailure()
		}

		return errRevealAudit
	}

	return nil
}
