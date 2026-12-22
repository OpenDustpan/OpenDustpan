package jobs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

const (
	// maxApproveBody bounds the body of an approval. A verdict, a binding of
	// four short values and a comment of at most audit.MaxReasonLen characters
	// are far less.
	maxApproveBody = 16 << 10
	// maxBindingField bounds each text of the plan binding, in bytes.
	maxBindingField = 128
)

// errUnprocessable reports a body that is valid JSON with known fields, but
// with a value that the API refuses: a verdict that is not one of the two, a
// comment that audit.ValidateReason refuses, or a text of the plan binding that
// is too long or holds a hidden character.
var errUnprocessable = errors.New("request body holds a value that is not valid")

// approveBody is the body of the request that records the verdict of an
// approver. A field that is not in this type fails the request.
//
// The plan binding is what the approver saw: the plan, the SHA-256 of both of
// its parts, and the state version that it read. They are the id, the two
// sha256 values and the stateVersion of the plan in the job document. A
// rejection needs no binding.
type approveBody struct {
	Verdict     string       `json:"verdict"`
	PlanBinding *bindingBody `json:"planBinding"`
	Comment     string       `json:"comment"`
}

// bindingBody is the wire form of job.PlanBinding.
type bindingBody struct {
	Plan          string `json:"plan"`
	DisplaySHA256 string `json:"displaySha256"`
	ApplySHA256   string `json:"applySha256"`
	StateVersion  string `json:"stateVersion"`
}

// Reasons of the audit entries of the refusals of an approval. The entry never
// holds the text of the error.
const (
	reasonNoRequirement   = "no requirement of the phase holds the approver"
	reasonSelfApproval    = "the principal that started the job cannot approve it"
	reasonAuthStale       = "the approval of a destroy needs a fresh MFA step"
	reasonStepWindow      = "the fresh step of the approver does not meet the window of a requirement"
	reasonMachineNotNamed = "no requirement of the phase names the machine by its stable ID"
	reasonMachineWindow   = "a requirement with a fresh window accepts no machine"
	reasonNoApprover      = "this credential cannot approve a job"
	reasonAlreadyApproved = "the approver approved this phase already"
	reasonPlanChanged     = "the plan of the approval is not the stored plan"
	reasonPlanStale       = "the stored plan is too old or was redacted"
)

// classifyApproval maps the errors of the body and of the approval of a job.
// An error that no case knows goes to package problem.
func classifyApproval(err error) (problem.Problem, bool) {
	if tooLarge, ok := errors.AsType[*textbody.TooLargeError](err); ok {
		return problem.New(http.StatusRequestEntityTooLarge, errcode.RequestBodyTooLarge, tooLarge.Error(),
			errcode.Quantity("maxBytes", tooLarge.Limit)), true
	}

	switch {
	case errors.Is(err, textbody.ErrEmpty), errors.Is(err, textbody.ErrText), errors.Is(err, textbody.ErrJSON),
		errors.Is(err, textbody.ErrUnreadable):
		return problem.New(http.StatusBadRequest, errcode.RequestBodyInvalid,
			"send one JSON object with a known field set"), true
	case errors.Is(err, errUnprocessable):
		return problem.Refused(err, http.StatusUnprocessableEntity, errcode.JobInvalid), true
	case errors.Is(err, job.ErrSelfApproval):
		return problem.Refused(err, http.StatusForbidden, errcode.JobSelfApproval), true
	case errors.Is(err, job.ErrAuthStale):
		return problem.New(http.StatusForbidden, errcode.MFAFreshStepRequired, staleMessage(err)), true
	case errors.Is(err, job.ErrAlreadyApproved):
		return problem.Refused(err, http.StatusConflict, errcode.JobAlreadyApproved), true
	case errors.Is(err, job.ErrFinished):
		return problem.Refused(err, http.StatusConflict, errcode.JobFinished), true
	case errors.Is(err, job.ErrTransition):
		return problem.Refused(err, http.StatusConflict, errcode.JobNotAwaitingApproval), true
	case errors.Is(err, job.ErrPlanChanged):
		return problem.Refused(err, http.StatusConflict, errcode.JobPlanChanged), true
	case errors.Is(err, job.ErrPlanStale):
		return problem.Refused(err, http.StatusConflict, errcode.JobPlanStale), true
	case errors.Is(err, job.ErrConflict):
		return problem.Refused(err, http.StatusConflict, errcode.JobConflict), true
	}

	// Not a refusal of an approval: package problem answers the error.
	return problem.Pass()
}

// staleMessage returns the message for err, which wraps job.ErrAuthStale. A
// refusal of a machine names the requirement: a machine cannot give a step.
func staleMessage(err error) string {
	if errors.Is(err, job.ErrMachineWindow) {
		// Defense in depth: the service cuts the names of the requirements. This
		// clean stays so that a long name or a control character in the error
		// never reaches the answer, and it does not rely on the service.
		return refusal.Clean(problem.Detail(err, job.ErrMachineWindow), problem.MaxMessageBytes)
	}

	return freshMessage(err)
}

// freshMessage returns the message for err, which wraps job.ErrAuthStale. A
// refusal for the window of a requirement also wraps job.ErrStepWindow.
func freshMessage(err error) string {
	if errors.Is(err, job.ErrStepWindow) {
		return windowFreshMessage
	}

	return destroyFreshMessage
}

// approveJob answers POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/approvals
// with the job after the verdict. The route wrapper allowed job:read and
// job:approve on the unit of the job. The job service checks both again, and
// checks the state of the job, the approver, the plan and the MFA step of a
// destroy. With the setting on, the handler also checks the session step.
func (h *Handler) approveJob(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	if h.refuseDamaged(r.Context(), w, t) {
		return
	}

	h.approveVerdict(w, r, p, t)
}

// approveVerdict reads the verdict of the request and gives it to the job
// service, for a job that the server can read.
func (h *Handler) approveVerdict(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()

	// The route takes no idempotency key. Refuse it with an error, so the
	// server never ignores a key in silence.
	if len(apidesc.HeaderValues(r, idempotencyHeader)) > 0 {
		h.writeError(ctx, w, fmt.Errorf("%w: this route takes no Idempotency-Key", idempotency.ErrInvalidKey))

		return
	}

	var body approveBody

	err := textbody.Decode(w, r, maxApproveBody, &body)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	verdict, bound, err := checkApproveBody(&body)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	// One read of the setting for the request: the check and the answer use the
	// same value.
	freshRequired := h.freshGuard.Required(ctx)

	step := stepRequirement(freshRequired)
	actor := h.verdictActor(ctx, p, t, verdict, step)
	err = h.checkMachine(ctx, actor, t, verdict)
	if err == nil {
		err = h.checkDestroyFresh(actor, t, verdict, step)
	}

	if err == nil {
		err = checkWindowFresh(actor, t, verdict, step, h.clock())
	}

	if err != nil {
		h.recordApprovalRefusal(r, p, t, err)
		h.writeError(ctx, w, err)

		return
	}

	if !h.authorizeReject(w, r, p, t, verdict) {
		return
	}

	j, err := h.starter.Approve(ctx, actor, t.job.ID, verdict, bound, body.Comment)
	if err != nil {
		h.recordApprovalRefusal(r, p, t, err)
		h.writeError(ctx, w, err)

		return
	}

	// Defense in depth: the service records the verdict on the job of the
	// path. This check stays so that a job of another namespace never answers
	// under this one, whatever a port of the service gives back.
	if j.ID != t.job.ID || j.Spec.Unit.Namespace() != t.ns.Name {
		h.writeError(ctx, w, errOtherNamespace)

		return
	}

	setETag(w, &j)
	h.writeStartedJob(ctx, w, http.StatusCreated, &j, freshRequired)
}

// stepRequirement is the answer of the setting freshAuthEnabled that the
// handler read once for the request: true when a fresh step is required.
type stepRequirement bool

// Required uses the same policy decision for the proof and the response.
func (s stepRequirement) Required(context.Context) bool { return bool(s) }

// checkDestroyFresh returns the refusal of the approval of a destroy that the
// handler gives itself, or nil. It never refuses another verdict or another
// operation.
//
// Defense in depth: the service and the job store check the proof and the
// credential too. Refuse a missing or stale step before calling the service.
func (h *Handler) checkDestroyFresh(a job.Actor, t *target, v job.Verdict, step stepRequirement) error {
	if v != job.VerdictApprove || t.job.Spec.Operation != job.OperationDestroy {
		return nil
	}

	if !step {
		// Defense in depth: checkMachine, the service and the job store refuse
		// such a caller too. This check stays so that a workload, a job token or
		// an agent never gets the approval of a destroy without a step.
		if job.ApproverClassOf(a.Principal) == job.ApproverRefused {
			return job.ErrAuthStale
		}

		return nil
	}

	switch {
	case t.job.State.Terminal():
		return job.ErrFinished
	case t.job.State != job.StateAwaitingApproval:
		return job.ErrTransition
	case a.ConfirmAuth != job.ConfirmAuthMFA:
		return job.ErrAuthStale
	default:
		return nil
	}
}

// checkMachine refuses an approval by a caller that never approves, and by a
// machine that no waiting approval gate accepts by its stable ID. It never
// refuses a person in a session, another verdict, or a job that does not wait
// for approval: the service answers those.
//
// Defense in depth: the service, the job store and the count of the gates check
// the machine too. This check stays so that a machine that no requirement names
// never reaches a service that skips it. It relies on none of them.
func (h *Handler) checkMachine(ctx context.Context, a job.Actor, t *target, v job.Verdict) error {
	j := &t.job
	class := job.ApproverClassOf(a.Principal)

	if class == job.ApproverPerson || !waitsForApproval(j, v) {
		return nil
	}

	denied := func(err error) error {
		return &job.DeniedError{
			Action: identity.ActionJobApprove, Object: t.obj, Err: fmt.Errorf("%w: %w", identity.ErrDenied, err),
		}
	}

	if class != job.ApproverMachine {
		return denied(job.ErrApproverCredential)
	}

	if a.Principal.Subject == j.StartedBy {
		return job.ErrSelfApproval
	}

	// A phase with no approval gate waits for no approval: the service answers.
	gates := approvalGates(&j.Phases[j.Current])
	if len(gates) == 0 {
		return nil
	}

	if h.principals == nil {
		return denied(job.ErrMachineNotNamed)
	}

	id, err := h.principals.IDOf(ctx, a.Principal.Subject)
	if err != nil {
		return denied(fmt.Errorf("%w: %w", job.ErrAuthorizerFailed, err))
	}

	for i := range gates {
		if gates[i].AcceptsMachine(id) {
			return nil
		}
	}

	return job.MachineRefusal(id, gates, t.obj)
}

// approvalGates returns the gates of p that approvals fill.
func approvalGates(p *job.Phase) []job.Gate {
	return slices.DeleteFunc(slices.Clone(p.Gates), func(g job.Gate) bool { return g.Type == job.GateConfirmation })
}

// waitsForApproval reports whether v approves the job j, and j waits for it.
func waitsForApproval(j *job.Job, v job.Verdict) bool {
	return v == job.VerdictApprove && j.State == job.StateAwaitingApproval && j.Current >= 0 &&
		j.Current < len(j.Phases)
}

// checkWindowFresh refuses an approval whose step meets the window of no
// approval gate that waits. It never refuses another verdict, or a job that
// does not wait for approval: the service answers those. A gate with no window
// accepts each step, so the check then passes. With the setting freshAuthEnabled
// off, no window applies.
//
// Defense in depth: the service and the job store check the step against the
// window of each gate that the approval fills. This check stays so that a
// request with no step never reaches a service that skips it.
func checkWindowFresh(a job.Actor, t *target, v job.Verdict, step stepRequirement, now time.Time) error {
	j := &t.job
	if !bool(step) || !waitsForApproval(j, v) {
		return nil
	}

	// The service answers a self-approval and a repeat. A new step does not help
	// the caller there, so the refusal must not ask for one.
	if refusedAnyway(a.Principal.Subject, j) {
		return nil
	}

	windows := 0

	for i := range j.Phases[j.Current].Gates {
		g := &j.Phases[j.Current].Gates[i]
		if g.Type == job.GateConfirmation {
			continue
		}

		if g.AcceptsStep(a.ConfirmAuth, a.AuthAt, now) {
			return nil
		}

		windows++
	}

	if windows == 0 {
		return nil
	}

	return fmt.Errorf("%w: %w", job.ErrAuthStale, job.ErrStepWindow)
}

// refusedAnyway reports whether the service refuses the approval of subject for
// j whatever its step is: subject started j and no gate allows that, or subject
// approved the phase already. The caller checked the phase of j.
func refusedAnyway(subject string, j *job.Job) bool {
	p := &j.Phases[j.Current]

	if subject == j.StartedBy && !slices.ContainsFunc(p.Gates, func(g job.Gate) bool { return g.AllowSelf }) {
		return true
	}

	return slices.ContainsFunc(p.Approvals, func(ap job.Approval) bool {
		return ap.Subject == subject && ap.Verdict == job.VerdictApprove && ap.Gate != job.GateConfirmation
	})
}

// newDestroyFreshGuard returns the guard of the approval of a destroy. It
// supplies the requirement. The handler checks the actor of each request.
// A nil policy always requires the step.
func newDestroyFreshGuard(p freshstep.Policy) freshstep.Guard {
	if p == nil {
		p = freshstep.PolicyFunc(nil)
	}

	g, err := freshstep.NewGuard(p, func(context.Context, string) error { return job.ErrAuthStale })
	if err != nil {
		// NewGuard fails only on a nil policy or a nil check. The zero Guard
		// refuses each request (fail closed).
		return freshstep.Guard{}
	}

	return g
}

// authorizeReject checks job:cancel for a rejection by a person who is not the
// starter of the job. It writes the refusal and returns false when the action
// is not allowed.
//
// Defense in depth: the job service checks job:cancel for a rejection by a
// person that is not the starter. This check stays so that a service with a
// wrong authorizer cannot widen the route.
func (h *Handler) authorizeReject(
	w http.ResponseWriter, r *http.Request, p identity.Principal, t *target, verdict job.Verdict,
) bool {
	if verdict != job.VerdictReject || p.Subject == t.job.StartedBy {
		return true
	}

	ctx := r.Context()

	err := h.authz.Authorize(ctx, p, identity.ActionJobCancel, t.obj)
	if err == nil {
		return true
	}

	denied := &job.DeniedError{Action: identity.ActionJobCancel, Object: t.obj, Err: err}

	if errors.Is(err, identity.ErrDenied) {
		h.recordApprovalRefusal(r, p, t, denied)
	} else {
		denied.Err = fmt.Errorf("%w: %w: %w", identity.ErrDenied, job.ErrAuthorizerFailed, err)
		// A failed authorizer is not a refusal of policy. The entry says so.
		h.recordApprovalRefusal(r, p, t, denied)
	}

	h.writeError(ctx, w, denied)

	return false
}

// The refusal names the sign-in path and the ways to enroll a first factor.
// It contains no request data or authentication detail.
const destroyFreshMessage = "Destroy approval needs a fresh step. Sign in at /api/server/sign-in/{provider}?fresh=1. " +
	"With no factor, open the factor enrollment page. Use an email code, a Git host key, or an administrator code."

// windowFreshMessage is the refusal of an approval whose step is missing or
// older than the window of each requirement of the approver.
const windowFreshMessage = "The approval needs a newer fresh step. Sign in at " +
	"/api/server/sign-in/{provider}?fresh=1, then approve again. Read freshAuthSeconds of each gate in the job document."

// checkApproveBody is the check of the body at the boundary. It uses an
// allowlist for the verdict, the rules of the audit reason for the comment,
// and a bound for each text of the plan binding. It refuses a value and never
// changes it.
//
// Defense in depth: the job service checks the verdict and the comment again.
func checkApproveBody(b *approveBody) (job.Verdict, job.PlanBinding, error) {
	v := job.Verdict(b.Verdict)
	if v != job.VerdictApprove && v != job.VerdictReject {
		return "", job.PlanBinding{}, fmt.Errorf("%w: the verdict is %q, send approve or reject", errUnprocessable,
			refusal.Clean(b.Verdict, maxOperationEcho))
	}

	err := audit.ValidateReason(b.Comment)
	if err != nil {
		return "", job.PlanBinding{}, fmt.Errorf("%w: comment: %w", errUnprocessable, err)
	}

	var bound job.PlanBinding

	if pb := b.PlanBinding; pb != nil {
		for _, field := range []string{pb.Plan, pb.DisplaySHA256, pb.ApplySHA256, pb.StateVersion} {
			if len(field) > maxBindingField || !utf8.ValidString(field) ||
				strings.ContainsFunc(field, ident.IsHiddenRune) {
				return "", job.PlanBinding{}, fmt.Errorf(
					"%w: a text of planBinding is too long or holds a hidden character",
					errUnprocessable,
				)
			}
		}

		bound = job.PlanBinding{
			Plan: pb.Plan, DisplaySHA256: pb.DisplaySHA256, ApplySHA256: pb.ApplySHA256, StateVersion: pb.StateVersion,
		}
	}

	return v, bound, nil
}

// recordApprovalRefusal writes one audit entry for a refusal of an approval
// that is a decision of security: a denial of job:approve or job:cancel, an
// agent, the starter, a stale MFA step, and a plan that is not the stored one.
// A request that is not valid, a job that does not wait, and a version conflict
// write none. The entry names the denied action on the unit that the route found.
func (h *Handler) recordApprovalRefusal(r *http.Request, p identity.Principal, t *target, err error) {
	reason, ok := approvalRefusalReason(err)
	if !ok {
		return
	}

	action := identity.ActionJobApprove
	var denied *job.DeniedError
	if errors.As(err, &denied) && denied.Action != "" {
		action = denied.Action
	}

	h.guard.Record(r.Context(), r, p, refusal.Denial{
		Action: action, Object: t.obj, Reason: reason, ReasonWithin: nil, Window: 0,
	})
}

// approvalRefusals returns the reason of the audit entry for each refusal of an
// approval. The first error that matches decides: an error that wraps another
// error of the list stands before it.
func approvalRefusals() []approvalRefusal {
	return []approvalRefusal{
		{job.ErrMachineNotNamed, reasonMachineNotNamed},
		{job.ErrApproverCredential, reasonNoApprover},
		{job.ErrMachineWindow, reasonMachineWindow},
		{job.ErrNoRequirement, reasonNoRequirement},
		// A failed authorizer is not a refusal of policy.
		{job.ErrAuthorizerFailed, refusal.ReasonFailed},
		{identity.ErrDenied, refusal.ReasonPolicy},
		{job.ErrAgentDenied, reasonAgentDenied},
		{job.ErrSelfApproval, reasonSelfApproval},
		{job.ErrStepWindow, reasonStepWindow},
		{job.ErrAuthStale, reasonAuthStale},
		{job.ErrAlreadyApproved, reasonAlreadyApproved},
		{job.ErrPlanChanged, reasonPlanChanged},
		{job.ErrPlanStale, reasonPlanStale},
	}
}

// approvalRefusal is the reason of the audit entry for an error.
type approvalRefusal struct {
	err    error
	reason string
}

// approvalRefusalReason returns the reason for the audit entry of err, and
// false for an error that is not a refusal of security.
func approvalRefusalReason(err error) (string, bool) {
	for _, r := range approvalRefusals() {
		if errors.Is(err, r.err) {
			return r.reason, true
		}
	}

	return "", false
}
