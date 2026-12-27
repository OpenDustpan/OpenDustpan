package selfservicesvc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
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
	// that the tool refuses and for the name of a unit that exists. The unit
	// own can exist: it is the unit of the request, compared by its stable ID,
	// or the zero value for a request with no unit.
	CheckNew(ctx context.Context, tool string, ns namespace.Name, name string, own identity.Object) error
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
	// Collections gives the collection of a new unit.
	Collections Collections
	Clock       Clock
	Audit       Audit
	Fences      Fences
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
		{"collections", cfg.Collections},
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
//   - a *CollectionDeniedError, which matches identity.ErrDenied, for a create in
//     a collection that the requester cannot make units in,
//   - runner.ErrPoolRequired for a namespace with no runner pool for jobs,
//   - selfservice.ErrInFlight while another revision has not ended,
//   - selfservice.ErrNotFound for a blueprint version that the namespace of the
//     document does not have,
//   - a *selfservice.CheckError with each failure of the checks and of the quota,
//   - job.ErrFrozen for an active freeze with no break-glass,
//   - selfservice.ErrConflict for a request that changed during the submit,
//   - ErrStoreFault for a stored row that the server cannot use.
func (s *Requests) Submit(
	ctx context.Context, a job.Actor, req selfservice.SubmitRequest,
) (selfservice.SubmitResult, error) {
	// Defense in depth: ParseDocument validates the document too; this check
	// stays so that a new caller cannot skip it. A document that is not valid
	// names no object, so its refusal has no audit entry.
	if err := req.Document.Validate(); err != nil {
		return selfservice.SubmitResult{}, fmt.Errorf("self-service document: %w", err)
	}

	var w submit

	w.svc, w.actor, w.req, w.doc = s, &a, &req, &req.Document

	out, err := w.run(ctx)
	if err != nil {
		return selfservice.SubmitResult{}, w.call().fail(ctx, err)
	}

	return out, nil
}

// checkSubmit checks what needs no store: the texts and the kind of the caller.
func checkSubmit(a *job.Actor, req *selfservice.SubmitRequest) error {
	if err := audit.ValidateReason(req.Reason); err != nil {
		return fmt.Errorf("%w: the reason of the submit: %w", selfservice.ErrInvalid, err)
	}

	// Defense in depth: the grants of a job token hold no action of a submit.
	// This check stays so that a role with too many actions never lets a job
	// ask for more jobs.
	if a.Principal.ClaimsJob() {
		return fmt.Errorf("%w: a job token cannot submit a self-service request", identity.ErrDenied)
	}

	if !submitChannel(req.Channel) {
		return fmt.Errorf("%w: channel %q of the submit", selfservice.ErrInvalid, req.Channel)
	}

	if _, err := originOf(a.Agent, req.Channel, false); err != nil {
		return err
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
	// passed is the break-glass with the freeze that it passes, or nil.
	passed *job.BreakGlass
	// collection is the collection of the unit of a create, or the zero value
	// before the check of a create.
	collection unitCollection
	// op is empty until the stored request is read.
	op selfservice.Operation
	// compared is true when applied is known, so that the changed inputs are
	// known too.
	compared bool
}

func (w *submit) run(ctx context.Context) (selfservice.SubmitResult, error) {
	var none selfservice.SubmitResult

	if err := checkSubmit(w.actor, w.req); err != nil {
		return none, err
	}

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

	switch {
	case errors.Is(err, selfservice.ErrNotFound):
		err = nil
	case err != nil:
		err = fmt.Errorf("read self-service request: %w", storeFault(err))
	default:
		w.stored = stored
	}

	if err == nil {
		w.op, err = selfservice.OperationFor(w.stored.Ensure, w.doc.Ensure)
	}

	// The check of the action comes before err, so that err tells a caller with
	// no action nothing about the request. With no operation, it is the action of
	// a create.
	if denied := w.call().authorize(ctx); denied != nil {
		return denied
	}

	if err != nil {
		return fmt.Errorf("operation of the self-service submit: %w", err)
	}

	return nil
}

// readRevisions reads the last and the applied revision of a stored request, and
// the blueprint version of the document.
func (w *submit) readRevisions(ctx context.Context) error {
	if w.stored.ID != "" {
		last, err := w.svc.cfg.Store.Revision(ctx, w.stored.ID, w.stored.Last)
		if err != nil {
			return fmt.Errorf("read the last revision: %w", storeFault(err))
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
			return fmt.Errorf("read the applied revision: %w", storeFault(err))
		}

		w.applied = &applied
	}

	w.compared = true

	// The reference has the namespace of the document, which the caller has the
	// action for. So a blueprint of another namespace is a missing name.
	ref := selfservice.BlueprintRef{Namespace: w.doc.Namespace, Name: w.doc.Blueprint.Name}

	version, err := w.svc.cfg.Blueprints.Version(ctx, ref, w.doc.Blueprint.Version)
	if errors.Is(err, selfservice.ErrNotFound) {
		return fmt.Errorf("read the blueprint version of the request: %w", err)
	}

	if err != nil {
		return fmt.Errorf("read the blueprint version of the request: %w", storeFault(err))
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

	if err := w.passFreeze(ctx, now); err != nil {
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

	// A create after a destroy or a failed create keeps the stored name, and
	// another unit can have the name now.
	if w.op == selfservice.OperationCreate {
		if collectionErr := w.checkCollection(ctx); collectionErr != nil {
			return nil, collectionErr
		}

		if nameErr := w.checkUnitName(ctx, request.UnitName); nameErr != nil {
			return nil, nameErr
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

	entry, err := w.call().entry(ctx, audit.OutcomeSuccess)
	if err != nil {
		return nil, err
	}

	// The store gives the revision this number, because it refuses the submit
	// when the request changed since the read.
	entry.Version = strconv.Itoa(w.stored.Last + 1)

	return &selfservice.Submission{
		Quota: write, Provision: nil, Request: request, Revision: w.revision(deadline),
		Audit: []audit.Entry{entry}, Supersedes: 0,
	}, nil
}

// passFreeze checks the freezes of the namespace. It sets w.passed to the
// break-glass with the freeze that it passes. A break-glass with no active freeze is an
// error, as it is for a job start.
func (w *submit) passFreeze(ctx context.Context, now time.Time) error {
	gate, err := job.NewFreezeGate(ctx, w.svc.cfg.Freezes, w.doc.Namespace, now)
	if err != nil {
		return fmt.Errorf("read the freezes for the submit: %w", err)
	}

	if err = gate.Allow(job.PhaseApply, w.req.BreakGlass); err != nil {
		return fmt.Errorf("submit a self-service request: %w", err)
	}

	if w.req.BreakGlass == nil {
		return nil
	}

	active, found := gate.Active()
	if !found {
		return fmt.Errorf("%w: no change freeze of %s is active, so break-glass has nothing to pass",
			selfservice.ErrInvalid, w.doc.Namespace)
	}

	w.passed = &job.BreakGlass{Reason: w.req.BreakGlass.Reason, Freeze: active.ID}

	return nil
}

func (w *submit) revision(deadline time.Time) selfservice.Revision {
	var rev selfservice.Revision

	rev.BreakGlass, rev.Request, rev.Origin = w.passed, w.stored.ID, selfservice.OriginAPI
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

	if errors.Is(err, selfservice.ErrLimit) {
		return none, fmt.Errorf("store the self-service request: %w", err)
	}

	if err != nil {
		return none, fmt.Errorf("store the self-service request: %w", storeFault(err))
	}

	return selfservice.SubmitResult{Request: request, Revision: revision, Unchanged: false}, nil
}

// errRequestNotFound is the one answer to a read of a request that does not exist
// and of a request that the caller cannot read, so the text tells nothing.
var errRequestNotFound = fmt.Errorf("read self-service request: %w", selfservice.ErrNotFound)

// ErrStoreFault is an answer of the store that this service does not expect, for
// example a damaged row. It is a fault of the server and never of the caller. Its
// text can name a stored value, so an adapter logs it and does not send it.
var ErrStoreFault = errors.New("the server cannot use the stored self-service request")

// storeFault hides the errors selfservice.ErrInvalid, ErrNotFound and ErrLimit of
// the store where they are not about the call but about a stored row. The service
// checked the submit and the filter, and a request names only revisions that
// exist. A caller of storeFault first handles each of these errors that is about
// the call. It keeps each other error.
func storeFault(err error) error {
	if errors.Is(err, selfservice.ErrInvalid) || errors.Is(err, selfservice.ErrNotFound) ||
		errors.Is(err, selfservice.ErrLimit) {
		return fmt.Errorf("%w: %s", ErrStoreFault, err.Error())
	}

	return err
}

// Get returns the request id of ns and its last revision. It gives
// selfservice.ErrNotFound with one text for an ID that the namespace does not
// have and for a request that the caller cannot read.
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

// ListResult is one page of requests. Next is the ID to give as ListFilter.After
// for the next page, or empty when the caller can read no more requests. It is
// always the ID of a request of the page. Partial is true when the list can lack
// requests: the caller has no self-service:read on the namespace, or the list
// removed a request. A caller with no action gets the same answer with and
// without requests in the namespace.
type ListResult struct {
	Requests []selfservice.Request
	Next     selfservice.RequestID
	Partial  bool
}

// List returns the requests of f.Namespace that f selects and that the caller can
// read, by ID. It checks the action for each request. A removed request takes no
// place in the page.
func (s *Requests) List(
	ctx context.Context, a job.Actor, f selfservice.ListFilter,
) (ListResult, error) {
	var none ListResult

	// An empty namespace would select the requests of each namespace, and
	// readCall refuses it.
	call, err := s.readCall(&a, f.Namespace)
	if err != nil {
		return none, err
	}

	f, err = f.Checked()
	if err != nil {
		return none, fmt.Errorf("list self-service requests: %w", err)
	}

	whole, err := allowed(call.authorize(ctx))
	if err != nil {
		return none, call.fail(ctx, err)
	}

	out, pageErr := s.page(ctx, &a, f)
	out.Partial = out.Partial || !whole

	if listErr := call.recordList(ctx, out, pageErr, whole); listErr != nil {
		return none, listErr
	}

	return out, nil
}

// recordList appends the audit entry that a list with no request needs, and
// returns the error that the caller of the list gets. pageErr is the error of
// the read. whole is true for a caller who can read the units of the namespace.
func (c *requestCall) recordList(ctx context.Context, out ListResult, pageErr error, whole bool) error {
	empty := len(out.Requests) == 0

	switch {
	case errors.Is(pageErr, ErrStoreFault) && !whole && empty:
		// The caller can read nothing so far, so the answer does not tell that the
		// namespace has a request. The audit log has the fault.
		return c.recordError(ctx, pageErr)
	case pageErr != nil:
		return c.fail(ctx, pageErr)
	case out.Partial && empty:
		// The entry is the same with and without requests in the namespace.
		if err := c.record(ctx, audit.OutcomeDenied, "the caller can read no request of the list"); err != nil {
			return fmt.Errorf("audit the list of self-service requests: %w", err)
		}
	default:
	}

	return nil
}

// page reads the store until it has f.Limit requests that the caller can read and
// knows whether there is one more. After the first read, it reads the largest
// page, so a small limit does not cause many reads: a namespace has at most
// selfservice.MaxRequests requests.
func (s *Requests) page(ctx context.Context, a *job.Actor, f selfservice.ListFilter) (ListResult, error) {
	out := ListResult{Requests: nil, Next: "", Partial: false}
	want := f.Limit
	f.Limit = min(want+1, selfservice.MaxListLimit)

	for {
		rows, err := s.cfg.Store.ListRequests(ctx, f)
		if err != nil {
			return out, fmt.Errorf("list self-service requests: %w", storeFault(err))
		}

		for i := range rows {
			can, readErr := s.canRead(ctx, a, f.Namespace, &rows[i])

			switch {
			case readErr != nil:
				return out, readErr
			case !can:
				out.Partial = true
			case len(out.Requests) == want:
				out.Next = out.Requests[want-1].ID

				return out, nil
			default:
				out.Requests = append(out.Requests, rows[i])
			}
		}

		if len(rows) < f.Limit {
			return out, nil
		}

		f.After, f.Limit = rows[len(rows)-1].ID, selfservice.MaxListLimit
	}
}

// allowed changes a denial into false. It keeps each other error.
func allowed(err error) (bool, error) {
	if errors.Is(err, identity.ErrDenied) {
		return false, nil
	}

	return err == nil, err
}

// canRead reports whether the caller has the action to read req in ns.
func (s *Requests) canRead(
	ctx context.Context, a *job.Actor, ns namespace.Name, req *selfservice.Request,
) (bool, error) {
	// Defense in depth: the store selects by the namespace too. This check stays
	// so that a request of another namespace never reaches the page.
	if req.Ref.Namespace != ns {
		return false, nil
	}

	r := readRequirement(req)

	can, err := allowed(s.cfg.Authorizer.Authorize(ctx, a.Principal, r.Action, r.Object))
	if err != nil {
		return false, fmt.Errorf("authorize self-service request: %w", err)
	}

	return can, nil
}

// readRequirement returns the action that a read of req needs:
// self-service:read on its unit, or self-service:request on its blueprint before
// the unit exists.
func readRequirement(req *selfservice.Request) selfservice.Requirement {
	object := selfservice.Object{
		Unit: req.Unit, Kind: selfservice.ObjectUnit, Namespace: req.Ref.Namespace, Blueprint: req.Ref.Blueprint,
	}
	if req.Unit.IsUnit() {
		return selfservice.Requirement{Action: selfservice.ActionSelfServiceRead, Object: object}
	}

	object.Kind = selfservice.ObjectBlueprint

	return selfservice.Requirement{Action: selfservice.ActionSelfServiceRequest, Object: object}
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
	if errors.Is(err, selfservice.ErrNotFound) {
		return noRequest, noRevision, errRequestNotFound
	}

	if err != nil {
		return noRequest, noRevision, fmt.Errorf("read self-service request: %w", storeFault(err))
	}

	// Defense in depth: the store reads by the namespace too. This check stays
	// so that a request of another namespace is never read with the grants on
	// this one.
	if req.Ref.Namespace != ns {
		return noRequest, noRevision, errRequestNotFound
	}

	call.requirements = []selfservice.Requirement{readRequirement(&req)}

	err = call.authorize(ctx)
	if err != nil {
		return noRequest, noRevision, err
	}

	rev, err := s.cfg.Store.Revision(ctx, req.ID, req.Last)
	if err != nil {
		return noRequest, noRevision, fmt.Errorf("read the last revision: %w", storeFault(err))
	}

	return req, rev, nil
}
