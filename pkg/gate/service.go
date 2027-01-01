package gate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errNotImplemented is the error of each part of the Service that this
// version does not implement yet. It wraps ErrUnavailable, so a caller
// refuses the change or the call and never allows it.
var errNotImplemented = fmt.Errorf("%w: the gate evaluation is not implemented in this version", ErrUnavailable)

// JobClaim is the job of a job token: the job, its phase, and the units of
// the job.
type JobClaim struct {
	Job   string
	Phase string
	// PassedApply is true for a phase that passed change.apply.
	PassedApply bool
	// Units holds the units of the job.
	Units []identity.Object
	// Ref is the ref of the job.
	Ref string
	// RefProtected is the protected-branch flag fixed at start.
	RefProtected bool
	// EventSource is where the job start came from.
	EventSource string
}

// Subject is the principal of a change or a call, with the facts that the
// server knows from its credential.
type Subject struct {
	// ID is the subject of the principal, a label for people. Records of a
	// decision name the principal by it.
	ID string
	// PrincipalID is the stable ID of the principal record. It is empty for a
	// principal with no record, for example the bootstrap administrator.
	PrincipalID string
	// GroupIDs are the stable IDs of the groups in which the principal has an
	// active membership.
	GroupIDs   []string
	Kind       PrincipalKind
	Credential CredentialKind
	// AuthAt is the time of the last authentication, or the zero time.
	AuthAt time.Time
	// BreakGlassAccount is true for a session of a break-glass account.
	// Such a session is outside the access limits, and meets each gate.
	BreakGlassAccount bool
	// Housekeeping is true for a housekeeping principal of the server that acts
	// in the process of the server. An access limit holds for it only when the
	// text of the limit names the credential kind CredentialServer.
	Housekeeping bool
	// Job is the job of a job token, and nil for each other credential.
	Job *JobClaim
}

// PolicyPrincipal returns the ID of the principal entity that a Cedar policy
// names: the stable ID of the principal record, so a principal that someone
// made again with the same subject does not meet a policy that names the old
// principal. A principal with no record has no stable ID. The subject, which
// the server sets for such a principal, is its ID then.
func (s Subject) PolicyPrincipal() string {
	if s.PrincipalID != "" {
		return s.PrincipalID
	}

	return s.ID
}

// SubjectSource gives the Subject of an authenticated principal.
//
// Only a session of a break-glass account is outside the access limits.
// identity.Principal.Admin, which the bootstrap admin token gives, grants
// each action through the grants and does not set BreakGlassAccount: the
// access limits hold for it as for each other principal.
type SubjectSource interface {
	// Subject returns the Subject of p. It returns identity.ErrDenied for
	// a principal that the source does not know, and its store errors
	// wrapped.
	Subject(ctx context.Context, p identity.Principal) (Subject, error)
}

// UnitInfo is what the server keeps about a unit for the gates and the
// access limits: its current reference, its collection and its labels.
type UnitInfo struct {
	// Current is the reference of the unit with its current name and its stable
	// ID. A caller can hold a name from before a rename, for example the unit of
	// a job. A source must set it for each unit that it knows.
	Current identity.Object
	// Collection is the collection of the unit, or the empty name for a unit
	// in no collection.
	Collection collection.Name
	// Labels holds the key=value labels of the unit, sorted.
	Labels []string
}

// UnitSource gives the facts of a unit with one read, so that they come from
// one state of the unit.
type UnitSource interface {
	// Unit returns the current reference, the collection and the labels of unit.
	// It finds a reference with a stable ID by that ID, and any other reference
	// by its name. It returns ErrNotFound for a unit that does not exist.
	Unit(ctx context.Context, unit identity.Object) (UnitInfo, error)
}

// Membership gives the collection of a unit. A unit is in at most one
// collection.
type Membership interface {
	// Collection returns the collection of unit. It returns ErrNotFound for
	// a unit in no collection.
	Collection(ctx context.Context, unit identity.Object) (collection.Name, error)
}

// FenceSource gives the fence of a namespace, for the decision records that
// the Service writes in their own transaction.
type FenceSource interface {
	// Fence returns the current fence of ns. It returns ErrNotFound for a
	// namespace that does not exist, and its store errors wrapped.
	Fence(ctx context.Context, ns namespace.Name) (namespace.Fence, error)
}

// Change is one evaluation request of one decision point.
type Change struct {
	Point     DecisionPoint
	Namespace namespace.Name
	Ref       ChangeRef
	Subject   Subject
	// Source is the source of the change, as the server read it. At
	// state.write only Kind has a meaning: it is cli for a write from the CLI
	// of a tool, and api for a call of the tool-neutral API. The empty value
	// counts as api there.
	Source SourceFacts
	// Author is the subject of the author, for the rules that do not let
	// the author approve.
	Author    string
	Operation OperationKind
	// Units holds the units of the change. One Cedar request runs for each
	// unit.
	Units []identity.Object
	// Holders holds the extra scopes whose gates apply: the blueprint
	// version or the profile that the change uses.
	Holders []Scope
	// PlanLock is true at state.write for the lock or the update lease of
	// the plan of the job in the token. Only the adapter sets it, and only
	// for that lock or lease.
	PlanLock bool
	// BreakGlass is the ID of the break-glass pass that the change
	// presents, or empty. A pass passes only the gates in error.
	BreakGlass string
	// Caller is the principal of the request, or nil. The use of a break-glass
	// pass checks its action, so a change with no caller uses no pass.
	Caller *identity.Principal
	// Fence is the fence of Namespace. The record of a refusal is written
	// with it.
	Fence namespace.Fence
	// State is what the write changes in the state of the unit, or nil when
	// the server holds no new state. It is valid at state.write for a rollback
	// of one unit only. Nil gives state.available false.
	State *StateChange
	// PathSets holds the path sets that hold for the unit of a call of
	// Producer.Produce, ordered by ID. The Service sets it from the
	// configuration of the evaluation, so the facts and the record name the
	// same versions. A caller does not set it: a change.planned with a value
	// is refused, and state.write does not read it.
	PathSets []PathSet
}

// Decision is the result of one evaluation. Record is empty for a decision
// that writes no record.
type Decision struct {
	Record       RecordID
	Result       Result
	Requirements []Requirement
	Warnings     []string
	AutoApply    bool
	// Basis and Revision describe what the gates of state.write read for an
	// allowed write of one unit. They are the zero value at each other point.
	Basis    string
	Revision string
	// subjectID is the stable ID of the principal record of the subject of a
	// state.write decision. It is empty when the principal has no record. Only
	// the gate service sets it; read it with SubjectID.
	subjectID string
}

// SubjectID returns the stable ID of the principal record of the subject of a
// state.write decision, or empty when the principal has no record. A recycled
// subject alone does not identify the principal that made the decision.
func (d Decision) SubjectID() string {
	return d.subjectID
}

// WithSubjectID returns d with the stable ID of the principal record of its
// subject. The gate service sets it on each decision; tests and other guards
// use it to give the ID of their subject.
func (d Decision) WithSubjectID(id string) Decision {
	d.subjectID = id

	return d
}

// AccessCall is one call that the grants allowed, for the access limits.
type AccessCall struct {
	Principal identity.Principal
	Action    identity.Action
	Object    identity.Object
}

// KindReader reads the installation kind without a claim.
type KindReader interface {
	// ReadKind returns the kind that the database holds: "dev" or
	// "production". The caller converts the kind of its own package, because
	// package gate does not import package installation.
	ReadKind(ctx context.Context) (string, error)
}

// Service evaluates the gates of each decision point and the access limits
// of each call. Each caller of a decision point uses it: the job model, the
// change orders, Self-service, the profiles, the tool-neutral state
// operations and each tool adapter at state.write. A tool adapter calls
// Evaluate before the write and writes a refusal in the error shape of its
// own tool.
//
// This version evaluates state.write and change.planned. Each other
// evaluation returns an error that wraps ErrUnavailable, so it refuses and
// never allows.
type Service struct {
	store      Store
	engine     Engine
	producers  []Producer
	units      UnitSource
	subjects   SubjectSource
	fences     FenceSource
	namespaces func(ctx context.Context) ([]namespace.Name, error)
	kindReader KindReader
	isDev      DevSubjectMatcher
	breakGlass BreakGlassStore
	authz      identity.Authorizer
	now        func() time.Time
	log        *slog.Logger
}

// ServiceConfig holds the ports of a Service.
type ServiceConfig struct {
	Store     Store
	Engine    Engine
	Producers []Producer
	Units     UnitSource
	Subjects  SubjectSource
	Fences    FenceSource
	// Namespaces returns the name of each namespace of the installation, and its
	// store errors wrapped. A list of every namespace checks each one for a limit.
	Namespaces func(ctx context.Context) ([]namespace.Name, error)
	// KindReader reads the installation kind. Evaluate reads it once for each
	// call.
	KindReader KindReader
	// IsDev matches a dev subject. The caller passes principal.IsDevSubject, so
	// one rule decides everywhere. NewService refuses a nil matcher.
	IsDev DevSubjectMatcher
	// BreakGlass keeps the passes of break-glass for gates in error. When nil,
	// no store is wired, and a change that sets BreakGlass is refused with
	// ErrUnavailable.
	BreakGlass BreakGlassStore
	// Authorizer checks the break-glass action of the caller again when a write
	// uses a pass. NewService refuses a pass store with no authorizer.
	Authorizer identity.Authorizer
	// Now is the clock, and time.Now when nil.
	Now func() time.Time
	Log *slog.Logger
}

// NewService returns a Service. It returns ErrInvalid when a port or the
// logger is nil, for two producers of one group, and for a producer of a group
// that the service fills itself.
func NewService(cfg ServiceConfig) (*Service, error) {
	if err := errors.Join(checkPorts(&cfg), checkProducers(cfg.Producers), checkBreakGlassPorts(&cfg)); err != nil {
		return nil, err
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	bg := cfg.BreakGlass
	if bg == nil {
		bg = unwiredBreakGlassStore{}
	}

	s := &Service{
		breakGlass: bg,
		authz:      nil,
		store:      cfg.Store,
		engine:     cfg.Engine,
		producers:  slices.Clone(cfg.Producers),
		units:      cfg.Units,
		subjects:   cfg.Subjects,
		fences:     cfg.Fences,
		namespaces: cfg.Namespaces,
		kindReader: cfg.KindReader,
		isDev:      cfg.IsDev,
		now:        now,
		log:        cfg.Log,
	}

	// The access limits hold for the break-glass action too, so the grants of
	// cfg.Authorizer never answer alone here.
	if cfg.Authorizer != nil {
		s.authz = LimitedAuthorizer(cfg.Authorizer, s)
	}

	return s, nil
}

// checkPorts returns ErrInvalid when a port that each service needs, or the
// logger, is nil.
func checkPorts(cfg *ServiceConfig) error {
	if cfg.Store == nil || cfg.Engine == nil || cfg.Units == nil || cfg.Subjects == nil || cfg.Fences == nil ||
		cfg.Namespaces == nil || cfg.KindReader == nil || cfg.IsDev == nil || cfg.Log == nil {
		return fmt.Errorf("%w: the gate service needs each port and a logger", ErrInvalid)
	}

	return nil
}

// checkBreakGlassPorts returns ErrInvalid for a pass store with no authorizer:
// no server keeps passes and checks no grant at their use.
func checkBreakGlassPorts(cfg *ServiceConfig) error {
	if cfg.BreakGlass != nil && cfg.Authorizer == nil {
		return fmt.Errorf("%w: a store of break-glass passes needs an authorizer", ErrInvalid)
	}

	return nil
}

// checkProducers returns ErrInvalid for a producer of facts that the service
// fills itself, and for a second producer of one group. The service would never
// call such a producer. It does not refuse a producer of a group that no
// decision point of this version reads.
func checkProducers(producers []Producer) error {
	seen := map[Group]bool{}

	for _, p := range producers {
		if p == nil {
			continue
		}

		g := p.Group()
		if filledByService(g) || seen[g] {
			return fmt.Errorf("%w: the facts %s have another producer", ErrInvalid, g)
		}

		seen[g] = true
	}

	return nil
}

// Evaluate produces the facts, evaluates the gates of c.Point for each
// unit, combines the results, and writes the decision record.
//
// It returns the decision and a nil error for allow, warn and
// awaiting-approval. At state.write, a CLI cannot wait, so an approval
// outcome refuses. A refusal is a *RefusalError that wraps ErrDenied for a
// deny or an approval at state.write, ErrRuleFailed for a gate in error
// in enforce mode, or ErrUnavailable for the engine: it does not answer
// about a gate in enforce mode that does not skip that, or it gives a bad
// answer or another error while a gate in enforce mode exists.
// It returns ErrLimit when the fact document does not fit with each
// large set empty. It returns ErrInvalid for a change that names no
// unit or an unknown decision point. The record of a refusal is
// written in its own transaction. A store error comes back wrapped,
// and refuses the change.
//
// A job token at state.write. A write with the job token of a phase that
// passed change.apply, to a unit of its job, gives the decision allow and
// writes no record, because its change met each earlier decision point.
// So does the lock or the update lease of the plan (PlanLock) of a unit of
// its job. Each other write with a job token returns an error that wraps
// identity.ErrDenied, and writes no record.
//
// The installation kind. Evaluate reads the kind once for each call, through
// the KindReader, before it reads any rule. A read error, or a kind that is
// not dev or production, returns an error that wraps ErrUnavailable and
// writes no record. An approval rule reads its approvers with RuleApprovers,
// and a user whose signature CountsAsSignature refuses is no approver: on a
// production installation, no dev subject approves. A rule that keeps no
// approver is unmeetable and denies.
//
// Facts that cannot be made at change.planned give a *RefusalError too. Its
// record has the result error, no gate and no fact document, and names each
// unit with a Cause.
//
// An evaluation that cannot start, that cannot build the facts at state.write,
// or whose record the store did not take returns an error that is no
// *RefusalError: no record exists. The caller refuses the change for it too, and
// writes the refusal to the audit log.
//
// This version evaluates the gates of state.write and of change.planned. It
// returns an error that wraps ErrUnavailable for each other decision point,
// for a change with a BreakGlass or Holders at change.planned, and for a change with a
// BreakGlass when no BreakGlassStore is wired. A change with a
// BreakGlass names one unit and passes a gate in error in enforce mode once,
// when the store holds a valid pass of the subject for that unit and
// operation kind. It never passes a deny, an approval or an engine failure
// that stops the change.
func (s *Service) Evaluate(ctx context.Context, c Change) (Decision, error) {
	point, err := ParseDecisionPoint(string(c.Point))
	if err != nil {
		return Decision{}, err
	}

	if len(c.Units) == 0 {
		return Decision{}, fmt.Errorf("%w: the change names no unit", ErrInvalid)
	}

	for i := range c.Units {
		if !c.Units[i].IsUnit() {
			return Decision{}, fmt.Errorf(
				"%w: %q (unit %d of the change) is not the reference of a unit",
				ErrInvalid, c.Units[i].String(), i,
			)
		}
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return Decision{}, fmt.Errorf("evaluate %s: %w", point, ctxErr)
	}

	// One read of the installation kind for each call, before any rule. A
	// read error or a kind that is not dev or production stops the
	// evaluation: fail closed.
	policy, err := readApproverPolicy(ctx, s.kindReader, s.isDev)
	if err != nil {
		return Decision{}, fmt.Errorf("evaluate %s: %w", point, err)
	}

	if point == PointStateWrite {
		return s.evaluateWrite(ctx, c, policy)
	}

	if point == PointChangePlanned {
		return s.evaluatePlanned(ctx, c, policy)
	}

	return Decision{}, errNotImplemented
}

// sameUnitID reports whether a and b are one unit: the same stable ID, namespace
// and tool. A reference with no stable ID is no unit.
func sameUnitID(a, b identity.Object) bool {
	return a.UnitID() != "" && a.UnitID() == b.UnitID() &&
		a.Namespace() == b.Namespace() && a.Tool() == b.Tool()
}

// CheckAccess evaluates the access limits of each scope of the chain of the
// object of call, after the grants allowed the call. Access limits use the
// linked engine only.
//
// It returns nil when no limit forbids the call, and for a session of a
// break-glass account. A refusal is a *RefusalError that wraps ErrLimited
// and names the limit, ErrLimitPrincipal for a principal that no limit can be
// evaluated for, or ErrRuleFailed for a limit that gave an engine error. It
// writes the record of a refusal with Records.NoteRefusal and
// AccessRefusalWindow.
//
// The limits of each scope that holds the object count: see ObjectChain. The
// unit facts of the request are empty for an object that is not a unit.
func (s *Service) CheckAccess(ctx context.Context, call AccessCall) error {
	return s.decideAccess(ctx, call, recordRefusal)
}

// ProbeAccess gives the answer of CheckAccess and writes no record. It is for a
// question that refuses nothing, for example the filter of a list.
func (s *Service) ProbeAccess(ctx context.Context, call AccessCall) error {
	return s.decideAccess(ctx, call, recordNothing)
}

// LimitsAllow returns nil when no access limit refuses p the action on obj. A
// refusal wraps identity.ErrDenied and has a decision record.
func (s *Service) LimitsAllow(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	return limitDenial(s.CheckAccess(ctx, AccessCall{Principal: p, Action: action, Object: obj}))
}

// ProbeLimits gives the answer of LimitsAllow and writes no decision record.
func (s *Service) ProbeLimits(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	return limitDenial(s.ProbeAccess(ctx, AccessCall{Principal: p, Action: action, Object: obj}))
}

// jobTokenWrite applies the job model to a write at state.write with a job
// token. It returns nil when the job model allows the write, and an error
// that wraps identity.ErrDenied when it refuses it. The gates decide an
// allowed write after it.
//
// It compares the stable IDs. A name is a label: a rename of the unit keeps the
// job, and a new unit with the old name is not the unit of the job. A unit that the
// source does not know is no unit of the job.
//
// Defense in depth: the authorization rule of job tokens compares the stable ID
// too. This check does not rely on it.
func (s *Service) jobTokenWrite(ctx context.Context, c Change) error {
	job := c.Subject.Job
	if job == nil {
		return fmt.Errorf("%w: a job token with no job writes no state", identity.ErrDenied)
	}

	for i := range c.Units {
		read, err := s.unitOf(ctx, c.Units[i])
		if err != nil {
			return fmt.Errorf("unit of the write of job %s: %w", job.Job, err)
		}

		held := func(j identity.Object) bool { return sameUnitID(j, read.info.Current) }
		// The current reference of an unknown unit has no stable ID, so no unit of
		// the job matches it.
		if !slices.ContainsFunc(job.Units, held) {
			return fmt.Errorf("%w: job %s does not hold the unit %q", identity.ErrDenied, job.Job, c.Units[i].String())
		}
	}

	if !job.PassedApply && !c.PlanLock {
		return fmt.Errorf(
			"%w: phase %s of job %s did not pass change.apply, and writes only the lock of its plan",
			identity.ErrDenied, job.Phase, job.Job,
		)
	}

	return nil
}

// limitedAuthorizer is the identity.Authorizer that LimitedAuthorizer gives.
type limitedAuthorizer struct {
	inner identity.Authorizer
	svc   *Service
}

// LimitedAuthorizer returns an identity.Authorizer that asks inner first,
// and asks svc for the access limits when inner allows. ListObjects leaves out a
// namespace that a limit forbids, for an action on namespaces only. The caller of
// a list of other objects asks identity.Probe for each object.
//
//nolint:ireturn // The decorator is an identity.Authorizer, and its callers take that port.
func LimitedAuthorizer(inner identity.Authorizer, svc *Service) identity.Authorizer {
	return limitedAuthorizer{inner: inner, svc: svc}
}

// Authorize returns the error of the grants, then the error of the access
// limits. A refusal of a limit wraps ErrLimited and identity.ErrDenied.
func (a limitedAuthorizer) Authorize(
	ctx context.Context,
	p identity.Principal,
	action identity.Action,
	obj identity.Object,
) error {
	if err := a.inner.Authorize(ctx, p, action, obj); err != nil {
		return fmt.Errorf("grants: %w", err)
	}

	return a.svc.LimitsAllow(ctx, p, action, obj)
}

// Probe is what identity.Probe calls. It gives the answer of Authorize and writes
// no decision record.
func (a limitedAuthorizer) Probe(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if err := identity.Probe(ctx, a.inner, p, action, obj); err != nil {
		return fmt.Errorf("grants: %w", err)
	}

	return a.svc.ProbeLimits(ctx, p, action, obj)
}

// jobStartup is an authorizer that decides the start-up reads of a job token, as
// identity.JobTokenRule does.
type jobStartup interface {
	AuthorizeStartupRead(ctx context.Context, p identity.Principal, ns namespace.Name) (string, error)
	JobOrganization(ctx context.Context, p identity.Principal) (namespace.Name, string, error)
}

// AuthorizeStartupRead asks inner for the read of the entitlements of ns by the
// job token p, and then asks for the access limits of that read. The stricter
// answer wins. It refuses when inner decides no start-up read.
func (a limitedAuthorizer) AuthorizeStartupRead(
	ctx context.Context, p identity.Principal, ns namespace.Name,
) (string, error) {
	obj := identity.NamespaceObject(ns)

	reader, ok := a.inner.(jobStartup)
	if !ok {
		return "", &identity.DeniedError{Subject: p.Subject, Action: identity.ActionNamespaceRead, Object: obj}
	}

	grantID, err := reader.AuthorizeStartupRead(ctx, p, ns)
	if err != nil {
		return "", fmt.Errorf("job rule: %w", err)
	}

	if err := a.svc.LimitsAllow(ctx, p, identity.ActionNamespaceRead, obj); err != nil {
		return "", err
	}

	return grantID, nil
}

// JobOrganization asks inner for the organization of the job of p, and then asks
// for the access limits of the two reads that the answer needs: the read of the
// caller and the read of that organization. It refuses when inner decides no
// start-up read.
func (a limitedAuthorizer) JobOrganization(
	ctx context.Context, p identity.Principal,
) (namespace.Name, string, error) {
	reader, ok := a.inner.(jobStartup)
	if !ok {
		return "", "", &identity.DeniedError{
			Subject: p.Subject, Action: identity.ActionCallerRead, Object: identity.CallerObject(),
		}
	}

	ns, grantID, err := reader.JobOrganization(ctx, p)
	if err != nil {
		return "", "", fmt.Errorf("job rule: %w", err)
	}

	if err := a.svc.LimitsAllow(ctx, p, identity.ActionCallerRead, identity.CallerObject()); err != nil {
		return "", "", err
	}

	if err := a.svc.LimitsAllow(ctx, p, identity.ActionNamespaceRead, identity.NamespaceObject(ns)); err != nil {
		return "", "", err
	}

	return ns, grantID, nil
}

// DiscoveryGrantID names the grant that inner names. It decides nothing about the
// access limits: a discovery route asks CheckLimits or ProbeLimits after it.
func (a limitedAuthorizer) DiscoveryGrantID(
	ctx context.Context, p identity.Principal, ns namespace.Name,
) (string, error) {
	return identity.DiscoveryGrantOf(ctx, a.inner, p, ns)
}

// GrantID names the grant that inner names. It decides nothing: a caller asks it
// after Authorize allowed the action.
func (a limitedAuthorizer) GrantID(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) (string, error) {
	return identity.GrantOf(ctx, a.inner, p, action, obj)
}

// CheckLimits asks authz for the access limits alone, for a route that allowed
// p by another rule than a grant for action, for example a grant inside obj. An
// authz with no access limits allows. A refusal has a decision record.
func CheckLimits(
	ctx context.Context, authz identity.Authorizer, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if limited, ok := authz.(limitedAuthorizer); ok {
		return limited.svc.LimitsAllow(ctx, p, action, obj)
	}

	return nil
}

// ProbeLimits gives the answer of CheckLimits and writes no decision record. It
// is for the filter of a list.
func ProbeLimits(
	ctx context.Context, authz identity.Authorizer, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if limited, ok := authz.(limitedAuthorizer); ok {
		return limited.svc.ProbeLimits(ctx, p, action, obj)
	}

	return nil
}

// LimitsExist reports whether an access limit can refuse a call that authz decides. A
// list asks it before it reads what ProbeLimits needs for each object. It returns true
// when the server cannot read whether a limit exists: ProbeLimits then decides.
func LimitsExist(ctx context.Context, authz identity.Authorizer) bool {
	limited, ok := authz.(limitedAuthorizer)

	return ok && !limited.svc.noLimits(ctx)
}

// decideAccess is CheckAccess, or ProbeAccess when how records nothing.
func (s *Service) decideAccess(ctx context.Context, call AccessCall, how recording) error {
	// A server with no access limit in any scope needs no more reads. When it
	// cannot read whether a limit exists, the reads below decide: they refuse
	// the call when they fail too, and they keep a break-glass account free.
	if s.noLimits(ctx) {
		return nil
	}

	// The two reads of the limits below share one read of the store.
	if memoOf(ctx) == nil {
		ctx = withFactMemo(ctx)
	}

	// A call that no limit covers needs no subject. The gates refuse a
	// principal of a kind that they do not know, for example an agent, and
	// that refusal must not reach a call that has no limit.
	covered, limitsErr := s.hasLimits(ctx, call)
	if limitsErr == nil && !covered {
		return nil
	}

	subject, err := s.subjects.Subject(ctx, call.Principal)
	if errors.Is(err, ErrPrincipalUnsupported) && limitsErr == nil {
		return s.refusePrincipal(ctx, call, how)
	}

	if err != nil {
		return fmt.Errorf("access limits of %s: %w", call.Action, errors.Join(err, limitsErr))
	}

	// A break-glass account is outside the limits, also when the server cannot
	// read them: a damaged limit must not lock out the account that repairs it.
	if subject.BreakGlassAccount {
		return nil
	}

	// checkLimits reads the limits, so a read that failed above fails the call
	// here, or succeeds now and decides.
	return s.checkLimits(ctx, subject, call, how)
}

// limitDenial returns err, and wraps identity.ErrDenied when it is a refusal of
// a limit.
func limitDenial(err error) error {
	if err == nil {
		return nil
	}

	if errors.Is(err, identity.ErrDenied) {
		return err
	}

	// Only a refusal of a limit is a denial. A store or engine failure keeps its
	// own cause and does not match identity.ErrDenied. It still refuses the
	// call, because Authorize returns a non-nil error.
	// Defense in depth: the caller denies on any error; this check stays so that
	// a failure is never classified as an access refusal.
	if _, ok := errors.AsType[*RefusalError](err); ok {
		return fmt.Errorf("%w: %w", identity.ErrDenied, err)
	}

	return err
}
