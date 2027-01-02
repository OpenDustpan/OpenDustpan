package job

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// missingPort reports whether cfg lacks a required port.
func (c *ServiceConfig) missingPort() bool {
	for _, missing := range []bool{
		c.Store == nil, c.Units == nil, c.Planner == nil, c.Decider == nil, c.Authorizer == nil,
		c.Profiles == nil, c.Gates == nil, c.Fences == nil, c.Denials == nil, c.Log == nil, c.SourceLimit == nil,
		c.FreshAccess == nil, len(c.Executors) == 0,
	} {
		if missing {
			return true
		}
	}

	return false
}

// indexExecutors returns the executors by kind. It returns ErrInvalid for a
// nil executor, an unknown kind and two executors of one kind.
func indexExecutors(list []Executor) (map[ExecutorKind]Executor, error) {
	executors := make(map[ExecutorKind]Executor, len(list))

	for _, e := range list {
		if e == nil || !e.Kind().Valid() || executors[e.Kind()] != nil {
			return nil, fmt.Errorf("%w: the job service needs one executor for each kind", ErrInvalid)
		}

		executors[e.Kind()] = e
	}

	return executors, nil
}

// checkRequest returns the source kind of the start and the error of a
// request that is not valid. It changes nothing in req.
func checkRequest(a Actor, req *StartRequest, f *followsAdmission) (SourceKind, error) {
	if a.Principal.Subject == "" {
		return "", fmt.Errorf("%w: a start needs a principal", ErrInvalid)
	}

	// A job runs with the job token of its phase. A job that could start a job
	// would let any step widen what it runs, and loop. Defense in depth: the
	// grants of a job token hold no start action. This check stays so that a
	// role with too many actions never lets a job token start a job.
	if a.Principal.ClaimsJob() {
		// The refusal is not a missing permission, so it is a policy refusal
		// of the job and not a denial.
		return "", fmt.Errorf("%w: a job token cannot start a job", ErrPolicyDenied)
	}

	err := checkAgentRef(a.Agent)
	if err != nil {
		return "", err
	}

	err = checkKinds(req)
	if err != nil {
		return "", err
	}

	err = checkText(req)
	if err != nil {
		return "", err
	}

	err = checkBreakGlass(a, req.BreakGlass)
	if err != nil {
		return "", err
	}

	source, err := sourceOf(a, req.Source)
	if err != nil {
		return "", err
	}

	err = checkTrigger(a, source, req.Trigger, f)
	if err != nil {
		return "", err
	}

	return source, nil
}

// checkAgentRef returns ErrInvalid for an agent reference that the agent
// block of an audit entry cannot hold: more than audit.MaxAgentFieldLen
// bytes, bytes that are not valid UTF-8, or a hidden character. An empty
// reference names no agent and is valid. The check runs before the policy
// and before any write, so a refused start leaves no job and no entry.
//
// Defense in depth: audit.NewOrigin in entry and the Validate check of the
// audit store refuse the same values. This check stays so that the start
// is refused before the policy and the gates see the reference, and does not
// rely on either of them.
func checkAgentRef(ref AgentRef) error {
	if ref.IsZero() {
		return nil
	}

	s := string(ref)

	switch {
	case len(s) > audit.MaxAgentFieldLen:
		return fmt.Errorf("%w: an agent reference has at most %d bytes", ErrInvalid, audit.MaxAgentFieldLen)
	case !utf8.ValidString(s):
		return fmt.Errorf("%w: an agent reference holds valid UTF-8 only", ErrInvalid)
	case ident.HasHidden(s):
		return fmt.Errorf("%w: an agent reference holds no hidden character", ErrInvalid)
	}

	return nil
}

// checkKinds checks the operation, the executor and the purpose of req, and that
// a drift check is a refresh.
func checkKinds(req *StartRequest) error {
	if !req.Operation.Valid() {
		return fmt.Errorf("%w: unknown operation", ErrInvalid)
	}

	if req.Executor != "" && !req.Executor.Valid() {
		return fmt.Errorf("%w: unknown executor %q", ErrInvalid, req.Executor)
	}

	if !req.Purpose.Valid() {
		return fmt.Errorf("%w: unknown purpose %q", ErrInvalid, req.Purpose)
	}

	if req.Purpose == PurposeDriftCheck && req.Operation != OperationRefresh {
		return fmt.Errorf("%w: a %s has the operation %s, not %s", ErrInvalid, req.Purpose, OperationRefresh,
			req.Operation)
	}

	return nil
}

// checkText checks the idempotency key, the required labels and the reason
// of req.
func checkText(req *StartRequest) error {
	err := checkKey(req.IdempotencyKey)
	if err != nil {
		return err
	}

	// Defense in depth: the HTTP decode of the start body refuses the same
	// labels. This check stays so that a feature of the server, or a new
	// caller, cannot start a job with labels that break the syntax, and it
	// does not rely on the decode.
	err = ValidateRequiredLabels(req.RequiredLabels)
	if err != nil {
		return err
	}

	err = audit.ValidateReason(req.Reason)
	if err != nil {
		return fmt.Errorf("%w: reason: %w", ErrInvalid, err)
	}

	return nil
}

// sourceOf returns the source kind of a start: the kind that the caller
// gave, or the default for the actor. The start of an agent has the source
// kind agent: it returns ErrInvalid when the caller gives another kind for an
// agent, so that a policy never sees the start of an agent as a start of a
// person, a schedule or a feature of the server.
func sourceOf(a Actor, given SourceKind) (SourceKind, error) {
	switch {
	case given == "" && !a.Agent.IsZero():
		return SourceAgent, nil
	case given == "":
		return SourceAPI, nil
	case !given.Valid():
		return "", fmt.Errorf("%w: %q is not a source kind", ErrInvalid, given)
	case !a.Agent.IsZero() && given != SourceAgent:
		return "", fmt.Errorf("%w: the start of an agent has the source kind %s, not %s", ErrInvalid, SourceAgent,
			given)
	default:
		return given, nil
	}
}

// checkBreakGlass checks a request for break-glass. An agent cannot ask for
// it, and it needs a reason.
func checkBreakGlass(a Actor, bg *BreakGlass) error {
	if bg == nil {
		return nil
	}

	if !a.Agent.IsZero() {
		return fmt.Errorf("%w: an agent cannot ask for break-glass", ErrAgentDenied)
	}

	if bg.Reason == "" {
		return fmt.Errorf("%w: a break-glass needs a reason", ErrInvalid)
	}

	err := audit.ValidateReason(bg.Reason)
	if err != nil {
		return fmt.Errorf("%w: break-glass reason: %w", ErrInvalid, err)
	}

	return nil
}

// checkKey returns ErrInvalid for an idempotency key that is longer than
// MaxIdempotencyKey bytes or holds a byte that is not printable ASCII. An
// empty key is valid.
func checkKey(key string) error {
	if len(key) > MaxIdempotencyKey {
		return fmt.Errorf("%w: an idempotency key has at most %d characters", ErrInvalid, MaxIdempotencyKey)
	}

	for i := range len(key) {
		if key[i] < ' ' || key[i] > '~' {
			return fmt.Errorf("%w: an idempotency key has printable ASCII characters only", ErrInvalid)
		}
	}

	return nil
}

// errNoUnit is the one text for a unit that does not exist and a unit that
// the caller may not start a job on, so that the answer is no oracle for the
// names of units.
const errNoUnit = "the unit does not exist, or you cannot start a job on it"

// checkUnitName returns an error that wraps ErrInvalid when name is not
// valid UTF-8 or holds a hidden rune.
//
// Defense in depth: identity.UnitObject and identity.ParseObject refuse such
// a name, and the handler of the API checks the name of the unit too. This
// check stays so that a feature of the server never puts a name with a hidden
// character in the audit entry of a job, or in a lookup, and it does not rely
// on those layers.
func checkUnitName(name string) error {
	if !utf8.ValidString(name) || ident.HasHidden(name) {
		return fmt.Errorf("%w: the name of the unit has a character that it cannot have", ErrInvalid)
	}

	return nil
}

func (s *service) startUnit(
	ctx context.Context,
	a Actor,
	source SourceKind,
	req *StartRequest,
	f *followsAdmission,
) (identity.Object, error) {
	if f != nil {
		if err := s.admitFollows(ctx, a, req, f); err != nil {
			return identity.Object{}, err
		}
	}
	unit, err := s.unitOf(ctx, a, source, req)
	if f != nil && err != nil {
		return identity.Object{}, s.followsRefusal(ctx, f, err)
	}
	if f != nil && unit != f.Expected.Unit {
		return identity.Object{}, identity.ErrDenied
	}
	return unit, err
}

// unitOf finds the unit. A unit that does not exist gives an error that wraps
// identity.ErrDenied with the text that a refusal of the actions has, so that
// the answer is no oracle for the names of units.
func (s *service) unitOf(ctx context.Context, a Actor, source SourceKind, req *StartRequest) (identity.Object, error) {
	ref := req.Unit
	if !ref.IsUnit() {
		return identity.Object{}, fmt.Errorf("%w: the object of a job must be a unit", ErrInvalid)
	}

	if err := checkUnitName(ref.UnitName()); err != nil {
		return identity.Object{}, err
	}

	if err := s.authorizeReference(ctx, a, source, req); err != nil {
		return identity.Object{}, err
	}

	unit, err := s.units.Unit(ctx, ref)

	switch {
	case unitMissing(err):
		return identity.Object{}, fmt.Errorf("%w: %s", identity.ErrDenied, errNoUnit)
	case err != nil:
		return identity.Object{}, fmt.Errorf("find unit: %w", err)
	default:
	}

	// Defense in depth: the resolver and the planner check the unit too.
	// This check stays so that a new resolver cannot give the service a unit
	// of another namespace or a unit with no stable ID.
	if !unit.IsUnit() || unit.UnitID() == "" || unit.Namespace() != ref.Namespace() || unit.Tool() != ref.Tool() ||
		unit.UnitName() != ref.UnitName() {
		return identity.Object{}, fmt.Errorf("%w: the unit resolver gave another unit than %s", ErrInvalid,
			ref.String())
	}

	return unit, nil
}

// unitMissing says that the unit does not exist. A failed check does not prove
// it, also when its error wraps ErrNotFound.
func unitMissing(err error) bool {
	return errors.Is(err, ErrNotFound) && !errors.Is(err, ErrCheckUnavailable)
}

// preAuthorize returns nil when the principal of a holds the start action of
// one executor that can do the operation of req, and a *DeniedError for the
// last refusal on a resolved unit. For a name, report the runner action first.
// A request that names an executor is checked for that executor alone.
func (s *service) preAuthorize(ctx context.Context, a Actor, unit identity.Object, req *StartRequest) error {
	kinds := []ExecutorKind{ExecutorRunner, ExecutorWriteBack}
	if req.Executor != "" {
		kinds = []ExecutorKind{req.Executor}
	}

	var denied error

	for _, k := range kinds {
		action, err := startActionFor(k, req.Operation, req.Purpose)
		if err != nil {
			if len(kinds) == 1 {
				return err
			}

			continue
		}

		err = s.authorizer.Authorize(ctx, a.Principal, action, unit)

		switch {
		case err == nil:
			return nil
		case errors.Is(err, identity.ErrDenied):
			if denied == nil || unit.UnitID() != "" {
				denied = &DeniedError{Action: action, Object: unit, Err: err}
			}
		default:
			return fmt.Errorf("authorize %s: %w", action, err)
		}
	}

	if denied == nil {
		return fmt.Errorf("%w: no executor does %s", ErrUnsupported, req.Operation)
	}

	return denied
}

// authorizeFields checks the extra actions of the pool and the location of
// req (see RequestRequirements). It runs before the planner: a caller without
// them learns nothing about the pools or the code of the unit from the errors
// of the planner.
func (s *service) authorizeFields(ctx context.Context, a Actor, unit identity.Object, req *StartRequest) error {
	return s.authorizeAll(ctx, a, RequestRequirements(req, unit))
}

// authorize checks the start actions of spec for the principal of a, and
// returns a *DeniedError for the first one that the authorizer refuses. It
// fails closed: an error of the authorizer refuses.
func (s *service) authorize(ctx context.Context, a Actor, spec *Spec, req *StartRequest) error {
	reqs, err := StartRequirements(*spec, req.BreakGlass)
	if err != nil {
		return err
	}

	// Defense in depth: authorizeFields checked the actions of the pool and
	// the location before the planner ran. This check stays so that the
	// actions hold for the spec whatever the order of the calls.
	reqs = append(reqs, RequestRequirements(req, spec.Unit)...)

	err = s.authorizeAll(ctx, a, reqs)

	denied, ok := errors.AsType[*DeniedError](err)
	if ok && denied.Action == ActionNamespaceBreakFreeze {
		return s.breakFreezeDenial(ctx, a, req, denied)
	}

	return err
}

// breakFreezeDenial returns the refusal of a break-glass start that the
// authorizer denied for the break-freeze action. When a freeze of the
// namespace of denied is active, the start is refused as a frozen start: the
// same 409 that any start without break-glass gets. Like every ErrFrozen
// refusal, it writes its denial entry through recordFrozen, and the entry
// names the break-freeze action, so the audit log records what was refused.
// When no freeze is active, or the freezes cannot be read, it returns denied
// unchanged, so the answer never names a freeze that does not exist.
func (s *service) breakFreezeDenial(ctx context.Context, a Actor, req *StartRequest, denied *DeniedError) error {
	ns := denied.Object.Namespace()
	if ns == "" {
		return denied
	}

	if s.freezes == nil {
		return denied
	}

	now := s.now()

	active, found, err := findActiveFreeze(ctx, s.freezes, ns, now)
	if err != nil {
		// The denial stands on its own, so a failed read keeps it.
		s.log.ErrorContext(ctx, "read the freezes of a namespace", slog.String("namespace", string(ns)),
			slog.String("error", err.Error()))

		return denied
	}

	if !found {
		return denied
	}

	refused := &StartRefusalError{
		Action: denied.Action, Object: denied.Object,
		Err: fmt.Errorf("%w: the break-freeze action is required for a break-glass start",
			&FrozenError{Freeze: active.ID}),
	}

	fence, err := s.fences.Fence(ctx, ns)
	if err != nil {
		// Fail closed: the start stays refused, and the error says that no
		// denial entry exists.
		return fmt.Errorf("%w; the denial entry is not written: fence of %s: %w", refused, ns, err)
	}

	return s.recordFrozen(ctx, fence, s.refusedEntry(a, req, denied.Action, denied.Object), refused)
}

// refusedEntry returns the entry of the refusal of a start of action on
// object, before the service plans a job. The caller sets the outcome and the
// reason.
func (s *service) refusedEntry(a Actor, req *StartRequest, action identity.Action, object identity.Object) audit.Entry {
	channel := req.Channel
	if channel == "" {
		channel = audit.ChannelAPI
	}

	return audit.Entry{
		At: s.now().UTC(), Namespace: object.Namespace(), Subject: a.Principal.Subject, IDPSubject: "",
		TokenID: a.Principal.TokenID, Action: string(action), Object: object.String(), Version: "",
		ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: req.SourceIP,
		UserAgent: req.UserAgent, Channel: channel, Kind: audit.KindChange, Outcome: audit.OutcomeDenied,
		RequestID: req.RequestID, ObjectID: object.UnitID(), PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: string(a.Principal.Kind), JobID: "", Reason: "",
		Origin: nil,
	}
}

// authorizeAll asks the authorizer for each requirement, in order, and
// returns a *DeniedError for the first one that the authorizer refuses.
func (s *service) authorizeAll(ctx context.Context, a Actor, reqs []Requirement) error {
	for i := range reqs {
		r := &reqs[i]

		err := s.authorizer.Authorize(ctx, a.Principal, r.Action, r.Object)

		switch {
		case err == nil:
		case errors.Is(err, identity.ErrDenied):
			return &DeniedError{Action: r.Action, Object: r.Object, Err: err}
		default:
			return fmt.Errorf("authorize %s: %w", r.Action, err)
		}
	}

	return nil
}

// gateReadError keeps the public refusal and its cause for existing callers.
// Callers that need to retry a failed read can also match ErrCheckUnavailable.
type gateReadError struct{}

func (gateReadError) Error() string {
	return ErrGateEnforced.Error() + ": the gates of the unit cannot be read, so the start is refused"
}

func (gateReadError) Unwrap() error { return ErrGateEnforced }

func (gateReadError) Is(target error) bool { return target == ErrCheckUnavailable }

// checkGates returns an error that wraps ErrGateEnforced when an enforced
// gate covers the unit of the job. Defense in depth: the
// gate service refuses the writes of state with these gates too. This check
// stays so that a job never starts on a unit whose gate nobody evaluates at
// the start, and it fails closed when the guard cannot answer.
//
// It also refuses a job that needs a part that this server does not have. The
// claim of each phase asks the same question and does not rely on this check.
func (s *service) checkGates(ctx context.Context, unit identity.Object, spec *Spec) error {
	changes := spec.ChangesResources()

	if changes {
		if err := s.gates.MissingParts(); err != nil {
			return fmt.Errorf("start %s: %w", spec.Operation, err)
		}
	}

	enforced, err := s.gates.Enforced(ctx, unit)
	if err != nil {
		// The text of the cause may hold detail of a driver. The log keeps it
		// and the caller reads a fixed text.
		s.log.ErrorContext(ctx, "read the gates of a unit", slog.String("unit", unit.String()),
			slog.String("error", err.Error()))

		return gateReadError{}
	}

	if !changes {
		enforced = gatesOfPlan(enforced)
	}

	if len(enforced) > 0 {
		return &GateError{Gates: enforced}
	}

	return nil
}

// decided is what a start decided before the job is stored.
type decided struct {
	source SourceKind
	req    *StartRequest
	spec   Spec
	kinds  []PhaseKind
	gates  [][]Gate
	bg     *BreakGlass
	// starterID is the stable ID of the principal record of the starter, or
	// empty when the starter has no record.
	starterID string
}

// starterIDOf reads the stable ID of the principal record of the starter of a
// start. A starter with no record, or a service with no principal reader,
// gives an empty ID: the job then gets no job token, because the token path
// resolves the starter by this ID only. A read error fails the start.
func (s *service) starterIDOf(ctx context.Context, a Actor) (string, error) {
	if s.principals == nil {
		return "", nil
	}

	id, err := s.principals.IDOf(ctx, a.Principal.Subject)
	if err != nil {
		return "", fmt.Errorf("read the ID of the starter: %w", err)
	}

	return id, nil
}

// checkAllGates returns the first error of checkGates over the gates of each
// phase.
func checkAllGates(gates [][]Gate) error {
	for i := range gates {
		if err := checkGates(gates[i]); err != nil {
			return err
		}
	}

	return nil
}

// create decides, builds the job and stores it.
func (s *service) create(
	ctx context.Context, a Actor, origin startOrigin, req *StartRequest, spec Spec,
) (Job, bool, error) {
	source := origin.source
	exec, ok := s.executors[spec.Executor]
	if !ok {
		return Job{}, false, fmt.Errorf("%w: no executor of kind %q is installed", ErrUnsupported, spec.Executor)
	}

	kinds, err := exec.Phases(ctx, spec)
	if err != nil {
		return Job{}, false, fmt.Errorf("phases: %w", err)
	}

	confirm, err := s.checkAgent(ctx, a, &spec)
	if err != nil {
		return Job{}, false, err
	}

	decision, err := s.decider.Decide(ctx, DecisionInput{
		Principal: a.Principal, Agent: string(a.Agent), AgentMode: a.Mode, Source: source, Spec: spec,
		Keys: editKeys(&spec),
	})
	if err != nil {
		return Job{}, false, fmt.Errorf("policy: %w", err)
	}

	if !decision.Allow {
		return Job{}, false, fmt.Errorf("%w: %s", ErrPolicyDenied, decision.Reason)
	}

	fence, err := s.fences.Fence(ctx, spec.Unit.Namespace())
	if err != nil {
		return Job{}, false, fmt.Errorf("fence of %s: %w", spec.Unit.Namespace(), err)
	}

	// Defense in depth: a restore during planning must not give an old
	// delivery a new fence or expose the job of its key.
	if deliveryErr := s.checkDeliveryFence(ctx, origin.follows, fence); deliveryErr != nil {
		return Job{}, false, deliveryErr
	}

	bg, err := s.breakGlass(ctx, a, req, &spec, fence)
	if err != nil {
		return Job{}, false, err
	}

	gates := PolicyGates(kinds, decision)

	if gateErr := checkAllGates(gates); gateErr != nil {
		return Job{}, false, gateErr
	}

	if confirm {
		gates = WithConfirmations(kinds, gates)
	}

	starterID, err := s.creationID(ctx, a, origin)
	if err != nil {
		return Job{}, false, err
	}

	return s.startCoded(ctx, a, origin, &codedStart{
		source: source, req: req, spec: spec, kinds: kinds, gates: gates, bg: bg, starterID: starterID,
		fence: fence, policyVersion: decision.PolicyVersion,
	})
}

// checkGates refuses a set of approval gates of one phase that the matching
// cannot count: more than MaxApprovalGates gates, a repeated name, or an empty
// name when the phase holds more than one gate. It is ErrInvalid.
//
// Defense in depth: the decider gives at most one gate for each scope, with a
// unique name. This check stays so that another decider, or a decider with a
// defect, cannot start a job that the matching counts wrongly. matchGates
// refuses a larger set too, and does not rely on this check.
func checkGates(gates []Gate) error {
	if len(gates) > MaxApprovalGates {
		return fmt.Errorf("%w: a phase holds %d approval gates, and the most is %d",
			ErrInvalid, len(gates), MaxApprovalGates)
	}

	seen := make(map[string]bool, len(gates))

	for i := range gates {
		name := gates[i].Name
		if name == "" && len(gates) > 1 {
			return fmt.Errorf("%w: gate %d of a phase with %d gates has no name", ErrInvalid, i, len(gates))
		}

		if seen[name] {
			return fmt.Errorf("%w: two gates of a phase have the name %q", ErrInvalid, clip(name))
		}

		seen[name] = true
	}

	return nil
}

// checkAgent applies the agent mode with the switches of the user.
func (s *service) checkAgent(ctx context.Context, a Actor, spec *Spec) (bool, error) {
	var sw DirectSwitches
	if !a.Agent.IsZero() && s.switches != nil {
		sw = s.switches(ctx, spec.Unit.Namespace(), a.Principal.Subject)
	}

	return CheckAgent(spec, a, sw)
}

// breakGlass returns the break-glass of the job: the request, with the ID of
// the freeze that it passes. It returns nil for no request. A request needs
// an active freeze, so a record of a break-glass always names what it broke.
// A failed read of the freezes refuses the start, and the refusal writes its
// denial entry, as the freeze gate of persist does. The entry names the start
// action on the unit. The failures of the write are the ones that
// recordFrozen names.
func (s *service) breakGlass(
	ctx context.Context, a Actor, req *StartRequest, spec *Spec, fence namespace.Fence,
) (*BreakGlass, error) {
	bg := req.BreakGlass
	if bg == nil {
		return nil, nil //nolint:nilnil // No request is no break-glass and no error.
	}

	if s.freezes == nil {
		return nil, fmt.Errorf("%w: this server holds no freezes, so break-glass has nothing to pass", ErrInvalid)
	}

	ns := fence.Namespace
	now := s.now()

	active, found, err := findActiveFreeze(ctx, s.freezes, ns, now)
	if err != nil {
		reqs, rerr := StartRequirements(*spec, nil)
		if rerr != nil {
			return nil, fmt.Errorf("%w; the denial entry is not written: %w", err, rerr)
		}

		denial := s.refusedEntry(a, req, reqs[0].Action, spec.Unit)

		return nil, s.writeDenial(ctx, fence, denial, gateFailureReason(err), err)
	}

	if !found {
		return nil, fmt.Errorf("%w: no change freeze of %s is active, so break-glass has nothing to pass",
			ErrInvalid, ns)
	}

	return &BreakGlass{Reason: bg.Reason, Freeze: active.ID}, nil
}

// editKeys returns the key paths that the edits of spec change.
func editKeys(spec *Spec) []string {
	var keys []string

	for i := range spec.Edits {
		for k := range spec.Edits[i].Keys {
			keys = append(keys, spec.Edits[i].Path+"#"+k)
		}
	}

	slices.Sort(keys)

	return keys
}

// newJob builds the job as it is stored: queued, with its phases and their
// gates.
func (s *service) newJob(a Actor, c *decided) Job {
	j := Job{
		ID:          s.newID(),
		NamespaceID: "",
		Spec:        c.spec,
		State:       StateQueued,
		WaitsFor:    "", Wait: WaitNone,
		Reason: "",
		Phases: make(
			[]Phase,
			len(c.kinds),
		),
		Current:     0,
		StartedBy:   a.Principal.Subject,
		StartedByID: c.starterID,
		StartedWith: startCredential(a.Principal),
		Source:      c.source,
		Agent:       string(a.Agent),
		AgentMode:   a.Mode,
		BreakGlass:  c.bg,
		Trigger:     copyTrigger(c.req.Trigger),
		Delivery:    nil,
		Closed:      nil,
		Intent:      nil, NoPush: nil,
		Cleanup:          nil,
		Verification:     VerificationNone,
		VerificationNote: nil,
		IdempotencyKey:   scopedKey(a.Principal.Subject, c.req.IdempotencyKey),
		RequestHash:      requestHash(c.source, c.req, c.starterID),
		Version:          0,
		CreatedAt:        time.Time{},
		UpdatedAt:        time.Time{},
		StateChangedAt:   time.Time{},
		Restored:         nil,
	}

	for i, k := range c.kinds {
		j.Phases[i].Kind = k

		if i < len(c.gates) {
			j.Phases[i].Gates = c.gates[i]
		}
	}

	return j
}

// startCredential returns the kind of the credential of p. An empty kind counts
// as an access token, so a stored empty value always means that no start wrote it.
func startCredential(p identity.Principal) identity.Credential {
	if p.Credential == "" {
		return identity.CredentialAccessToken
	}

	return p.Credential
}

// copyTrigger returns a copy of ref, so that the job never shares memory with
// the request.
func copyTrigger(ref *TriggerRef) *TriggerRef {
	if ref == nil {
		return nil
	}

	c := *ref

	return &c
}

// scopedKey returns the key that the store keeps for the idempotency key of
// a principal: a hash of both, so that another principal with the same
// string gets another job, and the table never holds the key of a client.
func scopedKey(subject, key string) string {
	if key == "" {
		return ""
	}

	sum := sha256.Sum256([]byte(subject + "\x00" + key))

	return "k1:" + hex.EncodeToString(sum[:])
}

// requestHash returns the hash of the whole request of a start, or "" for a
// request with no idempotency key. The store compares it when a key names a
// job that exists: the same key with another reason, another pool name, other
// required labels, another code location or another source kind is another
// request, and fails
// with ErrKeyConflict. The store compares the spec too. The spec alone is not
// enough, because it holds neither the reason nor the pool name as the caller
// gave it.
func requestHash(source SourceKind, req *StartRequest, starterID string) string {
	if req.IdempotencyKey == "" {
		return ""
	}

	var b strings.Builder

	// Each field has its length in front, so that no two requests share the
	// bytes that are hashed.
	put := func(s string) {
		b.WriteString(strconv.Itoa(len(s)))
		b.WriteByte(':')
		b.WriteString(s)
		b.WriteByte(';')
	}

	put(string(source))
	if source == SourceTrigger {
		put(starterID)
		put(req.Unit.UnitID())
	}
	put(req.Unit.String())
	put(string(req.Operation))
	put(string(req.Purpose))
	put(string(req.Executor))
	put(req.Pool)

	// The count of the labels joins the hash, so that the labels never read
	// as the fields after them.
	put(strconv.Itoa(len(req.RequiredLabels)))

	for _, k := range slices.Sorted(maps.Keys(req.RequiredLabels)) {
		put(k)
		put(req.RequiredLabels[k])
	}

	loc := &req.Location
	for _, f := range []string{loc.Connection, loc.Repository, loc.Ref, loc.Directory, loc.Revision} {
		put(f)
	}

	put(string(req.Delivery))
	put(req.Reason)

	if req.BreakGlass != nil {
		put(req.BreakGlass.Reason)
	} else {
		put("")
	}

	// A marker says whether the request has a trigger, so that the fields of
	// a trigger never read as the edits of a request without one.
	if req.Trigger != nil {
		put("trigger")
		put(req.Trigger.ID)
		put(req.Trigger.Saver)
	} else {
		put("")
	}

	// The count of the keys of each edit joins the hash, so that the keys of
	// one edit never read as the keys of another. The edits are last, so
	// these counts separate them without a count of the edits.
	for i := range req.Edits {
		put(req.Edits[i].Path)
		put(strconv.Itoa(len(req.Edits[i].Keys)))

		for _, k := range slices.Sorted(maps.Keys(req.Edits[i].Keys)) {
			put(k)
			put(string(req.Edits[i].Keys[k]))
		}
	}

	sum := sha256.Sum256([]byte(b.String()))

	return "r1:" + hex.EncodeToString(sum[:])
}

// entry returns the audit entry of the start of j: the principal, the start
// action, the unit, and the job ID, source, operation and any policy version
// in its changes.
func (s *service) entry(a Actor, req *StartRequest, j *Job, policyVersion string) (audit.Entry, error) {
	actions, err := StartRequirements(j.Spec, j.BreakGlass)
	if err != nil {
		return audit.Entry{}, err
	}

	kind, reason := audit.KindChange, req.Reason
	if j.BreakGlass != nil {
		kind, reason = audit.KindOverride, j.BreakGlass.Reason
	}

	channel := req.Channel
	if channel == "" {
		channel = audit.ChannelAPI
	}

	origin, err := audit.NewOrigin(audit.OriginArgs{
		Run:          agentRunOf(a.Agent, channel),
		Session:      agentSessionOf(a.Agent, channel),
		Tool:         "",
		ArgsDigest:   "",
		BreakGlass:   j.BreakGlass != nil,
		SecretStage:  "",
		DelegationID: "",
	})
	if err != nil {
		return audit.Entry{}, err
	}

	return audit.Entry{
		At: s.now().UTC(), Namespace: j.Spec.Unit.Namespace(), Subject: a.Principal.Subject, IDPSubject: "",
		TokenID: a.Principal.TokenID, Action: string(actions[0].Action), Object: j.Spec.Unit.String(), Version: "",
		ValuePath: "", ValueCount: nil, Changes: startChanges(j, policyVersion), SourceIP: req.SourceIP,
		UserAgent: req.UserAgent, Channel: channel, Kind: kind, Outcome: audit.OutcomeSuccess,
		RequestID: req.RequestID, ObjectID: j.Spec.Unit.UnitID(), PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: string(a.Principal.Kind), JobID: "", Reason: reason,
		Origin: origin,
	}, nil
}

// agentRunOf answers the agent run of the audit entry of a start: the run
// ID of a call of the built-in agent, and empty for a call of an outside
// agent, which names its MCP session instead. A start with no agent has no
// run.
func agentRunOf(ref AgentRef, channel audit.Channel) string {
	if ref.IsZero() || channel == audit.ChannelMCP || channel == audit.ChannelMCPProxy {
		return ""
	}

	return string(ref)
}

// agentSessionOf answers the agent session of the audit entry of a start:
// the MCP session ID of an outside agent, or the run ID of the built-in
// agent. A start with no agent has no session.
func agentSessionOf(ref AgentRef, _ audit.Channel) string {
	if ref.IsZero() {
		return ""
	}

	return string(ref)
}

// startChanges returns the changes of the audit entry of a start. The agent
// of the start lives in the agent block of the entry, never in a change key.
func startChanges(j *Job, policyVersion string) []audit.Change {
	changes := []audit.Change{
		{Key: "job", Old: nil, New: string(j.ID), Layer: "", TakesEffect: ""},
		{Key: "source", Old: nil, New: string(j.Source), Layer: "", TakesEffect: ""},
		{Key: "operation", Old: nil, New: string(j.Spec.Operation), Layer: "", TakesEffect: ""},
	}

	if policyVersion != "" {
		changes = append(changes, audit.Change{
			Key: "policy-version", Old: nil, New: policyVersion, Layer: "", TakesEffect: "",
		})
	}

	if j.Spec.Purpose != PurposeNone {
		changes = append(changes, audit.Change{
			Key: "purpose", Old: nil, New: string(j.Spec.Purpose), Layer: "", TakesEffect: "",
		})
	}

	if labels := j.Spec.RequiredLabels(); len(labels) > 0 {
		pairs := make([]string, 0, len(labels))
		for _, k := range slices.Sorted(maps.Keys(labels)) {
			pairs = append(pairs, k+"="+labels[k])
		}

		changes = append(changes, audit.Change{
			Key: "required-labels", Old: nil, New: strings.Join(pairs, ","), Layer: "", TakesEffect: "",
		})
	}

	if j.BreakGlass != nil {
		changes = append(changes, audit.Change{
			Key: "freeze", Old: nil, New: j.BreakGlass.Freeze, Layer: "", TakesEffect: "",
		})
	}

	if j.Trigger != nil {
		changes = append(changes,
			audit.Change{Key: "trigger", Old: nil, New: j.Trigger.ID, Layer: "", TakesEffect: ""},
			audit.Change{Key: "trigger-saver", Old: nil, New: j.Trigger.Saver, Layer: "", TakesEffect: ""},
		)
	}

	return append(changes, editChanges(j)...)
}

// persist stores the new job. A job whose first phase has no open gate
// starts dispatched. A unit that another change holds, or a manual lock,
// queues the job with the wait reason instead of failing it. A gate that
// needs approval stores the job in awaiting-approval in the same
// transaction as the create, so a failure never leaves a queued job with a
// closed gate, and a retry with the key finds the job as it should be.
func (s *service) persist(
	ctx context.Context,
	j *Job,
	w *startWrite,
	e audit.Entry,
) (Job, bool, error) {
	fence, checkWrite := w.fence, w.check

	// Defense in depth: the store refuses a clear of an expired key with no
	// audit entry too, and it validates the entry of the start; this check
	// stays so that a new caller cannot create a job with no record.
	if err := e.Validate(); err != nil {
		return Job{}, false, fmt.Errorf("audit entry of the start: %w", err)
	}

	entries := []audit.Entry{e}

	var dispatch *durable.StartRequest
	if firstGateOpen(j) {
		var err error
		dispatch, err = dispatchOf(j)
		if err != nil {
			return Job{}, false, err
		}

		if err := s.checkFreezeGate(ctx, j, fence.Namespace); err != nil {
			return Job{}, false, s.recordGateRefusal(ctx, fence, e, err)
		}
	} else {
		j.State = StateAwaitingApproval
	}

	// Only a store conflict can queue a job. An authorization failure
	// must never enter the retry path, even if it wraps the same error.
	if err := checkWrite(); err != nil {
		return Job{}, false, err
	}

	stored, isNew, err := s.storeStart(ctx, j, dispatch, w, entries)
	if wait := waitOf(dispatch, err); wait != WaitNone {
		j.Wait = wait
		if checkErr := checkWrite(); checkErr != nil {
			return Job{}, false, checkErr
		}

		stored, isNew, err = s.storeStart(ctx, j, nil, w, entries)
	}

	if err == nil {
		return stored, isNew, nil
	}

	// Fail closed: the store refused the job request, so no job starts. The
	// refusal gets a record of its own, because the failed transaction
	// wrote none. If that record fails too, the start stays refused and the
	// error says that the refusal has no record.
	if errors.Is(err, ErrInvalid) {
		if appendErr := s.recordRefusal(ctx, fence, e, refusedStartReason(err)); appendErr != nil {
			return Job{}, false, unrecordedRefusal(err)
		}

		return Job{}, false, &DenialRecordedError{Err: fmt.Errorf("create job: %w", err)}
	}

	return Job{}, false, s.recordFrozen(ctx, fence, e, fmt.Errorf("create job: %w", err))
}

// firstGateOpen reports whether the first phase can start without an approval.
func firstGateOpen(j *Job) bool {
	// No approval exists yet, so the policy counts no signature.
	closedPolicy := gate.ApproverPolicy{Production: true, IsDev: nil}
	// No approval exists here, so the setting changes nothing. true is the closed choice.
	return len(j.Phases) > 0 && GatesStatus(j.Phases[0].Gates, nil, j.StartedBy, closedPolicy, true) == GateOpen
}

// refusedStartReason returns the reason of the audit entry of a start that the
// job store refused as not valid with err. Only a refusal of the unit names
// the unit; every other refusal names the job request.
func refusedStartReason(err error) string {
	if errors.Is(err, ErrUnitOutsideFence) {
		return "start refused: the job store did not accept the unit of the job"
	}

	return "start refused: the job store did not accept the job request"
}

// recordRefusal appends the denial entry of a start that the store refused as
// not valid, with the reason reason, in the namespace of the fence and in its
// own transaction. e is the entry of the start. It logs a failure to append
// and returns the error of the append, so that the caller fails closed: the job
// stays refused, and the caller says that the refusal has no record.
func (s *service) recordRefusal(ctx context.Context, fence namespace.Fence, e audit.Entry, reason string) error {
	ctx, cancel := endContext(ctx)
	defer cancel()

	denial := e
	denial.Namespace = fence.Namespace
	denial.Outcome = audit.OutcomeDenied
	denial.Reason = reason

	if _, err := s.denials.Append(ctx, fence, denial); err != nil {
		s.log.WarnContext(ctx, "append the audit entry of a refused start",
			slog.String("object", e.Object), slog.String("error", err.Error()))

		return fmt.Errorf("append the denial entry of a refused start: %w", err)
	}

	return nil
}

// unrecordedRefusal returns the error of a start that the store refused as not
// valid with refusal, when the denial entry of the refusal was not written. The
// error wraps the sentinels of refusal, so that the caller refuses the start as
// before, and has a fixed text: it holds no text of refusal or of the append,
// because those can hold driver text. An outage often fails the check and the
// append, so the error also keeps ErrCheckUnavailable: a caller that retries
// must not take the outage for a final refusal.
func unrecordedRefusal(refusal error) error {
	err := unrecordedError(refusal)
	if errors.Is(refusal, ErrCheckUnavailable) {
		return unavailableRefusalError{refusal: err}
	}

	return err
}

// unavailableRefusalError adds the match of ErrCheckUnavailable to refusal and keeps
// its text.
type unavailableRefusalError struct{ refusal error }

func (e unavailableRefusalError) Error() string { return e.refusal.Error() }

func (e unavailableRefusalError) Unwrap() error { return e.refusal }

func (unavailableRefusalError) Is(target error) bool { return target == ErrCheckUnavailable }

// unrecordedError returns the fixed text and the sentinels of refusal.
func unrecordedError(refusal error) error {
	if errors.Is(refusal, ErrUnitOutsideFence) {
		return fmt.Errorf("create job: %w: %w: the denial entry of the refused start was not written",
			ErrInvalid, ErrUnitOutsideFence)
	}

	return fmt.Errorf("create job: %w: the denial entry of the refused start was not written", ErrInvalid)
}

// recordFrozen returns err for a refused start. When err is ErrFrozen, it
// first writes the denial entry of the refusal, in one transaction with the
// fence check, and returns err wrapped in a *DenialRecordedError. When that
// write fails, it fails closed: the start stays refused, the error wraps both
// the refusal and the write error, and it is no *DenialRecordedError, so the
// caller knows that no entry exists. A store that is no StartDenier fails the
// same way. When err is ErrFreezeDamaged, a stored freeze that this version
// cannot read, it writes the entry with the reason of the damage the same way.
// Any other err is returned as it is.
//
// Defense in depth: the store refuses a change dispatch in a freeze too, and
// the freeze gate of persist refuses it before the store. This write does not
// rely on either of them: it runs for the refusal of each of them, and for
// the refusal of a break-glass start without the break-freeze action.
func (s *service) recordFrozen(ctx context.Context, fence namespace.Fence, start audit.Entry, err error) error {
	if !errors.Is(err, ErrFrozen) && !errors.Is(err, ErrFreezeDamaged) {
		return err
	}

	reason := frozenReason(err)
	if errors.Is(err, ErrFreezeDamaged) {
		// A damaged freeze has no ID to name: the store read a freeze that
		// this version cannot read, so the refusal never names one.
		reason = "a stored change freeze is damaged, so the start is refused"
	}

	return s.writeDenial(ctx, fence, start, reason, err)
}

// recordGateRefusal returns err for a start that the freeze gate refused. A
// freeze refusal goes through recordFrozen. Any other gate error is a
// fail-closed refusal: no freeze store, a failed freeze read, or too many
// freezes. It gets its denial entry too, and the same marks as recordFrozen.
func (s *service) recordGateRefusal(ctx context.Context, fence namespace.Fence, start audit.Entry, err error) error {
	if errors.Is(err, ErrFrozen) {
		return s.recordFrozen(ctx, fence, start, err)
	}

	return s.writeDenial(ctx, fence, start, gateFailureReason(err), err)
}

// gateFailureReason returns the reason of the denial entry of a start that
// the freeze gate refused because it could not read the freezes.
func gateFailureReason(err error) string {
	switch {
	case errors.Is(err, ErrNoFreezeStore):
		return "no freeze store: the change freezes cannot be read, so the start is refused"
	case errors.Is(err, ErrTooManyFreezes):
		return "too many change freezes to check, so the start is refused"
	default:
		return "the change freezes could not be read, so the start is refused"
	}
}

// writeDenial writes the denial entry of the refused start, with reason, and
// returns err wrapped in a *DenialRecordedError. The failures of the write
// are the ones that recordFrozen names.
func (s *service) writeDenial(
	ctx context.Context, fence namespace.Fence, start audit.Entry, reason string, err error,
) error {
	denial := start
	denial.Outcome = audit.OutcomeDenied
	denial.Kind = audit.KindChange
	denial.Changes = nil
	denial.Reason = reason

	if werr := denial.Validate(); werr != nil {
		return fmt.Errorf("%w; the denial entry is not valid, so none is written: %w", err, werr)
	}

	denier, ok := s.store.(StartDenier)
	if !ok {
		return fmt.Errorf("%w; the store records no denied start, so no denial entry is written", err)
	}

	if werr := denier.DenyStart(ctx, fence, denial); werr != nil {
		return fmt.Errorf("%w; the denial entry is not written: %w", err, werr)
	}

	return &DenialRecordedError{Err: err}
}

// frozenReason returns the reason of the denial entry of a start that err
// refused for a freeze. It names the freeze when err does, and it never
// exceeds the length limit of an audit reason.
func frozenReason(err error) string {
	const prefix = "a change freeze is active"

	frozen, ok := errors.AsType[*FrozenError](err)
	if !ok || frozen.Freeze == "" {
		return prefix
	}

	reason := prefix + ": " + frozen.Freeze
	if r := []rune(reason); len(r) > audit.MaxReasonLen {
		reason = string(r[:audit.MaxReasonLen])
	}

	if audit.ValidateReason(reason) != nil {
		return prefix
	}

	return reason
}

// checkFreezeGate refuses the dispatch of the first phase of j in ns when a
// freeze is active and the job has no break-glass.
//
// Defense in depth: the store refuses a change dispatch in a freeze in the
// transaction of the create. This check stays so that a store that misses the
// rule never starts a job in a freeze. It does not rely on the store. A service
// with no freeze store cannot read a freeze, so it fails closed with
// ErrNoFreezeStore instead of starting the job.
func (s *service) checkFreezeGate(ctx context.Context, j *Job, ns namespace.Name) error {
	if s.freezes == nil {
		return fmt.Errorf("check freeze gate: %w", ErrNoFreezeStore)
	}

	freezeGate, err := NewFreezeGate(ctx, s.freezes, ns, s.now())
	if err != nil {
		return err
	}

	return freezeGate.Allow(j.Phases[0].Kind, j.BreakGlass)
}

// waitOf returns the wait reason for a create with a dispatch that failed
// with err: the unit is busy, or a manual lock or a change hold covers it. The job then queues
// with no dispatch. It returns WaitNone for any other result.
func waitOf(dispatch *durable.StartRequest, err error) WaitReason {
	switch {
	case dispatch == nil:
		return WaitNone
	case errors.Is(err, ErrUnitBusy):
		return WaitUnitBusy
	case errors.Is(err, ErrLocked):
		return WaitLocked
	case errors.Is(err, ErrChangeHold):
		return WaitChangeHold
	default:
		return WaitNone
	}
}

// dispatchOf returns the durable start request of the current phase of j.
func dispatchOf(j *Job) (*durable.StartRequest, error) {
	if j.Current < 0 || j.Current >= len(j.Phases) {
		return nil, fmt.Errorf("%w: no phase to dispatch", ErrInvalid)
	}
	version, err := j.Spec.AssignmentVersion(j.Phases[j.Current].Kind)
	if err != nil {
		return nil, err
	}

	kind := RunnerKind(j.Spec.Pool)
	if j.Spec.Executor == ExecutorWriteBack {
		kind = KindWriteBack
	}

	return &durable.StartRequest{Key: PhaseKey(j.ID, j.Current), Kind: kind, Version: version, Input: nil}, nil
}
