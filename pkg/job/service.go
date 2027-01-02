package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/source"
)

// PhaseVersion is the first version that honors attached profiles.
const PhaseVersion = 3

// MaxIdempotencyKey is the longest idempotency key of a start, in bytes.
const MaxIdempotencyKey = 255

// UnitResolver finds a unit for the service. It is the only port that reads
// the inventory, so the service never learns the model of a tool.
type UnitResolver interface {
	// Unit returns the unit reference ref with its stable unit ID set
	// (identity.Object.WithUnitID). It returns ErrNotFound for a unit that
	// does not exist, and its store errors wrapped.
	Unit(ctx context.Context, ref identity.Object) (identity.Object, error)
	// UnitByID returns the live unit with the stable ID unitID of the
	// namespace ns, as Unit does. It returns ErrNotFound for an unknown
	// unit and for a unit of another namespace. When no live unit of the
	// installation has the ID, the error wraps ErrUnitGone too: the unit is
	// deleted, and possibly purged. The service uses the method for a damaged
	// job row, which holds no unit reference that can be read.
	UnitByID(ctx context.Context, ns namespace.Name, unitID string) (identity.Object, error)
}

// ErrLimitsUnknown is the refusal of an action on a purged unit: an access limit
// exists, and the facts that it can read are gone. It is an identity.ErrDenied.
var ErrLimitsUnknown = fmt.Errorf("%w: the access limits cannot be checked", identity.ErrDenied)

// Planner completes a start request into the spec of a job. It reads the
// settings of the unit and the defaults of its tool, and it is the only
// place that knows a command of a tool. The service calls it after it checked
// the actions of the caller on the unit, so a caller without them learns
// nothing from its errors.
type Planner interface {
	// Plan returns the spec for req on unit, the unit reference with its
	// unit ID. It takes the executor, the code location and the pool from
	// req or from the settings of the unit, and the steps from the settings
	// of the unit, its blueprint or its tool. It returns ErrInvalid, wrapped
	// with the reason, for a request that has no usable value, and
	// ErrUnsupported for an operation that the tool of the unit cannot do.
	Plan(ctx context.Context, unit identity.Object, req *StartRequest) (Spec, error)
}

// RefProtected tells the service whether the ref of a start is protected by
// the source filter of the namespace. The adapter reads the filter of the
// namespace and calls Filter.Protects with the ref of the planned location.
// The service sets Spec.RefProtected from the answer, after the planner, so
// the planner cannot set or hide it.
type RefProtected interface {
	// RefProtected reports whether ref is protected in ns. It returns the
	// error of a filter that it cannot read, wrapped.
	RefProtected(ctx context.Context, ns namespace.Name, ref string) (bool, error)
}

// ErrSourceFilterUnavailable reports a start whose source filter the service
// could not read, so it cannot tell whether the ref is protected. The start
// fails closed and no job is created.
var ErrSourceFilterUnavailable = errors.New("the source filter of the namespace is not available")

// SourceFilterError is the refusal of a start whose source filter the service
// could not read. It wraps ErrSourceFilterUnavailable and the error of the
// port.
type SourceFilterError struct {
	Namespace namespace.Name
	Err       error
}

// Error implements error.
func (e *SourceFilterError) Error() string {
	return fmt.Sprintf("%s: %s: %v", ErrSourceFilterUnavailable, e.Namespace, e.Err)
}

// Unwrap returns ErrSourceFilterUnavailable and the error of the port.
func (e *SourceFilterError) Unwrap() []error {
	return []error{ErrSourceFilterUnavailable, e.Err}
}

// Text returns the text of the refusal for the caller. It names the namespace
// and holds no text of the port error, which can hold driver text.
func (e *SourceFilterError) Text() string {
	return fmt.Sprintf("Source filter of %s is not available. Retry the start.", e.Namespace)
}

// FenceSource gives the fence of a namespace for the writes of the service.
type FenceSource interface {
	// Fence returns the current fence of ns. It returns namespace.ErrNotFound
	// for a namespace that does not exist.
	Fence(ctx context.Context, ns namespace.Name) (namespace.Fence, error)
}

// EnforcedGate names a gate that the server enforces at a decision point that
// a job start meets.
type EnforcedGate struct {
	// Scope is the scope key of the gate.
	Scope string
	// ID is the ID of the gate in its scope.
	ID string
	// Point is the decision point of the gate, for example change.propose.
	Point string
}

// gatesOfPlan returns the gates of enforced that a job meets that changes no resource:
// a job that only plans, or a write-back. It never reaches change.planned or
// change.apply. Each other gate stays, also one at a point that this code does not
// know. A job that can change resources meets each gate.
func gatesOfPlan(enforced []EnforcedGate) []EnforcedGate {
	return slices.DeleteFunc(slices.Clone(enforced), func(g EnforcedGate) bool {
		return g.Point == string(gate.PointChangePlanned) || g.Point == string(gate.PointChangeApply)
	})
}

// GateError is the error of a start that an enforced gate covers. It wraps
// ErrGateEnforced and names the gates.
type GateError struct {
	Gates []EnforcedGate
}

// Error implements error.
func (e *GateError) Error() string {
	names := make([]string, 0, len(e.Gates))
	for _, g := range e.Gates {
		names = append(names, fmt.Sprintf("%s at %s (%s)", g.ID, g.Point, g.Scope))
	}

	return fmt.Sprintf(
		"%s: %s; this server cannot evaluate it for a job yet",
		ErrGateEnforced,
		strings.Join(names, ", "),
	)
}

// Unwrap returns ErrGateEnforced.
func (*GateError) Unwrap() error { return ErrGateEnforced }

// GateGuard tells which enforced gates cover a unit. A start meets the gates
// of change.propose and state.write for the unit, and so does each claim of a
// phase of the job (DurableClaimer). A job that changes resources or state
// meets the gates of change.planned and change.apply too. The server does not
// evaluate these gates for a job yet, and the job token passes state.write
// with no evaluation, so the start and the claim refuse when such a gate
// covers the unit and never skip it.
type GateGuard interface {
	// Enforced returns the gates in enforce mode on the scope chain of unit:
	// the installation, the namespace, the collection of the unit and the
	// unit. A gate in evaluate (audit) mode and a gate at profile.save or
	// profile.open are not in the list. Any error refuses the start.
	Enforced(ctx context.Context, unit identity.Object) ([]EnforcedGate, error)
	// MissingParts returns nil when the server has every part that a job needs to
	// change resources. Otherwise it returns an error that wraps ErrNoSource,
	// ErrNoResourceClaim or both, and names each part that is missing. The start
	// and each claim ask it for a job that can change resources, and any error
	// refuses them. No caller asks it for a job that only plans
	// or for a write-back that only delivers to git.
	MissingParts() error
}

// GroupReader tells whether a person belongs to the groups of an approval
// gate. The gate names its groups by their immutable IDs, never by their
// names: a group that someone made again with the same name has another ID.
type GroupReader interface {
	// MemberOfAny reports whether a principal with the subject exists, is
	// enabled, and is a member of at least one of the groups with these IDs. A
	// subject that no principal has is not a member: it returns false and no
	// error. Any error denies the approval (fail closed).
	MemberOfAny(ctx context.Context, subject string, groupIDs []string) (bool, error)
}

// PrincipalIDs reads the stable IDs of approvers.
type PrincipalIDs interface {
	// IDOf returns the ID of the enabled principal with this subject.
	// A missing or disabled principal gives an empty ID and no error.
	// A read error denies the approval.
	IDOf(ctx context.Context, subject string) (string, error)
}

// UnitOwner names one principal or group eligible through the context.
// The reader excludes text owners and sets exactly one field.
type UnitOwner struct {
	PrincipalID string
	GroupName   string
}

// UnitOwnerReader reads the owners of a unit at approval time.
type UnitOwnerReader interface {
	// UnitOwners returns the owners at scope and wider scopes. A read or
	// parse error denies the approval.
	UnitOwners(ctx context.Context, unit identity.Object, scope gate.Scope) ([]UnitOwner, error)
}

// GroupNames resolves group names in the owners of a unit.
type GroupNames interface {
	// GroupIDOf returns the current ID of name. ErrNotFound means the
	// group has no members to count. Any other error denies the approval.
	GroupIDOf(ctx context.Context, name string) (string, error)
}

// ServiceConfig holds the ports of a service.
type ServiceConfig struct {
	Store   Store
	Units   UnitResolver
	Planner Planner
	// SourceLimit is the one limit of the server for the starts that asked the Git
	// host and made no job: the result of one call of NewSourceLimit. It counts a
	// start, and giveBack takes the start out of the count. It returns a
	// *SourceLimitError, and counts nothing, at a limit. It is required, also for a
	// service that asks no Git host, so that no service gets counts of its own by
	// mistake.
	SourceLimit func(principal string, ns namespace.Name, now time.Time) (giveBack func(), err error)
	// RefProtected tells whether the ref of a start of a connection is protected. Nil
	// keeps Spec.RefProtected false for every start.
	RefProtected RefProtected
	// ResolveCommit reads the commit of loc.Ref in loc.Repository from the Git
	// host, through the connection loc.Connection of ns. When loc.Revision is
	// set, it reads the commit that the Git host finds for that ID instead. e is
	// the entry of the caller, for the audit of a connection that the server
	// refuses. branch is true only when the commit is the head of the branch with
	// exactly the name of the ref.
	//
	// It returns ErrRefNotFound for a repository or a ref that the connection
	// does not find, with no difference between the two, identity.ErrDenied for a
	// connection that the namespace cannot use, and an error that wraps
	// ErrSourceUnavailable, for example a *SourceUnavailableError, when the Git
	// host gives no answer. No error holds a token or a text of the Git host.
	//
	// Nil keeps the location as planned.
	ResolveCommit func(ctx context.Context, e audit.Entry, ns namespace.Name, loc Location) (
		id string, branch bool, err error)
	// SourceFilter returns the source filter of ns for the fetch of the code of a
	// runner job. Nil means that this server fetches no code: the start still
	// fixes the commit, and its audit entry says that the job has no source
	// snapshot.
	SourceFilter func(ctx context.Context, ns namespace.Name) (source.Filter, error)

	// Profiles finds the attached profiles of a unit. It is required: a service
	// with no port would start a job without the profiles that cover its unit.
	Profiles  profileFixer
	Executors []Executor
	Decider   Decider
	// Authorizer decides the start actions. The server gives it the access
	// limits of the starter (gate.LimitedAuthorizer).
	Authorizer identity.Authorizer
	// FreshAccess returns a context in which Authorizer reads the subjects, the roles
	// and the settings again, and not from a cache of the request. The server gives
	// access.WithRequestCache. It is required: without it, the check before the write
	// of a job could use a role that changed while the Git host answered. It is a
	// port, because the launcher links this package and must not link the access
	// package.
	FreshAccess func(ctx context.Context) context.Context

	// DeletedLimits checks the access limits of the unit unitID of ns that is not
	// live, which Authorizer cannot see. The service calls it after the grants on
	// the namespace allowed the action. It returns nil when no access limit forbids
	// p to do action. A refusal wraps identity.ErrDenied. A purged unit has no facts
	// left, so any limit that could hold for it refuses with ErrLimitsUnknown. A unit
	// that is live again is ErrConflict. Any other error is a failure to read, and
	// refuses too. Nil refuses each action on a deleted unit.
	DeletedLimits func(
		ctx context.Context, p identity.Principal, action identity.Action, ns namespace.Name, unitID string,
	) error
	// Gates tells which enforced gates cover a unit. It is required: a
	// service with no guard would start jobs that skip the gates.
	Gates  GateGuard
	Fences FenceSource
	// Denials receives the audit entry of a start that the job store refuses
	// as not valid. It is required: a refusal with no record is a hidden one.
	Denials DenialAuditor
	// Freezes names the active freeze of a break-glass start. Nil refuses
	// every break-glass.
	Freezes FreezeStore
	// Switches gives the switches of AgentModeDirect for a user in a
	// namespace. Nil keeps all three off.
	Switches func(ctx context.Context, ns namespace.Name, user string) DirectSwitches
	// Now is the clock, and time.Now when nil.
	Now func() time.Time
	// NewID makes the ID of a job, and ident.NewID(IDPrefix) when nil.
	NewID func() ID
	Log   *slog.Logger
	// Approvers decides which subjects fill a slot of an approval gate: it
	// keeps a dev subject out of a production installation. Nil takes the
	// closed policy, which counts no signature, so an approval can never open
	// a gate. A policy that is not nil but has the zero value has Production
	// false: it counts every subject, as a dev installation does. The server
	// always sets it.
	Approvers *gate.ApproverPolicy
	// Groups tells whether an approver belongs to the groups of a gate. Nil
	// means that no one belongs to any group, so a gate with groups never
	// takes an approval (fail closed). A gate with no groups needs no reader.
	Groups GroupReader
	// Principals resolves the approver at approval time. Without this reader
	// the service refuses approvals for a phase that names users.
	Principals PrincipalIDs
	// Owners is required for a gate that names unit owners.
	Owners UnitOwnerReader
	// GroupNames is required when a unit owner names a group.
	GroupNames GroupNames
	// Reviews reads the review request of a job that waits for it (Job.WaitsForReview)
	// before a cancel, and returns the change that it makes: ReviewMerged or
	// ReviewRejected. It returns false for an open one. Each error means that the
	// state is not known. Nil reads none, so a cancel does not see a merge
	// that no event reported.
	Reviews func(ctx context.Context, j *Job) (Change, bool, error)
	// MaxPlanAge is the oldest plan that Approve accepts. Zero takes
	// DefaultMaxPlanAge. The state version of the plan is checked against the
	// plan itself at approval: a state change after the plan is caught by the
	// store at the dispatch of the apply phase, which reads the current
	// state version of the unit.
	MaxPlanAge time.Duration
	// Artifacts reads and redacts the logs of jobs. Nil means that the server
	// has no such store, so RedactLog returns ErrUnsupported and changes
	// nothing.
	Artifacts ArtifactStore
	// FreshGuard tells whether the approval of a destroy needs a fresh MFA
	// step. Make it with NewFreshGuard. The zero value requires the step (fail
	// closed), so a missing field fails closed. The server builds it from the
	// same policy that it gives to the HTTP handler and to the job store.
	FreshGuard freshstep.Guard
	// Execution gives the execution settings of each start on a runner. Nil
	// means that each job has the default steps of its tool.
	Execution executionResolver
	// DispatchQueued dispatches a job at the approval that opens its last gate.
	// The server gives it Reconciler.DispatchQueued with a context of its own, never
	// the one of the request. Nil leaves the job to the
	// next run of the reconcile.
	DispatchQueued func(id ID) error
}

// NewFreshGuard returns the Guard of a destroy approval over the policy p.
// When p requires a step, the check of the guard returns ErrAuthStale. A nil p
// gives a guard that always requires the step (fail closed).
func NewFreshGuard(p freshstep.Policy) (freshstep.Guard, error) {
	if p == nil {
		p = freshstep.PolicyFunc(nil)
	}

	g, err := freshstep.NewGuard(p, func(context.Context, string) error {
		return fmt.Errorf("%w: the approval of a destroy needs a fresh step", ErrAuthStale)
	})
	if err != nil {
		return freshstep.Guard{}, fmt.Errorf("job: fresh guard: %w", err)
	}

	return g, nil
}

// service is the Service of this package. It starts, reads, cancels,
// approves and confirms a job, and redacts its logs.
type service struct {
	store          Store
	units          UnitResolver
	planner        Planner
	refProtected   RefProtected
	commitOf       commitFunc
	sourceFilter   filterFunc
	sourceLimit    limitFunc
	executors      map[ExecutorKind]Executor
	decider        Decider
	authorizer     identity.Authorizer
	freshAccess    func(ctx context.Context) context.Context
	deleted        func(context.Context, identity.Principal, identity.Action, namespace.Name, string) error
	gates          GateGuard
	fences         FenceSource
	denials        DenialAuditor
	freezes        FreezeStore
	switches       func(ctx context.Context, ns namespace.Name, user string) DirectSwitches
	now            func() time.Time
	newID          func() ID
	log            *slog.Logger
	approvers      gate.ApproverPolicy
	groups         GroupReader
	principals     PrincipalIDs
	owners         UnitOwnerReader
	groupNames     GroupNames
	maxPlanAge     time.Duration
	artifacts      ArtifactStore
	reviews        func(ctx context.Context, j *Job) (Change, bool, error)
	fresh          freshstep.Guard
	execution      executionResolver
	dispatchQueued func(id ID) error
	profiles       profileFixer
}

// Starter is a Service that tells a retry from a first start. The REST API
// uses it to mark a replay of a start.
type Starter interface {
	Service
	// StartOnce is Start, and created is false when req.IdempotencyKey named
	// a job that exists already: the answer is that job.
	StartOnce(ctx context.Context, a Actor, req StartRequest) (j Job, created bool, err error)
}

var _ Starter = (*service)(nil)

// NewService returns the Service over the ports of cfg. It returns
// ErrInvalid when a required port is nil, or when two executors have the
// same kind.
func NewService(cfg ServiceConfig) (Starter, error) { //nolint:ireturn // The port is the contract of the result.
	if cfg.missingPort() {
		return nil, fmt.Errorf("%w: the job service needs each port, an executor and a logger", ErrInvalid)
	}

	executors, err := indexExecutors(cfg.Executors)
	if err != nil {
		return nil, err
	}

	s := &service{
		store:        cfg.Store,
		units:        cfg.Units,
		planner:      cfg.Planner,
		refProtected: cfg.RefProtected,
		commitOf:     cfg.ResolveCommit,
		sourceFilter: cfg.SourceFilter,
		sourceLimit:  cfg.SourceLimit,
		profiles:     cfg.Profiles,
		executors:    executors,
		decider:      cfg.Decider,
		authorizer:   cfg.Authorizer,
		freshAccess:  cfg.FreshAccess,
		deleted:      cfg.DeletedLimits,
		gates:        cfg.Gates,
		fences:       cfg.Fences,
		denials:      cfg.Denials,
		freezes:      cfg.Freezes,
		switches:     cfg.Switches,
		now:          cfg.Now,
		newID:        cfg.NewID,
		log:          cfg.Log,
		// A nil policy is the closed one: it counts no signature (fail closed).
		approvers:      gate.ApproverPolicy{Production: true, IsDev: nil},
		groups:         cfg.Groups,
		principals:     cfg.Principals,
		owners:         cfg.Owners,
		groupNames:     cfg.GroupNames,
		maxPlanAge:     DefaultMaxPlanAge,
		artifacts:      cfg.Artifacts,
		fresh:          cfg.FreshGuard,
		reviews:        cfg.Reviews,
		execution:      cfg.Execution,
		dispatchQueued: cfg.DispatchQueued,
	}

	if cfg.Approvers != nil {
		s.approvers = *cfg.Approvers
	}

	if cfg.MaxPlanAge > 0 {
		s.maxPlanAge = cfg.MaxPlanAge
	}

	if s.now == nil {
		s.now = time.Now
	}

	if s.newID == nil {
		s.newID = func() ID { return ID(ident.NewID(IDPrefix)) }
	}

	return s, nil
}

// Start implements Service.
func (s *service) Start(ctx context.Context, a Actor, req StartRequest) (Job, error) {
	j, _, err := s.StartOnce(ctx, a, req)

	return j, err
}

// StartOnce implements Starter.
//
// The order of the checks is the order of what a caller may learn. A request
// that is not valid fails before any read. Then the unit, then the actions of
// the caller on it: a caller without them learns nothing about the settings of
// the unit. Then the extra actions of the pool and the location that the
// request names. Then the spec, the gates that this version cannot evaluate,
// the agent mode, the executor, the policy and last the store, which holds the
// freezes, the manual locks and the limits.
func (s *service) StartOnce(ctx context.Context, a Actor, req StartRequest) (Job, bool, error) {
	return s.startRequest(ctx, a, req, nil)
}

// fixServerFacts sets the facts of the spec that the server decides, so a
// planner can neither hide nor invent them: the required labels, the list of
// defaulted values, the source of the location, the profile pins and the
// protected flag. An
// unreadable source filter refuses the start with a *SourceFilterError.
func fixServerFacts(
	ctx context.Context, port RefProtected, unit identity.Object, req *StartRequest, spec *Spec,
) error {
	// The required labels come from the request alone: the service sets them
	// itself, so a planner can neither drop them nor add a default label.
	planned, err := spec.WithRequiredLabels(req.RequiredLabels)
	if err != nil {
		return err
	}

	*spec = planned

	// The service sets the list itself, so a planner can neither hide a
	// default nor invent one.
	spec.Defaulted = DefaultedValues(req, spec)
	spec.LocationSource = locationSource(req, spec)

	// A planner reads no attachment, so it cannot pin a profile. Refuse the
	// start: a dropped pin would hide a fault of the planner.
	if len(spec.Profiles) != 0 {
		return startRefusal(spec, fmt.Errorf("%w: the planner gave a profile", ErrInvalid))
	}

	err = fixRefProtected(ctx, port, unit, req, spec)
	if err != nil {
		return startRefusal(spec, err)
	}

	return nil
}

// fixRefProtected sets Spec.RefProtected from the source-filter port, so a
// planner can neither set it nor hide it. The ref is the ref of the planned
// location, which is also the ref of a location that the server took from the
// settings. A nil port sets it false. A port error refuses the start with a
// *SourceFilterError: an unreadable filter must not start a job as
// unprotected. A location with a pinned revision is never protected: the ref
// names a branch, but the runner checks out the commit, and nobody reviewed
// that commit as part of the branch. A location with no connection is never
// protected: the server cannot ask a Git host what the ref names.
func fixRefProtected(
	ctx context.Context, port RefProtected, unit identity.Object, req *StartRequest, spec *Spec,
) error {
	// The planner does not decide the flag: clear any value that it set.
	spec.RefProtected = false

	// Fail closed. The port is not asked for a pinned revision, so no filter
	// answer can mark a pinned commit as protected. Defense in depth: the
	// request and the planned location are both checked, so a planner that
	// drops the revision of the request cannot make the flag true.
	if spec.Location.Revision != "" || req.Location.Revision != "" {
		return nil
	}

	// Fail closed: with no connection, the ref and the repository are texts that
	// nobody compared with a Git host.
	if port == nil || spec.Location.Connection == "" {
		return nil
	}

	protected, err := port.RefProtected(ctx, unit.Namespace(), spec.Location.Ref)
	if err != nil {
		return &SourceFilterError{Namespace: unit.Namespace(), Err: err}
	}

	spec.RefProtected = protected

	return nil
}

// locationSource returns the source of the effective code location of spec.
// A request that named the location decides. For a location that the server
// took from the settings, the planner names the namespace when the default
// connection of the namespace gave a value, and the source is the unit
// otherwise.
func locationSource(req *StartRequest, spec *Spec) LocationSource {
	if !req.Location.IsZero() {
		return LocationSourceRequest
	}

	if spec.LocationSource == LocationSourceNamespace {
		return LocationSourceNamespace
	}

	return LocationSourceUnit
}

// checkPlanned returns ErrInvalid when the spec that the planner built is for
// another unit, another operation or another purpose than the request.
//
// Defense in depth: the planner builds the spec, and the planner may change the
// unit, the operation, the purpose or the executor. The actions are checked
// again on the spec, so the planner can never widen what the caller may start.
func checkPlanned(unit identity.Object, spec *Spec, req *StartRequest) error {
	if spec.Unit.String() != unit.String() || spec.Unit.UnitID() != unit.UnitID() ||
		spec.Operation != req.Operation || spec.Purpose != req.Purpose {
		return fmt.Errorf("%w: the planner changed the unit, the operation or the purpose", ErrInvalid)
	}

	return nil
}

// Get implements Service. A caller without job:read on the unit of the job
// gets ErrNotFound, the same answer as for a job that does not exist.
func (s *service) Get(ctx context.Context, a Actor, id ID) (Job, error) {
	if !strings.HasPrefix(string(id), IDPrefix) {
		return Job{}, ErrNotFound
	}

	j, err := s.store.Get(ctx, id)
	if err != nil {
		return Job{}, fmt.Errorf("get job: %w", err)
	}

	// Defense in depth: the caller can lose group membership while the store
	// reads the job. Do not rely on the access cache of the route.
	err = s.authorizer.Authorize(s.freshAccess(ctx), a.Principal, ActionJobRead, j.Spec.Unit)

	switch {
	case err == nil:
		return j, nil
	case errors.Is(err, identity.ErrDenied):
		return Job{}, ErrNotFound
	default:
		return Job{}, fmt.Errorf("authorize %s: %w", ActionJobRead, err)
	}
}

func (s *service) startRequest(ctx context.Context, a Actor, req StartRequest, f *followsAdmission) (Job, bool, error) {
	if f != nil {
		a, req = f.plan()
	}
	err := ctx.Err()
	if err != nil {
		return Job{}, false, fmt.Errorf("start job: %w", err)
	}

	kind, err := checkRequest(a, &req, f)
	if err != nil {
		return Job{}, false, err
	}

	if f != nil {
		// Keep every decision uncached through creation and its retry.
		ctx = f.WithoutRequestCache(ctx)
	}
	j, created, err := s.startPlan(ctx, a, &req, kind, f)
	if err != nil {
		return Job{}, false, s.followsError(ctx, f, err)
	}
	if f != nil && !created && !f.matches(&j) {
		return Job{}, false, ErrKeyConflict
	}
	return j, created, nil
}

func (s *service) startPlan(
	ctx context.Context,
	a Actor,
	req *StartRequest,
	kind SourceKind,
	f *followsAdmission,
) (Job, bool, error) {
	unit, err := s.startUnit(ctx, a, kind, req, f)
	if err != nil {
		return Job{}, false, err
	}
	// The executor may come from the settings of the unit, which the planner
	// reads. A caller must not learn those settings without an action, so the
	// planner runs only for a caller who holds the start action of at least
	// one executor that can do the operation. The exact actions of the spec
	// are checked after it.
	err = s.preAuthorize(ctx, a, unit, req)
	if err != nil {
		return Job{}, false, s.checkRefusal(ctx, f, err)
	}

	origin := startOrigin{source: kind, starterID: "", bound: directStart(kind, req), follows: f}
	err = s.bindStarter(ctx, a, unit, req, &origin)
	if err != nil {
		return Job{}, false, err
	}

	first, replayed, err := s.replay(ctx, a, origin, unit, req)
	if replayed || err != nil {
		return first, false, err
	}

	spec, err := s.planOf(ctx, a, unit, req, f)
	if err != nil {
		return Job{}, false, err
	}

	err = s.authorize(ctx, a, &spec, req)
	if err != nil {
		return Job{}, false, s.checkRefusal(ctx, f, err)
	}

	return s.startPlanned(ctx, origin, plannedStart{actor: a, source: kind, req: req, spec: &spec})
}

// startPlanned checks the gates and the execution settings of the planned job of start, and
// stores the job. The caller passed the actions of the spec.
func (s *service) startPlanned(ctx context.Context, origin startOrigin, start plannedStart) (Job, bool, error) {
	// Fail closed on the gates that this version cannot evaluate. The caller
	// holds the start actions, so the answer names the gate. From here on a
	// refusal names the start action of the planned job.
	if err := s.checkUnitRules(ctx, start.spec.Unit, start.req, start.spec); err != nil {
		return Job{}, false, startRefusal(start.spec, err)
	}

	// The settings come after the actions and the gates, so a caller without the
	// start action learns nothing about the source of the unit.
	if err := s.resolveExecution(ctx, start.spec); err != nil {
		return s.refuseExecution(ctx, origin.follows, start, err)
	}

	j, created, err := s.create(ctx, start.actor, origin, start.req, *start.spec)
	if err != nil {
		return Job{}, false, startRefusal(start.spec, err)
	}

	return j, created, nil
}
