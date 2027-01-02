package runnerapi

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// The reasons of a refused plan of an apply phase. The audit entry holds one
// of them and no text from the stored plan.
const (
	planRefusedJob       = "job-mismatch"
	planRefusedNamespace = "namespace-mismatch"
	planRefusedOperation = "operation-mismatch"
	planRefusedMissing   = "no-plan"
	planRefusedRedacted  = "plan-redacted"
	planRefusedInvalid   = "plan-invalid"
)

// maxPlanIDSegment is the longest part of a plan ID after its prefix.
const maxPlanIDSegment = 64

// planRefusalError is the error of a plan that a session must not get. Code is
// one of the planRefused reasons.
type planRefusalError struct {
	code string
	err  error
}

func (e *planRefusalError) Error() string { return e.err.Error() }

func (e *planRefusalError) Unwrap() error { return e.err }

// refusePlan returns a planRefusalError with the code and the error err.
func refusePlan(code string, err error) error {
	return &planRefusalError{code: code, err: err}
}

// checkPlanBinding checks that the job j is the job of the claim of sp, that
// its unit is in the namespace of the pool of the runner, and that the phase
// of the claim belongs to the operation of the session. A failed check returns
// a planRefusalError that wraps runner.ErrClaimLost.
//
// Defense in depth: the server records the job and the phase of each claim,
// and a pool runs only the jobs of its own namespace. This check does not rely
// on them: it stops a plan of another job, phase or namespace before it goes
// to a launcher.
func checkPlanBinding(j *job.Job, sp *sessionPhase, operation string) error {
	switch {
	case j.ID != sp.claim.Job:
		return refusePlan(planRefusedJob, fmt.Errorf("%w: the job is not the job of the claim", runner.ErrClaimLost))
	case j.Spec.Unit.Namespace() != sp.pool.Namespace || j.Spec.Unit.Namespace() != sp.claim.Fence.Namespace:
		return refusePlan(planRefusedNamespace,
			fmt.Errorf("%w: the job is not in the namespace of the runner", runner.ErrClaimLost))
	case sp.claim.Phase < 0 || sp.claim.Phase >= len(j.Phases) ||
		j.Phases[sp.claim.Phase].Operation != operation:
		return refusePlan(planRefusedOperation,
			fmt.Errorf("%w: the phase is not the phase of the operation", runner.ErrClaimLost))
	default:
		return nil
	}
}

// appliesPlan reports whether the phase at index phase of j, of the kind
// kind, applies a plan: it is an apply phase, and the phase right before it is
// a plan phase. The dispatch of an apply phase checks the plan of the same
// phase. An apply phase with no plan phase before it, such as a refresh,
// applies no plan.
func appliesPlan(j *job.Job, kind job.PhaseKind, phase int) bool {
	return kind == job.PhaseApply && phase >= 1 && phase <= len(j.Phases) && j.Phases[phase-1].Kind == job.PhasePlan
}

// assignmentPlan returns the plan that the apply phase at index phase of j
// applies, with the kind, the size and the hash of each part. The caller
// calls it only when appliesPlan is true. The plan comes from the job of the
// claim, never from the request. GET /session/plan/parts/{part} reads the
// same plan, and the launcher checks each part against the hash. A plan that
// is missing, redacted or not valid returns a planRefusalError that wraps
// job.ErrPlanStale.
func assignmentPlan(j *job.Job, phase int) (protocol.Plan, error) {
	ref := planToApply(j, phase)
	if ref == nil {
		return protocol.Plan{}, refusePlan(planRefusedMissing, fmt.Errorf("%w: %w", job.ErrPlanStale, job.ErrNoPlan))
	}

	// Defense in depth: checkStoredPlan refuses no plan too. This check stays
	// so that the copy below never reads a plan that is not there.
	if err := checkStoredPlan(ref); err != nil {
		return protocol.Plan{}, err
	}

	parts := make([]protocol.PlanPart, 0, len(ref.Parts))
	for _, p := range ref.Parts {
		parts = append(parts, protocol.PlanPart{Kind: string(p.Kind), Size: p.Size, SHA256: p.SHA256})
	}

	return protocol.Plan{ID: ref.ID, Parts: parts, ApplyPath: applyPath(j.Spec.Steps)}, nil
}

// applyPath returns the path of the one output plan-apply that the steps of
// the plan phase declare. It returns "" when they declare none or more than
// one, or when the path is not valid: a launcher refuses a plan with no path.
//
// Defense in depth: the start of a job checks each output path. This check does
// not rely on it: a path that another version stored, or that changed in the
// database, does not go to a launcher.
func applyPath(steps []job.Step) string {
	found := ""

	for i := range steps {
		if steps[i].Phase != job.PhasePlan {
			continue
		}

		for _, o := range steps[i].Outputs {
			if o.Kind != job.OutputPlanApply {
				continue
			}

			if found != "" || !job.ValidOutputPath(o.Path()) {
				return ""
			}

			found = o.Path()
		}
	}

	return found
}

// checkStoredPlan checks the stored plan ref of an apply phase with an
// allowlist: a plan exists and is not redacted, its ID is the plan prefix
// and 1 to 64 characters a-z, 0-9 and '-'. Each part has a kind of a
// plan, no other part has the same kind, its size is 0 to job.MaxPlanPart,
// and its SHA-256 is lowercase hex. The part plan-apply is present, so a plan
// has one or two parts. A failed check returns a
// planRefusalError that wraps job.ErrPlanStale. The error holds no text of ref.
//
// Defense in depth: the recorder checks the parts when it stores the plan, and
// the dispatch of the apply phase checks that the plan exists. This check does
// not rely on them: a row that another version wrote, or that changed in the
// database, does not go to a launcher.
func checkStoredPlan(ref *job.PlanRef) error {
	if ref == nil {
		return refusePlan(planRefusedMissing, fmt.Errorf("%w: %w", job.ErrPlanStale, job.ErrNoPlan))
	}

	if !ref.RedactedAt.IsZero() {
		return refusePlan(planRefusedRedacted, fmt.Errorf("%w: the plan to apply was redacted", job.ErrPlanStale))
	}

	invalid := refusePlan(planRefusedInvalid, fmt.Errorf("%w: the stored plan to apply is not valid", job.ErrPlanStale))

	if !validPlanID(ref.ID) {
		return invalid
	}

	seen := make(map[job.OutputKind]bool, len(ref.Parts))

	for i := range ref.Parts {
		p := &ref.Parts[i]
		if !validPlanPart(p) || seen[p.Kind] {
			return invalid
		}

		seen[p.Kind] = true
	}

	if !seen[job.OutputPlanApply] {
		return invalid
	}

	return nil
}

// validPlanPart reports whether p has the kind of a plan, a size from 0 to
// job.MaxPlanPart and a SHA-256 in lowercase hex.
func validPlanPart(p *job.PlanPart) bool {
	return (p.Kind == job.OutputPlanDisplay || p.Kind == job.OutputPlanApply) &&
		p.Size >= 0 && p.Size <= job.MaxPlanPart && job.ValidHash(p.SHA256)
}

// validPlanID reports whether id is job.PlanIDPrefix followed by 1 to
// maxPlanIDSegment characters a-z, 0-9 and '-'.
func validPlanID(id string) bool {
	if len(id) <= len(job.PlanIDPrefix) || id[:len(job.PlanIDPrefix)] != job.PlanIDPrefix {
		return false
	}

	rest := id[len(job.PlanIDPrefix):]
	if len(rest) > maxPlanIDSegment {
		return false
	}

	for _, c := range []byte(rest) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}

	return true
}

// recordPlanRefusal writes the denied audit entry of a refused plan of an
// apply phase and returns err. The entry is in the namespace of the pool of
// the runner, and its reason holds the code of the refusal, the job of the
// claim and the phase. It holds no text of the stored plan. An error that is
// not a planRefusalError writes no entry.
func (h *Handler) recordPlanRefusal(r *http.Request, sp *sessionPhase, runnerID string, err error) error {
	ref, ok := errors.AsType[*planRefusalError](err)
	if !ok {
		return err
	}

	reason := fmt.Sprintf("plan refused: reason %s; phase %d", ref.code, sp.claim.Phase)
	h.recordAssignmentRefusal(r, sp, runnerID, reason)
	return err
}

// recordAssignmentRefusal attributes the denial to the runner of the verified handoff.
func (h *Handler) recordAssignmentRefusal(r *http.Request, sp *sessionPhase, runnerID, reason string) {
	p := identity.Principal{
		Subject: runnerID, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "",
		JobID: string(sp.claim.Job),
	}

	h.refusals.Record(r.Context(), r, p, refusal.Denial{
		Action: actionSessionRefused, Object: identity.NamespaceObject(sp.pool.Namespace),
		Reason:       reason,
		ReasonWithin: nil, Window: 0,
	})
}

// fillPlan sets the plan of the assignment a of the phase of sp. A phase that
// applies no plan keeps no plan. A refused plan writes the denied audit entry,
// sets nothing and returns the error.
func (h *Handler) fillPlan(
	r *http.Request,
	j *job.Job,
	sp *sessionPhase,
	sess *runner.Session,
	a *protocol.Assignment,
) error {
	if sp.claim.Phase < 0 || sp.claim.Phase >= len(j.Phases) ||
		!appliesPlan(j, j.Phases[sp.claim.Phase].Kind, sp.claim.Phase) {
		return nil
	}

	if err := checkPlanBinding(j, sp, sess.Operation); err != nil {
		return h.recordPlanRefusal(r, sp, sess.Runner, err)
	}

	p, err := assignmentPlan(j, sp.claim.Phase)
	if err != nil {
		return h.recordPlanRefusal(r, sp, sess.Runner, err)
	}

	a.Plan = &p

	return nil
}

// checkedPlanToApply returns the plan that the phase of sp applies, for the
// read of a part. It returns runner.ErrNotFound when there is none. A job that
// is not bound to the claim, and a stored plan that is not valid, write the
// denied audit entry and return the error.
func (h *Handler) checkedPlanToApply(
	r *http.Request, j *job.Job, sp *sessionPhase, sess *runner.Session,
) (*job.PlanRef, error) {
	if err := checkPlanBinding(j, sp, sess.Operation); err != nil {
		return nil, h.recordPlanRefusal(r, sp, sess.Runner, err)
	}

	plan := planToApply(j, sp.claim.Phase)
	if plan == nil {
		return nil, fmt.Errorf("%w: job %s has no plan to apply", runner.ErrNotFound, j.ID)
	}

	// The headers of the read hold the size and the hash of the stored plan,
	// so a plan that is not valid sends nothing.
	if err := checkStoredPlan(plan); err != nil {
		return nil, h.recordPlanRefusal(r, sp, sess.Runner, err)
	}

	return plan, nil
}
