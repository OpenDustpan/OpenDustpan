package dustpan

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// planEvaluator evaluates the gates of one decision point. The gate service
// meets it.
type planEvaluator interface {
	Evaluate(ctx context.Context, c gate.Change) (gate.Decision, error)
}

// errNoPlanFact reports a job whose record does not give a fact that the gates
// need. The gates then decide nothing, and the job waits.
var errNoPlanFact = errors.New("the job record does not give the facts of its change")

// planGates decides the stored plan of a job with the gates of change.planned.
type planGates struct {
	gates    planEvaluator
	starters principalGetter
	subjects gate.SubjectSource
}

// newPlanDecider returns the function that decides the stored plan of a job, or
// nil when the server has no gate service. Each apply after a plan then waits.
func newPlanDecider(
	svc services, cfg *settings,
) func(context.Context, *job.Job, namespace.Fence) (job.PlanDecision, error) {
	store := principalStoreOf(cfg)
	if svc.stateWrite.svc == nil || store == nil {
		return nil
	}

	return planGates{
		gates: svc.stateWrite.svc, starters: store, subjects: principalSubjects{principals: store},
	}.decide
}

// decide evaluates the gates for the stored plan of j. Each result with a
// decision record is a decision, also a deny and an error. It returns an error
// when no record exists, and the caller then keeps the job waiting.
func (g planGates) decide(ctx context.Context, j *job.Job, fence namespace.Fence) (job.PlanDecision, error) {
	var none job.PlanDecision

	if !job.NeedsPlanDecision(j) || j.Phases[j.Current-1].Plan == nil {
		return none, fmt.Errorf("%w: job %s has no stored plan before its phase", errNoPlanFact, j.ID)
	}

	change, err := g.change(ctx, j, fence)
	if err != nil {
		return none, err
	}

	out := job.PlanDecision{
		Record: "", Result: "", Plan: j.Phases[j.Current-1].Plan.Binding(), At: time.Time{}, Start: nil,
	}

	d, err := g.gates.Evaluate(ctx, change)
	if err == nil {
		out.Record, out.Result = d.Record, d.Result

		return out, nil
	}

	var refusal *gate.RefusalError
	if !errors.As(err, &refusal) || refusal.Record == "" {
		return none, fmt.Errorf("gates of the plan of job %s: %w", j.ID, err)
	}

	// Only a deny of a gate ends the job. Each other refusal means that a gate or
	// the engine gave no answer.
	out.Record, out.Result = refusal.Record, gate.ResultError
	if errors.Is(refusal.Err, gate.ErrDenied) {
		out.Result = gate.ResultDeny
	}

	return out, nil
}

// change returns the change that the gates decide, from the record of j alone.
func (g planGates) change(ctx context.Context, j *job.Job, fence namespace.Fence) (gate.Change, error) {
	var none gate.Change

	source, err := planSource(j)
	if err != nil {
		return none, err
	}

	operation, err := planOperation(j.Spec.Operation)
	if err != nil {
		return none, err
	}

	subject, err := g.subject(ctx, j)
	if err != nil {
		return none, err
	}

	return gate.Change{
		Point: gate.PointChangePlanned, Namespace: j.Spec.Unit.Namespace(),
		Ref: gate.ChangeRef{Kind: gate.ChangeJob, ID: string(j.ID)}, Subject: subject, Source: source,
		Author: subject.ID, Operation: operation, Units: []identity.Object{j.Spec.Unit}, Holders: nil,
		PlanLock: false, BreakGlass: "", Caller: nil, Fence: fence, State: nil, PathSets: nil,
	}, nil
}

// subject returns the subject of the change: the principal that started the job,
// with its record and groups of now and the credential of the start.
func (g planGates) subject(ctx context.Context, j *job.Job) (gate.Subject, error) {
	// An empty credential of a request is an access token. An empty credential of a
	// job is not known.
	if _, err := credentialKind(j.StartedWith); err != nil || j.StartedWith == "" {
		return gate.Subject{}, fmt.Errorf("%w: job %s", job.ErrPlanCredential, j.ID)
	}

	var p identity.Principal

	p.Subject, p.Credential = j.StartedBy, j.StartedWith

	if j.StartedByID != "" {
		record, err := g.starters.GetPrincipal(ctx, j.StartedByID)
		if err != nil {
			return gate.Subject{}, starterError(j, err)
		}

		p.Subject, p.Kind = record.Subject, identity.Kind(record.Kind)
	}

	s, err := g.subjects.Subject(ctx, p)
	if err != nil {
		return gate.Subject{}, starterError(j, err)
	}

	// A person can delete a principal and make a new one with the same subject.
	// The new one never answers for the job of the old one.
	if s.PrincipalID != j.StartedByID {
		return gate.Subject{}, fmt.Errorf("%w: job %s", job.ErrPlanStarter, j.ID)
	}

	return s, nil
}

// starterError returns err with its cause for the audit entry, when the starter
// of j is gone or disabled. A fault of the store gets no cause.
func starterError(j *job.Job, err error) error {
	if errors.Is(err, principal.ErrNotFound) || errors.Is(err, identity.ErrDenied) {
		return fmt.Errorf("%w: job %s: %w", job.ErrPlanStarter, j.ID, err)
	}

	return fmt.Errorf("starter of job %s: %w", j.ID, err)
}

// planSource returns the source facts of j. A source kind that the gates do not
// know gives an error, so it never reads as another kind.
func planSource(j *job.Job) (gate.SourceFacts, error) {
	kinds := map[job.SourceKind]gate.SourceKind{
		job.SourceAPI: gate.SourceAPI, job.SourceAgent: gate.SourceAgent, job.SourceForge: gate.SourceForge,
		job.SourceSelfService: gate.SourceSelfService, job.SourceSchedule: gate.SourceSchedule,
		job.SourceTrigger: gate.SourceTrigger,
	}

	kind, ok := kinds[j.Source]
	if !ok {
		return gate.SourceFacts{}, fmt.Errorf("%w: the gates do not know the source %q of job %s",
			errNoPlanFact, j.Source, j.ID)
	}

	return gate.SourceFacts{
		Kind: kind, Ref: j.Spec.Location.Ref, Protected: j.Spec.RefProtected, Commit: j.Spec.Location.Revision,
		UpstreamUnit: "",
	}, nil
}

// planOperation returns the operation fact of a job that applies a plan.
func planOperation(op job.Operation) (gate.OperationKind, error) {
	kinds := map[job.Operation]gate.OperationKind{
		job.OperationApply: gate.OperationApply, job.OperationDestroy: gate.OperationDestroy,
		job.OperationRefresh: gate.OperationRefresh,
	}

	kind, ok := kinds[op]
	if !ok {
		return "", fmt.Errorf("%w: the operation %q applies no plan", errNoPlanFact, op)
	}

	return kind, nil
}
