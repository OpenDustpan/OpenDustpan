package trigger

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

// Versions tells the dispatcher which state version of a unit is the last
// final one. The job store records it from the state writes of every tool.
type Versions interface {
	// LastFinal returns the ID of the last final state version of unit, and
	// false when the store recorded none.
	LastFinal(ctx context.Context, unit graph.Unit) (string, bool, error)
}

// Fences gives the fence of a namespace for the audit entries of the
// dispatcher.
type Fences interface {
	// Fence returns the current fence of ns. It returns namespace.ErrNotFound
	// for a namespace that does not exist.
	Fence(ctx context.Context, ns namespace.Name) (namespace.Fence, error)
}

// AuditAppender writes an audit entry. audit.Store implements it.
type AuditAppender interface {
	Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error)
}

// DispatcherConfig holds the ports of a Dispatcher.
type DispatcherConfig struct {
	// Follows resolves the service. Without an identity.Authorizer on this port, the grant check fails closed.
	Follows runAsRecords
	Store   Store
	Starter Starter
	Savers  SaverCheck
	// Units resolves the units for grant checks and refusal entries.
	Units  Units
	Audit  AuditAppender
	Fences Fences
	// Versions is optional. Without it, Upstream fails closed: it cannot verify
	// a state version, so it starts nothing.
	Versions Versions
	// Now is the clock, and time.Now when nil.
	Now func() time.Time
}

type dispatcher struct {
	follows  runAsRecords
	store    Store
	starter  Starter
	savers   SaverCheck
	units    Units
	audit    AuditAppender
	fences   Fences
	versions Versions
	now      func() time.Time
}

// NewDispatcher returns the Dispatcher over the ports of cfg. It returns an
// error that wraps ErrInvalid when a required port is nil.
//
//nolint:ireturn // The port is the contract of the result.
func NewDispatcher(cfg DispatcherConfig) (Dispatcher, error) {
	if cfg.Store == nil || cfg.Starter == nil || cfg.Savers == nil || cfg.Units == nil || cfg.Audit == nil ||
		cfg.Fences == nil {
		return nil, fmt.Errorf("%w: a dispatcher needs a store, a starter, a saver check, units, an audit store "+
			"and fences", ErrInvalid)
	}

	d := &dispatcher{
		follows: cfg.Follows,
		store:   cfg.Store, starter: cfg.Starter, savers: cfg.Savers, units: cfg.Units, audit: cfg.Audit,
		fences: cfg.Fences, versions: cfg.Versions, now: cfg.Now,
	}

	if d.now == nil {
		d.now = time.Now
	}

	return d, nil
}

// Scheduled implements Dispatcher.
func (d *dispatcher) Scheduled(ctx context.Context, ns namespace.Name, id ID, slot time.Time) (job.ID, error) {
	// Defense in depth: IsSlot also refuses the zero time. This check does not
	// rely on IsSlot or on load: it refuses a zero slot before the store read,
	// also for a trigger that does not exist.
	if slot.IsZero() {
		return "", fmt.Errorf("%w: a schedule slot is not zero", ErrInvalid)
	}

	t, err := d.load(ctx, ns, id)
	if err != nil {
		return "", err
	}

	// Defense in depth: a valid row from the store must also match the
	// requested schedule. Never attribute a pool denial to another trigger.
	if t.Unit.Namespace != ns || t.ID != id {
		return "", ErrInvalid
	}

	if t.Kind != KindSchedule {
		return "", fmt.Errorf("%w: trigger %s is not a schedule trigger", ErrInvalid, id)
	}

	// The frequency may have changed since the caller claimed the slot.
	if !IsSlot(t, slot) {
		return "", fmt.Errorf("%w: slot is outside the schedule of trigger %s", ErrInvalid, id)
	}

	return d.start(ctx, &t, startPlan{
		version: "", actor: nil, key: ScheduleKey(id, slot), cause: "schedule slot " + slot.UTC().Format(time.RFC3339),
		source: job.SourceSchedule, location: noLocation(), auditPoolRefusal: true,
		request: RequestInfo{Channel: "", SourceIP: "", UserAgent: "", RequestID: ""},
	})
}

// A failed final version check stops the event. An error from the starter
// belongs only to that follower, even if it wraps ErrVersionMismatch.
var errRecheckFinal = errors.New("recheck the final version")

// A denial alone belongs to the follower. A failed audit also affects the event.
var errRefusalAudit = errors.New("audit the refusal of trigger")

// Upstream implements Dispatcher.
func (d *dispatcher) Upstream(ctx context.Context, applied Applied) ([]Outcome, error) {
	if err := applied.Validate(); err != nil {
		return nil, err
	}

	// Defense in depth: start checks the version again before each follower,
	// but that check runs only for a follower. This check does not rely on it:
	// it refuses a stale or false event before the follower lookup, also for a
	// unit that nothing follows.
	if err := d.checkFinal(ctx, applied.Unit, applied.Version); err != nil {
		return nil, err
	}

	followers, err := d.store.Followers(ctx, applied.Unit)
	if err != nil {
		return nil, fmt.Errorf("followers of %s: %w", applied.Unit, err)
	}

	out := make([]Outcome, 0, len(followers))

	var failures []error
	for i := range followers {
		o := d.follow(ctx, applied, &followers[i])
		out = append(out, o)
		if errors.Is(o.Err, errRecheckFinal) {
			// Keep earlier outcomes and report the stop for every remaining follower.
			for j := i + 1; j < len(followers); j++ {
				out = append(out, Outcome{Trigger: followers[j].ID, Job: "", Err: o.Err})
			}

			return out, errors.Join(append(failures, o.Err)...)
		}
		if errors.Is(o.Err, errRefusalAudit) {
			failures = append(failures, o.Err)
		}
	}

	return out, errors.Join(failures...)
}

// Manual implements Dispatcher.
func (d *dispatcher) Manual(ctx context.Context, actor job.Actor, req ManualRequest) (job.ID, error) {
	t, err := readManual(ctx, d.store, req.Namespace, req.Trigger)
	if err != nil {
		return "", err
	}

	if enabledErr := checkEnabled(&t, req.Trigger); enabledErr != nil {
		return "", enabledErr
	}

	// The key of the caller wins, so a retry across a minute boundary gives the
	// same job. Without one, the key holds the minute of the request.
	key := req.IdempotencyKey
	if key == "" {
		key = ManualKey(req.Trigger, actor.Principal.Subject, req.Now)
	}

	return d.start(ctx, &t, startPlan{
		version: "", actor: &actor, key: key, cause: "manual: " + req.Reason, source: "", location: req.Location,
		request: req.Request,
		// The handler writes the audit entry of a missing pool for the caller.
		auditPoolRefusal: false,
	})
}

func (d *dispatcher) follow(ctx context.Context, applied Applied, t *Trigger) Outcome {
	// Defense in depth: the store returns only the followers of
	// applied.Unit. A row with another source gets its own refusal. Else
	// the version check of start reads the other unit, sees a mismatch and
	// stops the later followers.
	if t.Kind != KindFollows || t.Source != applied.Unit {
		return Outcome{
			Trigger: t.ID, Job: "",
			Err: fmt.Errorf("%w: trigger %s is not a follower of %s", ErrInvalid, t.ID, applied.Unit),
		}
	}

	id, err := d.start(ctx, t, startPlan{
		version:  applied.Version,
		actor:    nil,
		key:      UpstreamKey(t.ID, applied.Version),
		cause:    "unit " + applied.Unit.ID + " applied",
		source:   job.SourceTrigger,
		location: noLocation(),
		request:  RequestInfo{Channel: "", SourceIP: "", UserAgent: "", RequestID: ""},
		// No person waits for the start, so the dispatcher writes the
		// audit entry of a missing pool.
		auditPoolRefusal: true,
	})

	return Outcome{Trigger: t.ID, Job: id, Err: err}
}

// checkFinal rejects intermediate versions, stale events and missing evidence.
func (d *dispatcher) checkFinal(ctx context.Context, unit graph.Unit, version string) error {
	// Fail closed: without a source of state versions, nothing proves that the
	// event names an apply.
	if d.versions == nil {
		return fmt.Errorf("%w: this server has no source of final state versions", ErrVersionMismatch)
	}

	last, ok, err := d.versions.LastFinal(ctx, unit)
	if err != nil {
		return fmt.Errorf("last final state version of %s: %w", unit, err)
	}

	// An event for a version that is not the last final version is stale or
	// false: a newer version fires, and a version inside a run is no apply.
	if !ok || last != version {
		return ErrVersionMismatch
	}

	return nil
}

// load returns the trigger id after the checks that every method shares.
func (d *dispatcher) load(ctx context.Context, ns namespace.Name, id ID) (Trigger, error) {
	t, err := d.store.Get(ctx, ns, id)
	if err != nil {
		return Trigger{}, fmt.Errorf("trigger %s: %w", quote(string(id)), err)
	}

	if enabledErr := checkEnabled(&t, id); enabledErr != nil {
		return Trigger{}, enabledErr
	}

	return t, nil
}

func checkEnabled(t *Trigger, id ID) error {
	// Defense in depth: the store checked the trigger at save, and this check
	// stays for a row that another version wrote or a restore brought back.
	if err := t.Validate(); err != nil {
		return fmt.Errorf("trigger %s: %w", id, err)
	}

	if !t.Enabled {
		return ErrDisabled
	}

	return nil
}

// startPlan is what one start needs besides the trigger. A nil actor means
// an automatic start. auditPoolRefusal is true when the
// dispatcher writes the audit entry of a start that the job service refuses
// because the namespace has no runner pool for jobs.
type startPlan struct {
	version          string
	actor            *job.Actor
	key              string
	cause            string
	source           job.SourceKind
	location         job.Location
	request          RequestInfo
	auditPoolRefusal bool
}

// noLocation returns the zero code location: the plan takes the location of
// the unit settings.
func noLocation() job.Location {
	return job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: ""}
}

// start checks the trigger and the authority for this start.
func (d *dispatcher) start(ctx context.Context, t *Trigger, p startPlan) (job.ID, error) {
	// Defense in depth: load and the store validated t. A caller of start with
	// a trigger that it built itself gets no start for a value that the rules
	// refuse.
	err := t.Validate()
	if err != nil {
		return "", fmt.Errorf("trigger %s: %w", t.ID, err)
	}

	actor, err := d.actorOf(ctx, t, p.actor)
	if err != nil {
		// A failed lookup supplies no actor or token metadata for the audit.
		var refusal job.Actor
		refusal.Principal.Subject = "system"
		return "", d.refuse(ctx, t, &refusal, &p, err)
	}

	if p.actor == nil {
		err = d.checkService(ctx, t, actor.Principal)
	} else {
		// Defense in depth: the manual caller can also be the saver, and the
		// checks of the caller cached the roles and groups. The new cache makes
		// the saver check read them again, one time for all its actions. This
		// check does not rely on the checks of the caller.
		err = d.savers.CheckStart(access.WithRequestCache(ctx), *t)
	}
	if err != nil {
		if p.actor != nil && !errors.Is(err, ErrSaverDenied) && !errors.Is(err, ErrSaverUnread) {
			return "", fmt.Errorf("trigger %s: %w", t.ID, err)
		}
		return "", d.refuse(ctx, t, &actor, &p, err)
	}

	// Lookup and grant checks can span a newer commit. Check immediately
	// before each follower start, even when the first follower already ran.
	if p.version != "" {
		err = d.checkFinal(ctx, t.Source, p.version)
		if err != nil {
			return "", fmt.Errorf("%w: %w", errRecheckFinal, err)
		}
	}

	// Defense in depth: actorOf refuses every automatic start that has no
	// run-as principal, and the job starter refuses an automatic start too.
	// This check stays independent of both. Even after the grant checks,
	// jobs and source reads do not yet enforce the binding.
	if p.actor == nil {
		return "", d.refuse(ctx, t, &actor, &p, ErrRunAs)
	}

	return d.startAuthorized(ctx, t, &p, &actor)
}

func (d *dispatcher) startAuthorized(ctx context.Context, t *Trigger, p *startPlan, actor *job.Actor) (job.ID, error) {
	id, err := d.starter.StartPlan(ctx, *actor, t.Unit, PlanRequest{
		Trigger: t.ID, Kind: t.Kind, IdempotencyKey: p.key,
		Reason: fmt.Sprintf("trigger %s (%s): %s", t.ID, t.Kind, p.cause), Source: p.source, Saver: t.LastSaver,
		Location: p.location, Request: p.request,
	})
	if err != nil {
		// Defense in depth: the run-as check above refuses an automatic
		// follows plan before this call. The job starter refuses it on its
		// own, and this entry records that refusal so that it does not rely
		// on the check above.
		if errors.Is(err, ErrRunAs) {
			return "", d.refuse(ctx, t, actor, p, err)
		}
		if p.auditPoolRefusal && errors.Is(err, runner.ErrPoolRequired) && !errors.Is(err, identity.ErrDenied) {
			return "", d.refuse(ctx, t, actor, p, err)
		}
		return "", fmt.Errorf("start the plan of trigger %s: %w", t.ID, err)
	}

	return id, nil
}

// actorOf keeps manual fires separate from automatic starts. A manual fire
// carries its caller. An automatic start acts only as the stored run-as
// service principal of its trigger. A trigger without one gets ErrRunAs, and
// no start falls back to a principal that the server makes.
func (d *dispatcher) actorOf(ctx context.Context, t *Trigger, given *job.Actor) (job.Actor, error) {
	if given != nil {
		return *given, nil
	}

	// A schedule trigger can hold a run-as ID too, but the selection permits
	// no start. So a schedule start always gets ErrRunAs here.
	if t.Kind == KindFollows && t.Enabled && d.follows != nil && t.RunAsID != "" {
		// Defense in depth: Followers can return a stale selection. Check the
		// complete row again before we look up the service.
		current, err := d.load(ctx, t.Unit.Namespace, t.ID)
		if err != nil {
			return job.Actor{}, reloadRefusal(err)
		}
		if current != *t {
			return job.Actor{}, ErrRunAs
		}

		p, err := serviceActor(ctx, d.follows, t.Unit.Namespace, t.RunAsID)
		if err != nil {
			return job.Actor{}, dispatchServiceError(err)
		}
		var actor job.Actor
		actor.Principal = p
		return actor, nil
	}

	return job.Actor{}, ErrRunAs
}

// A missing, disabled or invalid trigger gives a conclusive refusal.
// Validate can also report a self-follow or an invalid run-as ID.
func reloadRefusal(err error) error {
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrDisabled) || errors.Is(err, ErrInvalid) ||
		errors.Is(err, ErrCycle) || errors.Is(err, ErrRunAs) {
		return ErrRunAs
	}
	return dispatchReadError{}
}

// checkService checks the grants of the run-as principal on the target and on
// the source of t. The authorizer looks the service up by its subject, so
// checkService reads the record by its stable ID again after the grants. A
// service that was disabled or removed during the checks gets no start, also
// when another principal took its subject.
func (d *dispatcher) checkService(ctx context.Context, t *Trigger, service identity.Principal) error {
	auth, ok := d.follows.(identity.Authorizer)
	if !ok {
		return ErrRunAs
	}

	ctx = access.WithoutRequestCache(ctx)
	if err := d.checkGrant(ctx, auth, service, StartAction, t.Unit); err != nil {
		return err
	}
	if err := d.checkGrant(ctx, auth, service, identity.ActionUnitRead, t.Source); err != nil {
		return err
	}

	// Defense in depth: do not rely on the record that actorOf read before
	// the grants. The same ID must still name the subject we checked.
	// serviceActor refuses a record whose subject does not come from its ID. The
	// comparison does not rely on that rule or on actorOf.
	current, err := serviceActor(ctx, d.follows, t.Unit.Namespace, t.RunAsID)
	if err != nil {
		return dispatchServiceError(err)
	}
	if current.Subject != service.Subject {
		return ErrRunAs
	}
	return nil
}

// dispatchServiceError keeps the store error out of the result. serviceActor
// already maps a missing or invalid principal to ErrRunAs.
func dispatchServiceError(err error) error {
	if errors.Is(err, ErrRunAs) {
		return ErrRunAs
	}
	return dispatchReadError{}
}

// dispatchReadError reports that the reload of the trigger, or a service, unit or
// grant check, could not run. It keeps the refusal and the audit reason of
// Upstream. It holds no store error and no ID.
type dispatchReadError struct{}

func (dispatchReadError) Error() string { return ErrRunAs.Error() }

func (dispatchReadError) Unwrap() error { return ErrRunAs }

func (dispatchReadError) Is(target error) bool { return target == job.ErrCheckUnavailable }

func (d *dispatcher) checkGrant(ctx context.Context, auth identity.Authorizer, service identity.Principal,
	action identity.Action, unit graph.Unit,
) error {
	obj, err := d.units.Object(ctx, unit)
	if err != nil {
		return grantReadError(err)
	}

	// Defense in depth: do not rely on the inventory adapter to reject
	// another unit with the same name or a reference without a stable ID.
	if !obj.IsUnit() || obj.Namespace() != unit.Namespace || obj.Tool() != unit.Tool || obj.UnitID() != unit.ID {
		return ErrRunAs
	}
	if err := auth.Authorize(ctx, service, action, obj); err != nil {
		return grantReadError(err)
	}
	return nil
}

// grantReadError hides both the unit and the cause of the refusal.
func grantReadError(err error) error {
	if errors.Is(err, ErrUnitGone) || errors.Is(err, identity.ErrDenied) {
		return ErrRunAs
	}
	return dispatchReadError{}
}

// refuse writes the audit entry of a refused start and returns the error of
// the refusal. A failure to write the entry does not let the start through: the
// returned error holds both causes.
func (d *dispatcher) refuse(ctx context.Context, t *Trigger, actor *job.Actor, plan *startPlan, cause error) error {
	var reason string
	switch {
	case errors.Is(cause, ErrRunAs):
		reason = "trigger.run-as-denied"
	case errors.Is(cause, ErrSaverClassified):
		reason = "a classification made the last saver of the trigger a service principal"
	case errors.Is(cause, ErrSaverDenied):
		reason = "the last saver of the trigger no longer holds the actions of a start"
	case errors.Is(cause, ErrSaverUnread):
		reason = "the classification of the last saver of the trigger cannot be read"
	case errors.Is(cause, runner.ErrPoolRequired):
		reason = "runner.pool-required"
	default:
		// A cause with no known reason gets no entry with a reason that is
		// not true.
		return cause
	}

	err := d.recordDenial(ctx, t, actor, plan, reason)
	if err != nil {
		return errors.Join(cause, fmt.Errorf("%w %s: %w", errRefusalAudit, t.ID, err))
	}

	return cause
}

// recordDenial appends the entry of a refused start. It
// names the trigger. A failed actor lookup includes no principal from the row.
func (d *dispatcher) recordDenial(
	ctx context.Context,
	t *Trigger,
	actor *job.Actor,
	plan *startPlan,
	reason string,
) error {
	req := &plan.request
	fence, err := d.fences.Fence(ctx, t.Unit.Namespace)
	if err != nil {
		return fmt.Errorf("fence of %s: %w", t.Unit.Namespace, err)
	}

	object := t.Unit.String()
	changes := []audit.Change{{Key: changeTrigger, Old: nil, New: string(t.ID), Layer: "", TakesEffect: ""}}
	if reason != "trigger.run-as-denied" {
		changes = append(
			changes,
			audit.Change{Key: "trigger-saver", Old: nil, New: t.LastSaver, Layer: "", TakesEffect: ""},
		)
		if obj, lookup := d.units.Object(ctx, t.Unit); lookup == nil {
			object = obj.String()
		}
	}

	_, err = d.audit.Append(ctx, fence, audit.Entry{
		At:            d.now().UTC(),
		Namespace:     t.Unit.Namespace,
		Subject:       actor.Principal.Subject,
		IDPSubject:    "",
		TokenID:       actor.Principal.TokenID,
		Action:        string(StartAction),
		Object:        object,
		Version:       plan.version,
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       changes,
		SourceIP:      req.SourceIP,
		UserAgent:     req.UserAgent,
		Channel:       channelOf(req),
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeDenied,
		RequestID:     req.RequestID,
		ObjectID:      t.Unit.ID,
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: string(actor.Principal.Kind),
		JobID:         "",
		Reason:        reason,
		Origin:        nil,
	})
	if err != nil {
		return fmt.Errorf("append: %w", err)
	}

	return nil
}

// channelOf returns the audit channel of req, and the API channel when the
// request names none.
func channelOf(req *RequestInfo) audit.Channel {
	if req.Channel == "" {
		return audit.ChannelAPI
	}

	return req.Channel
}
