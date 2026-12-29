package job

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// ErrPersonNeeded means that a program asked for a step that only a person takes.
//
// Code rule: docs/reference/code-rules.md lists it.
var ErrPersonNeeded = errors.New("only a person can start an apply after a warning of a gate")

// PlanStart is the start of an apply by a person after the gates gave a warn. It
// is a part of the decision that it answers, so a new plan, which gets a new
// decision, never keeps it.
type PlanStart struct {
	// Decision is the decision record that the person read.
	Decision gate.RecordID
	// Subject is the name of the person at the time of the start, and PrincipalID
	// is the stable ID.
	Subject     string
	PrincipalID string
	// At is the time of the start. The store sets it.
	At time.Time
}

// answers reports whether s is a complete start for the warn d.
func (s *PlanStart) answers(d *PlanDecision) bool {
	return s != nil && d.Result == gate.ResultWarn && s.Decision == d.Record && s.Subject != "" &&
		s.PrincipalID != "" && !s.At.IsZero()
}

// checkPlanStart returns ErrPlanHeld when the start of a person lets the plan of
// the current phase of j go on, and policy does not count that person: on a
// production installation a dev subject starts nothing, as it approves nothing.
//
// Defense in depth: the service refuses such a start. This check stays so that a
// start that a dev installation stored has no effect. It does not rely on the
// service.
func checkPlanStart(j *Job, policy gate.ApproverPolicy) error {
	d := j.Phases[j.Current].Decision
	if d == nil || d.Start == nil || policy.CountsAsSignature(d.Start.Subject) {
		return nil
	}

	return fmt.Errorf("%w: the person who started the apply after decision record %s does not count here",
		ErrPlanHeld, d.Record)
}

// QueuedPlanStart checks that a person can start the apply of the queued job j
// after the decision record. It returns ErrFinished for a job that ended,
// ErrTransition for a job that does not wait for such a start, and
// ErrPlanChanged when record is not the decision of the stored plan.
func QueuedPlanStart(j *Job, record gate.RecordID) error {
	if j.State.Terminal() {
		return fmt.Errorf("%w: job %s is %s", ErrFinished, j.ID, j.State)
	}

	if !NeedsPlanDecision(j) || j.State != StateQueued || !errors.Is(CheckPlanDecision(j), ErrPlanHeld) {
		return fmt.Errorf("%w: job %s does not wait for a person after a warn", ErrTransition, j.ID)
	}

	d := j.Phases[j.Current].Decision
	if d.Result != gate.ResultWarn {
		return fmt.Errorf("%w: the gates gave job %s the result %s, not %s",
			ErrTransition, j.ID, d.Result, gate.ResultWarn)
	}

	if d.Record != record {
		return fmt.Errorf("%w: job %s has another decision of the gates now", ErrPlanChanged, j.ID)
	}

	return nil
}

// StartAfterWarn implements Service. The order is the order of what a caller may
// learn: the job and job:read, the start action, the person, then the state.
func (s *service) StartAfterWarn(ctx context.Context, a Actor, id ID, record gate.RecordID) (Job, error) {
	if err := ctx.Err(); err != nil {
		return Job{}, fmt.Errorf("start after a warn: %w", err)
	}

	if _, err := gate.ParseRecordID(string(record)); err != nil {
		return Job{}, fmt.Errorf("%w: decision: %w", ErrInvalid, err)
	}

	j, err := s.authorizedBy(ctx, a, id, ConfirmAction)
	if err != nil {
		return Job{}, err
	}

	if !startsAsPerson(a) {
		return Job{}, ErrPersonNeeded
	}

	// Defense in depth: the reconcile does not count such a start either. This
	// check stays so that a start with no effect is refused, not recorded.
	if !s.approvers.CountsAsSignature(a.Principal.Subject) {
		return Job{}, fmt.Errorf("%w: this subject cannot start it", ErrPersonNeeded)
	}

	if err := QueuedPlanStart(&j, record); err != nil {
		return Job{}, err
	}

	return s.storePlanStart(ctx, a, &j, record)
}

// storePlanStart stores the start of a for the decision record of j, with its
// audit entry, and returns the stored job.
func (s *service) storePlanStart(ctx context.Context, a Actor, j *Job, record gate.RecordID) (Job, error) {
	store, ok := s.store.(planDecisionStore)
	if !ok {
		return Job{}, fmt.Errorf("%w: this server stores no decision of the gates", ErrUnsupported)
	}

	principalID, err := s.starterIDOf(ctx, a)
	if err != nil {
		return Job{}, err
	}

	// A person whose record the reader does not find is disabled or gone.
	if principalID == "" {
		return Job{}, fmt.Errorf("%w: the server finds no active record of the person", ErrPersonNeeded)
	}

	action, err := ConfirmAction(j)
	if err != nil {
		return Job{}, err
	}

	fence, err := s.fences.Fence(ctx, j.Spec.Unit.Namespace())
	if err != nil {
		return Job{}, fmt.Errorf("fence of %s: %w", j.Spec.Unit.Namespace(), err)
	}

	e := s.changeEntry(j, a, action, []audit.Change{
		{Key: changeKeyJob, Old: nil, New: string(j.ID), Layer: "", TakesEffect: ""},
		{Key: "decision", Old: nil, New: string(record), Layer: "", TakesEffect: ""},
		{Key: changeKeyOperation, Old: nil, New: string(j.Spec.Operation), Layer: "", TakesEffect: ""},
	}, "a person started the apply after the warn of decision record "+string(record))
	e.JobID = string(j.ID)

	start := PlanStart{Decision: record, Subject: a.Principal.Subject, PrincipalID: principalID, At: time.Time{}}
	if err = store.StartPlan(ctx, j, start, fence, e); err != nil {
		return Job{}, fmt.Errorf("start after a warn: %w", err)
	}

	stored, err := s.store.Get(ctx, j.ID)
	if err != nil {
		return Job{}, fmt.Errorf("get job: %w", err)
	}

	return stored, nil
}

// startsAsPerson reports whether a is a person who acts with a session or an
// access token of their own. A service, an agent, a job and a CI token are not. An
// empty kind is not a person either: the start is a right, so an authenticator that
// gives no kind, and the bootstrap administrator token, get a refusal.
//
// Defense in depth: the API and the rule of job tokens refuse a principal that carries
// one mark of a job token. The check here does not rely on them.
func startsAsPerson(a Actor) bool {
	return a.Agent == "" && !a.Principal.ClaimsJob() && a.Principal.Subject != "" &&
		a.Principal.Kind == identity.KindPerson &&
		slices.Contains([]identity.Credential{
			"", identity.CredentialSession, identity.CredentialAccessToken,
		}, a.Principal.Credential)
}
