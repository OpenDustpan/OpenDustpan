package refusal

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
)

// Reasons of the audit entries of the refusals of a start. An entry never
// holds the text of the error.
const (
	reasonStartPolicy         = "policy denied the job"
	reasonStartAgent          = "an agent cannot do this"
	reasonStartFrozen         = "a change freeze is active"
	reasonStartNoFreeze       = "the server cannot read the freezes"
	reasonStartLimit          = "too many open jobs"
	reasonStartGate           = "an enforced gate covers the unit"
	reasonStartUnsupported    = "the server cannot start this job"
	reasonStartUnavailable    = "the approval defaults need more than a job enforces"
	reasonStartNoSourceFilter = "the server cannot read the source filter"
	reasonStartNoSource       = "the server cannot give the code of the job to a runner"
	reasonStartNoClaim        = "the server cannot check the claim on the resources of the job"
	reasonStartRepository     = "the repository of the code location is not valid"
)

// Start returns the denial entry of the refusal err of a job start on unit. It
// returns false for an error that is not a refusal of the server, and for a
// refusal whose entry the job service already wrote: a request that is not
// valid, a failure of the server and a replay conflict have no entry. A server
// that cannot read a rule fails closed, and that refusal has one.
//
// start is the action that the route needs for this start. other is the reason of
// a refusal that only the route knows, or empty. Each reason of this package
// comes before it.
//
// Each route that starts a job uses it, so that one refusal gives one entry
// whatever the route.
func Start(err error, start identity.Action, unit identity.Object, other string) (Denial, bool) {
	action, object := StartTarget(err, start, unit)

	reason := startReason(err)
	if reason == "" {
		reason = other
	}

	_, recorded := errors.AsType[*job.DenialRecordedError](err)

	return Denial{Action: action, Object: object, Reason: reason, ReasonWithin: nil, Window: 0},
		reason != "" && !recorded
}

// CheckRepository refuses the repository of the code location of a start on unit
// that job.CheckRepository refuses, for example a URL with credentials or with
// an address as its host. The refusal writes a denied entry, like each other
// refusal of a start. start is the action that the route needs for this start. The
// entry holds a fixed reason and never the repository.
//
// Defense in depth: the job service and the trigger manager check the whole
// code location. This check stays so that a repository with credentials is
// refused at the boundary, before any other layer holds it.
func (r *Recorder) CheckRepository(
	req *http.Request, p identity.Principal, start identity.Action, unit identity.Object, repo string,
) error {
	if err := job.CheckRepository(repo); err != nil {
		r.Record(req.Context(), req, p, Denial{
			Action:       start,
			Object:       unit,
			Reason:       reasonStartRepository,
			ReasonWithin: nil,
			Window:       0,
		})

		return fmt.Errorf("location: %w", err)
	}

	return nil
}

// startReason returns the reason of the entry of err, or empty for an error
// that has none.
func startReason(err error) string {
	// A denial comes first, as in the answer: an error that also wraps a
	// specific refusal names the policy, and the entry never names the state of
	// an object that the caller has no right on.
	if errors.Is(err, identity.ErrDenied) {
		return ReasonFor(err)
	}

	if refused, ok := errors.AsType[*job.ExecutionRefusedError](err); ok {
		return refused.AuditReason()
	}

	if gates, ok := errors.AsType[*job.GateError](err); ok {
		ids := make([]string, 0, len(gates.Gates))
		for i := range gates.Gates {
			ids = append(ids, gates.Gates[i].ID)
		}

		return reasonStartGate + ": " + strings.Join(ids, ", ")
	}

	if reason := missingParts(err); reason != "" {
		return reason
	}

	for _, known := range []struct {
		err    error
		reason string
	}{
		{job.ErrGateEnforced, reasonStartGate},
		{job.ErrPolicyDenied, reasonStartPolicy},
		{job.ErrAgentDenied, reasonStartAgent},
		{job.ErrFrozen, reasonStartFrozen},
		{job.ErrLimit, reasonStartLimit},
		{runner.ErrPoolRequired, errcode.RunnerPoolRequired},
		{job.ErrUnsupported, reasonStartUnsupported},
		{job.ErrNoFreezeStore, reasonStartNoFreeze},
		{gate.ErrUnavailable, reasonStartUnavailable},
		{job.ErrSourceFilterUnavailable, reasonStartNoSourceFilter},
	} {
		if errors.Is(err, known.err) {
			return known.reason
		}
	}

	return ""
}

// missingParts returns the reason of the entry of a job that needs a part that the
// server does not have. It names each part. It is empty for any other error.
func missingParts(err error) string {
	var parts []string

	if errors.Is(err, job.ErrNoSource) {
		parts = append(parts, reasonStartNoSource)
	}

	if errors.Is(err, job.ErrNoResourceClaim) {
		parts = append(parts, reasonStartNoClaim)
	}

	return strings.Join(parts, "; ")
}

// StartTarget returns the action and the object of the entry of err: the action
// and the object that the authorizer refused, for a *job.DeniedError, the start
// action of the planned job on its unit, for a *job.StartRefusalError, and else
// start on unit. start is the action that the route needs for this start, for
// example the start of a plan.
func StartTarget(err error, start identity.Action, unit identity.Object) (identity.Action, identity.Object) {
	action, object := startRefused(err)
	if action == "" {
		return start, unit
	}

	// Defense in depth: the service checks the actions on the unit of the
	// request and on its namespace only, and plans the job on that unit. This
	// check stays so that a refusal that names an object of another namespace
	// never writes its entry into the audit log of that namespace.
	if object.Namespace() != unit.Namespace() {
		return start, unit
	}

	return action, object
}

// startRefused returns the action and the object that the typed refusal in err
// names, and an empty action when err holds none.
func startRefused(err error) (identity.Action, identity.Object) {
	if denied, ok := errors.AsType[*job.DeniedError](err); ok {
		return denied.Action, denied.Object
	}

	if refused, ok := errors.AsType[*job.StartRefusalError](err); ok {
		return refused.Action, refused.Object
	}

	return "", identity.Object{}
}
