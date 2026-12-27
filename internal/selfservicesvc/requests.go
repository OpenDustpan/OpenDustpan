package selfservicesvc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/policy"
	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Pools checks that a namespace can run jobs.
type Pools interface {
	// RequireJobPool returns an error wrapping runner.ErrPoolRequired when ns
	// has no runner pool for jobs.
	RequireJobPool(ctx context.Context, ns namespace.Name) error
}

// Groups reads the groups of a person.
type Groups interface {
	// GroupNames returns the names of the groups that subject is an active
	// member of. A subject that no principal has is in no group.
	GroupNames(ctx context.Context, subject string) ([]string, error)
}

// UnitNames checks the name of a new unit.
type UnitNames interface {
	// CheckNew returns an error wrapping selfservice.ErrUnitName for a name
	// that the tool refuses and for the name of a unit that exists.
	CheckNew(ctx context.Context, tool string, ns namespace.Name, name string) error
}

// RequestsConfig holds the dependencies of the request service. Each one is
// required.
type RequestsConfig struct {
	Store      selfservice.Store
	Blueprints selfservice.BlueprintStore
	Authorizer Authorizer
	Evaluator  selfservice.Evaluator
	Freezes    job.FreezeStore
	Pools      Pools
	Groups     Groups
	UnitNames  UnitNames
	Clock      Clock
	Audit      Audit
	Fences     Fences
}

// Requests takes the submits of request documents and reads the requests. Only
// NewRequests makes a usable one, with all its dependencies.
type Requests struct {
	cfg RequestsConfig
}

// NewRequests refuses a missing dependency, including an interface with a nil
// value.
func NewRequests(cfg RequestsConfig) (*Requests, error) {
	for _, dependency := range []struct {
		name  string
		value any
	}{
		{"store", cfg.Store},
		{"blueprint store", cfg.Blueprints},
		{"authorizer", cfg.Authorizer},
		{"evaluator", cfg.Evaluator},
		{"freeze store", cfg.Freezes},
		{"runner pools", cfg.Pools},
		{"groups", cfg.Groups},
		{"unit names", cfg.UnitNames},
		{"clock", cfg.Clock},
		{"audit", cfg.Audit},
		{"fences", cfg.Fences},
	} {
		if missing(dependency.value) {
			return nil, fmt.Errorf("%w: %s", ErrMissingDependency, dependency.name)
		}
	}

	return &Requests{cfg: cfg}, nil
}

// Submit checks req and stores its document as a new revision, which the
// durable operation of selfservice.KindStart then starts. It stores nothing
// when a check fails. The errors are:
//   - selfservice.ErrInvalid and selfservice.ErrLimit for a document, a home or
//     a reason that is not valid, and selfservice.ErrSchemaVersion for a
//     document of a later schema version,
//   - identity.ErrDenied for a missing action, before any other answer about the
//     request, the blueprint or the runner pools,
//   - runner.ErrPoolRequired for a namespace with no runner pool for jobs,
//   - selfservice.ErrInFlight while another revision has not ended,
//   - selfservice.ErrNotFound for a blueprint version that the namespace of the
//     document does not have,
//   - a *selfservice.CheckError with each failure of the checks and of the quota,
//   - job.ErrFrozen for an active freeze with no break-glass,
//   - selfservice.ErrConflict for a request that changed during the submit.
func (s *Requests) Submit(
	ctx context.Context, a job.Actor, req selfservice.SubmitRequest,
) (selfservice.SubmitResult, error) {
	if err := checkSubmit(&a, &req); err != nil {
		// The names of the document are not checked here, so no audit entry
		// can name its object.
		return selfservice.SubmitResult{}, err
	}

	var w submit

	w.svc, w.actor, w.req, w.doc = s, &a, &req, &req.Document

	out, err := w.run(ctx)
	if err != nil {
		return selfservice.SubmitResult{}, w.call().fail(ctx, err)
	}

	return out, nil
}

// checkSubmit checks what needs no store: the document, the texts and the kind
// of the caller.
func checkSubmit(a *job.Actor, req *selfservice.SubmitRequest) error {
	// Defense in depth: ParseDocument validates the document too; this check
	// stays so that a new caller cannot skip it.
	if err := req.Document.Validate(); err != nil {
		return fmt.Errorf("self-service document: %w", err)
	}

	if err := audit.ValidateReason(req.Reason); err != nil {
		return fmt.Errorf("%w: the reason of the submit: %w", selfservice.ErrInvalid, err)
	}

	// Defense in depth: the grants of a job token hold no action of a submit.
	// This check stays so that a role with too many actions never lets a job
	// ask for more jobs.
	if a.Principal.ClaimsJob() {
		return fmt.Errorf("%w: a job token cannot submit a self-service request", identity.ErrDenied)
	}

	if req.BreakGlass == nil {
		return nil
	}

	if !a.Agent.IsZero() {
		return fmt.Errorf("%w: an agent cannot ask for break-glass", job.ErrAgentDenied)
	}

	if req.BreakGlass.Reason == "" {
		return fmt.Errorf("%w: a break-glass needs a reason", selfservice.ErrInvalid)
	}

	if err := audit.ValidateReason(req.BreakGlass.Reason); err != nil {
		return fmt.Errorf("%w: the reason of the break-glass: %w", selfservice.ErrInvalid, err)
	}

	return nil
}

// submit is one submit: what the caller sent, and what the steps read.
type submit struct {
	svc   *Requests
	actor *job.Actor
	req   *selfservice.SubmitRequest
	doc   *selfservice.Document
	// stored is the request before the submit, or the zero value for a first
	// submit.
	stored selfservice.Request
	// applied is the last applied revision, or nil.
	applied *selfservice.Revision
	version selfservice.Version
	op      selfservice.Operation
}

func (w *submit) run(ctx context.Context) (selfservice.SubmitResult, error) {
	var none selfservice.SubmitResult

	if err := w.read(ctx); err != nil {
		return none, err
	}

	if err := w.svc.cfg.Pools.RequireJobPool(ctx, w.doc.Namespace); err != nil {
		return none, fmt.Errorf("runner pool of the self-service request: %w", err)
	}

	if err := w.readRevisions(ctx); err != nil {
		return none, err
	}

	same, err := w.unchanged()
	if err != nil {
		return none, err
	}

	if same {
		return selfservice.SubmitResult{Request: w.stored, Revision: *w.applied, Unchanged: true}, nil
	}

	s, err := w.build(ctx)
	if err != nil {
		return none, err
	}

	return w.write(ctx, s)
}

// read reads the stored request, finds the operation and checks the actions of
// the operation.
func (w *submit) read(ctx context.Context) error {
	stored, err := w.svc.cfg.Store.Get(ctx, w.doc.Ref())
	if err != nil && !errors.Is(err, selfservice.ErrNotFound) {
		return fmt.Errorf("read self-service request: %w", err)
	}

	if err == nil {
		w.stored = stored
	}

	op, opErr := selfservice.OperationFor(w.stored.Ensure, w.doc.Ensure)
	if opErr != nil {
		// The check of the action comes first, so that this answer tells a
		// caller with no action nothing about the request.
		w.op = selfservice.OperationCreate
	} else {
		w.op = op
	}

	if err := w.call().authorize(ctx); err != nil {
		return err
	}

	if opErr != nil {
		return fmt.Errorf("self-service operation: %w", opErr)
	}

	return nil
}

// readRevisions reads the last and the applied revision of a stored request, and
// the blueprint version of the document.
func (w *submit) readRevisions(ctx context.Context) error {
	if w.stored.ID != "" {
		last, err := w.svc.cfg.Store.Revision(ctx, w.stored.ID, w.stored.Last)
		if err != nil {
			return fmt.Errorf("read the last revision: %w", err)
		}

		// Defense in depth: the store refuses a second revision in flight too.
		// This check stays so that the answer comes before the checks of the
		// document.
		if !last.State.Terminal() {
			return fmt.Errorf("%w: revision %d", selfservice.ErrInFlight, last.Number)
		}
	}

	if w.stored.Applied > 0 {
		applied, err := w.svc.cfg.Store.Revision(ctx, w.stored.ID, w.stored.Applied)
		if err != nil {
			return fmt.Errorf("read the applied revision: %w", err)
		}

		w.applied = &applied
	}

	// The reference has the namespace of the document, which the caller has the
	// action for. So a blueprint of another namespace is a missing name.
	ref := selfservice.BlueprintRef{Namespace: w.doc.Namespace, Name: w.doc.Blueprint.Name}

	version, err := w.svc.cfg.Blueprints.Version(ctx, ref, w.doc.Blueprint.Version)
	if err != nil {
		return fmt.Errorf("read the blueprint version of the request: %w", err)
	}

	// Defense in depth: the store reads by the reference. This check stays so
	// that a version of another namespace or blueprint never serves a request.
	if version.Ref() != ref || version.Number != w.doc.Blueprint.Version {
		return fmt.Errorf("read the blueprint version of the request: %w", selfservice.ErrNotFound)
	}

	w.version = version

	return nil
}

// unchanged reports whether the document asks for the state of the last applied
// revision. Two documents that pin two versions are never equal.
func (w *submit) unchanged() (bool, error) {
	if w.op == selfservice.OperationNone {
		return w.applied != nil, nil
	}

	if w.applied == nil || w.op != selfservice.OperationUpdate {
		return false, nil
	}

	want, err := w.doc.Canonical(&w.version.Blueprint)
	if err != nil {
		return false, fmt.Errorf("compare the document with the applied revision: %w", err)
	}

	have, err := w.applied.Document.Canonical(&w.version.Blueprint)
	if err != nil {
		return false, fmt.Errorf("compare the document with the applied revision: %w", err)
	}

	return bytes.Equal(want, have), nil
}

// build runs the checks and makes the write of the submit.
func (w *submit) build(ctx context.Context) (*selfservice.Submission, error) {
	if err := w.check(); err != nil {
		return nil, err
	}

	now := w.svc.cfg.Clock.Now().UTC()

	breakGlass, err := w.passFreeze(ctx, now)
	if err != nil {
		return nil, err
	}

	groups, err := w.svc.cfg.Groups.GroupNames(ctx, w.actor.Principal.Subject)
	if err != nil {
		return nil, fmt.Errorf("read the groups of the requester: %w", err)
	}

	request := w.stored
	request.Ref = w.doc.Ref()

	if request.ID == "" {
		if request.Home, err = homeOf(&w.version.Blueprint, w.doc.Home); err != nil {
			return nil, err
		}

		if request.UnitName, err = w.unitName(ctx, groups); err != nil {
			return nil, err
		}
	}

	deadline := selfservice.RevisionDeadline(selfservice.OriginAPI, now)

	write, keys, err := w.quota(groups, now, deadline)
	if err != nil {
		return nil, err
	}

	if write.Reservation != nil {
		request.QuotaKeys = keys
	}

	return &selfservice.Submission{
		Quota: write, Provision: nil, Request: request, Revision: w.revision(breakGlass, deadline),
		Audit: []audit.Entry{w.call().entry(ctx, audit.OutcomeSuccess, w.changes())}, Supersedes: 0,
	}, nil
}

// passFreeze checks the freezes of the namespace and returns the break-glass with
// the freeze that it passes, or nil. A break-glass with no active freeze is an
// error, as it is for a job start.
func (w *submit) passFreeze(ctx context.Context, now time.Time) (*job.BreakGlass, error) {
	gate, err := job.NewFreezeGate(ctx, w.svc.cfg.Freezes, w.doc.Namespace, now)
	if err != nil {
		return nil, fmt.Errorf("read the freezes for the submit: %w", err)
	}

	if err = gate.Allow(job.PhaseApply, w.req.BreakGlass); err != nil {
		return nil, fmt.Errorf("submit a self-service request: %w", err)
	}

	if w.req.BreakGlass == nil {
		return nil, nil //nolint:nilnil // No break-glass is no freeze to pass and no error.
	}

	active, found := gate.Active()
	if !found {
		return nil, fmt.Errorf("%w: no change freeze of %s is active, so break-glass has nothing to pass",
			selfservice.ErrInvalid, w.doc.Namespace)
	}

	return &job.BreakGlass{Reason: w.req.BreakGlass.Reason, Freeze: active.ID}, nil
}

func (w *submit) revision(breakGlass *job.BreakGlass, deadline time.Time) selfservice.Revision {
	var rev selfservice.Revision

	rev.BreakGlass, rev.Request, rev.Origin = breakGlass, w.stored.ID, selfservice.OriginAPI
	rev.State, rev.Operation = selfservice.StateAccepted, w.op
	rev.SubmittedBy, rev.Agent = w.actor.Principal.Subject, string(w.actor.Agent)
	rev.Deadline, rev.Document, rev.BlueprintVersion = deadline, *w.doc, w.version.Number
	// The version has no policy rule: check refuses each other one.
	rev.Decision = policy.Combined{Effect: policy.EffectAllow, Reasons: nil, Approvals: nil}

	return rev
}

// quota makes the quota write of the submit and the unit keys that a create
// reserves. The store counts and refuses in the transaction of the submit, so
// two submits never both take the last unit.
//
// A create after a failed create that left a unit with state reserves again.
// Until the reconcile, that unit counts two times: the submit can refuse a
// create that would fit, and it never lets one pass a limit.
func (w *submit) quota(
	groups []string, now, deadline time.Time,
) (*selfservice.QuotaWrite, []quota.Key, error) {
	write := selfservice.QuotaWrite{Reservation: nil, Units: nil, Requests: nil}

	var keys []quota.Key

	for i := range w.version.Blueprint.Quotas {
		rule, err := w.version.Blueprint.Quotas[i].QuotaRule()
		if err != nil {
			return nil, nil, fmt.Errorf("quota rule %d: %w", i, err)
		}

		key, counts := quota.KeyFor(
			w.doc.Namespace, w.doc.Blueprint.Name, rule, w.actor.Principal.Subject, groups,
		)
		if !counts {
			continue
		}

		c := quota.Check{Key: key, Window: rule.Window, Max: rule.Max}

		switch {
		case rule.Kind == quota.KindRequests:
			write.Requests = append(write.Requests, c)
		case w.op == selfservice.OperationCreate:
			write.Units = append(write.Units, c)

			if !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		default:
			// An update keeps the count of the units, and a destroy lowers it
			// at its end.
		}
	}

	if len(keys) > 0 {
		write.Reservation = &quota.Reservation{
			ID: quota.ReservationID(ident.NewID(reservationPrefix)), Namespace: w.doc.Namespace,
			State: quota.ReservationOpen, Keys: keys, At: now, EndsAt: deadline,
		}
	}

	return &write, keys, nil
}

// reservationPrefix starts the ID of each reservation. The rest is random,
// because the store gives the ID of a new request only after the reserve.
const reservationPrefix = "res-"

func (w *submit) write(
	ctx context.Context, s *selfservice.Submission,
) (selfservice.SubmitResult, error) {
	var none selfservice.SubmitResult

	fence, err := fenceOf(ctx, w.svc.cfg.Fences, w.doc.Namespace)
	if err != nil {
		return none, err
	}

	request, revision, err := w.svc.cfg.Store.Submit(ctx, s, fence)
	if exceeded, ok := errors.AsType[*quota.ExceededError](err); ok {
		return none, quotaFailures(exceeded)
	}

	if err != nil {
		return none, fmt.Errorf("store the self-service request: %w", err)
	}

	return selfservice.SubmitResult{Request: request, Revision: revision, Unchanged: false}, nil
}

// Get returns the request id of ns and its last revision. It gives
// selfservice.ErrNotFound for an ID that the namespace does not have and for a
// request that the caller cannot read.
func (s *Requests) Get(
	ctx context.Context, a job.Actor, ns namespace.Name, id selfservice.RequestID,
) (selfservice.Request, selfservice.Revision, error) {
	call, err := s.readCall(&a, ns)
	if err != nil {
		return selfservice.Request{}, selfservice.Revision{}, err
	}

	req, rev, err := s.readRequest(ctx, call, ns, id)
	if err != nil {
		return selfservice.Request{}, selfservice.Revision{}, call.fail(ctx, err)
	}

	return req, rev, nil
}

// List returns the requests of f.Namespace that f selects, by ID. The caller
// needs self-service:read on the namespace.
func (s *Requests) List(
	ctx context.Context, a job.Actor, f selfservice.ListFilter,
) ([]selfservice.Request, error) {
	// An empty namespace would select the requests of each namespace, and
	// readCall refuses it.
	call, err := s.readCall(&a, f.Namespace)
	if err != nil {
		return nil, err
	}

	if err = call.authorize(ctx); err != nil {
		return nil, call.fail(ctx, err)
	}

	out, err := s.cfg.Store.ListRequests(ctx, f)
	if err != nil {
		return nil, call.fail(ctx, fmt.Errorf("list self-service requests: %w", err))
	}

	return out, nil
}

// readRequest reads a request and its last revision, and checks the action between
// the two reads, because the object of the action is the unit of the request.
func (s *Requests) readRequest(
	ctx context.Context, call *requestCall, ns namespace.Name, id selfservice.RequestID,
) (selfservice.Request, selfservice.Revision, error) {
	var (
		noRequest  selfservice.Request
		noRevision selfservice.Revision
	)

	req, err := s.cfg.Store.GetByID(ctx, ns, id)
	if err != nil {
		return noRequest, noRevision, fmt.Errorf("read self-service request: %w", err)
	}

	// Defense in depth: the store reads by the namespace too. This check stays
	// so that a request of another namespace is never read with the grants on
	// this one.
	if req.Ref.Namespace != ns {
		return noRequest, noRevision, fmt.Errorf("read self-service request: %w", selfservice.ErrNotFound)
	}

	// Before the unit exists, the object of the read is the namespace.
	if req.Unit.IsUnit() {
		call.requirements[0].Object = selfservice.Object{
			Unit: req.Unit, Kind: selfservice.ObjectUnit, Namespace: ns, Blueprint: req.Ref.Blueprint,
		}
	}

	err = call.authorize(ctx)
	if err != nil {
		return noRequest, noRevision, err
	}

	rev, err := s.cfg.Store.Revision(ctx, req.ID, req.Last)
	if err != nil {
		return noRequest, noRevision, fmt.Errorf("read the last revision: %w", err)
	}

	return req, rev, nil
}
