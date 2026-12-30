package outputsharesvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/jobclaim"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobtoken"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// ErrJobReadLimited reports a repeated denial within the window of a job token.
var ErrJobReadLimited = errors.New("too many denied output reads for this job token")

// ErrJobReadAudit reports a job read whose audit entry could not be written.
var ErrJobReadAudit = errors.New("could not record the output read of the job")

// triggerDenialError is the class of a refused read by a trigger job. The audit
// entry and the cause of the denial name it. No class names a subject.
type triggerDenialError string

// The classes of a refused read by a trigger job.
const (
	errTriggerStart     triggerDenialError = "the job has no valid trigger start"
	errTriggerGone      triggerDenialError = "the trigger of the job is gone"
	errTriggerSaverGone triggerDenialError = "the last saver of the trigger is gone"
	errTriggerRunAs     triggerDenialError = "the run-as principal of the trigger does not allow the read"
	errTriggerGrant     triggerDenialError = "a grant for the read is missing"
	errTriggerStore     triggerDenialError = "the trigger check could not complete"
)

func (d triggerDenialError) Error() string { return identity.ErrDenied.Error() + ": " + string(d) }

// Unwrap returns identity.ErrDenied: each class denies.
func (triggerDenialError) Unwrap() error { return identity.ErrDenied }

// followsCause returns the class of a refused read by an automatic job. A nil
// error gives errTriggerStart: current rows alone do not prove the start.
func followsCause(err error) triggerDenialError {
	if err == nil {
		return errTriggerStart
	}
	if class, ok := errors.AsType[triggerDenialError](err); ok {
		return class
	}
	return triggerCause(err)
}

// triggerCause returns the class of a refusal of trigger.OutputReadCheck.
// An unknown cause is a store error: it still denies.
func triggerCause(err error) triggerDenialError {
	switch {
	case errors.Is(err, trigger.ErrNotFound):
		return errTriggerGone
	case errors.Is(err, trigger.ErrSaverGone):
		return errTriggerSaverGone
	case errors.Is(err, trigger.ErrRunAs):
		return errTriggerRunAs
	case errors.Is(err, trigger.ErrReadGrant):
		return errTriggerGrant
	default:
		return errTriggerStore
	}
}

// JobReads shares one denial budget across the routes that serve jobs.
type JobReads struct {
	records     principal.RecordStore
	triggers    *trigger.OutputReadCheck
	jobs        job.Store
	units       inventory.Reader
	collections *collection.Service
	rules       outputshare.Store
	limiter     *denylimit.Limiter
}

// NewJobReads returns the ports of the job checks. A partial set cannot decide
// a read. The answer refuses every trigger job until WithTriggers gives it
// the grant check. now is the clock of the denial budget; nil means time.Now.
func NewJobReads(
	jobs job.Store,
	units inventory.Reader,
	collections *collection.Service,
	rules outputshare.Store,
	now func() time.Time,
) (*JobReads, error) {
	if jobs == nil || units == nil || collections == nil || rules == nil {
		return nil, fmt.Errorf("%w: jobs, units, collections and sharing rules", ErrMissingDependency)
	}
	return &JobReads{
		triggers: nil, records: nil,
		jobs:        jobs,
		units:       units,
		collections: collections,
		rules:       rules,
		limiter: denylimit.New(
			denylimit.Config{Window: 0, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: now},
		),
	}, nil
}

// WithTriggers returns a copy that checks manual savers and follows services.
// A nil check refuses every trigger job. The copy shares
// the denial budget of s.
func (s *JobReads) WithTriggers(triggers *trigger.OutputReadCheck, records principal.RecordStore) *JobReads {
	out := *s
	out.triggers = triggers
	out.records = records
	return &out
}

// ChecksTriggers reports whether the reads check current grants for a
// trigger job. When it is false, every read by a trigger job is refused.
func (s *JobReads) ChecksTriggers() bool {
	return s != nil && s.triggers != nil
}

// CheckFollowsAuthority checks the current authority of a live job. Success
// alone cannot authorize a read. A restored job can match the current rows.
func (s *JobReads) CheckFollowsAuthority(ctx context.Context, j *job.Job, req *outputshare.ReadRequest) error {
	if j.Source != job.SourceTrigger || j.Trigger == nil || j.Trigger.Validate() != nil ||
		s.triggers == nil || req.Caller.Kind != identity.KindService || !followsPlan(j) {
		return errTriggerStart
	}
	in := triggerRead(j, req)
	if err := s.triggers.CheckFollowsGrants(ctx, in, s.records, j.StartedByID, j.StartedBy); err != nil {
		return err
	}
	return s.checkFollowsRule(ctx, j.Spec.Unit, in.Source)
}

// placement reads membership by stable ID on each call. The name in a saved job
// can be stale after a rename. A producer name must still match its route.
func (s *JobReads) placement(ctx context.Context, u identity.Object) (outputshare.Placement, error) {
	p := outputshare.Placement{Unit: u, Collection: identity.Object{}}
	e, err := s.units.GetUnit(ctx, u.UnitID())
	if err != nil || !matchesUnit(&e, u) {
		return p, outputshare.ErrUnknownProducer
	}
	current, err := identity.UnitObject(e.Tool, e.Namespace, e.Name)
	if err != nil {
		return p, fmt.Errorf("read the unit of the job: %w", err)
	}
	p.Unit = current.WithUnitID(e.UnitID)
	if e.Collection == "" {
		return p, nil
	}
	name, err := collection.ParseName(e.Collection)
	if err != nil {
		return p, fmt.Errorf("read collection name: %w", err)
	}
	ref := collection.Ref{Namespace: e.Namespace, Name: name}
	member, err := s.collections.Get(ctx, ref)
	if err != nil || member.Ref != ref || member.ID == "" {
		return p, outputshare.ErrUnknownObject
	}
	p.Collection = identity.CollectionObject(e.Namespace, e.Collection).WithCollectionID(member.ID)
	return p, nil
}

func matchesUnit(e *inventory.Entry, u identity.Object) bool {
	return u.IsUnit() && u.UnitID() != "" && e.UnitID == u.UnitID() && e.Tool == u.Tool() &&
		e.Namespace == u.Namespace()
}

type jobProbe struct {
	followErr   error
	consumer    outputshare.Placement
	producer    outputshare.Placement
	rules       []outputshare.Rule
	grants      probe
	callerOK    bool
	producerErr error
	ruleErr     error
}

// JobScope lets a route refuse a job of another namespace than the request
// path before it resolves the producer. It returns ErrUnknownProducer for a
// job that is not live, crosses namespaces or lacks automatic start proof. It writes the
// denied entry of the refusal through the denial budget of the job. The
// checker repeats this check before it reads any rule.
func (r *Reader) JobScope(ctx context.Context, p identity.Principal, pathNamespace, unitID string) error {
	c, ok := r.checker.(*Checker)
	if !ok || c.jobs == nil {
		return outputshare.ErrUnknownProducer
	}
	j, err := c.liveJob(ctx, p)
	if err != nil || j.Spec.Unit.Namespace().String() != pathNamespace {
		c.writeJobRefusal(ctx, p, pathNamespace, unitID, jobRefusal{check: outputshare.CheckCaller, cause: ""})
		return outputshare.ErrUnknownProducer
	}
	// Automatic starts have no verifiable provenance yet. Refuse before
	// the inventory route resolves a caller-supplied producer ID.
	if j.Source == job.SourceTrigger {
		c.writeJobRefusal(ctx, p, pathNamespace, unitID, jobRefusal{
			check: outputshare.CheckGrant, cause: errTriggerStart,
		})
		return outputshare.ErrUnknownProducer
	}
	return nil
}

// Authentication has read the enabled starter of the token. Check its binding
// to the live job again before using that starter's current grants.
func (c *Checker) jobUnit(ctx context.Context, p identity.Principal) (identity.Object, error) {
	j, err := c.liveJob(ctx, p)
	if err != nil {
		return identity.Object{}, err
	}
	return j.Spec.Unit, nil
}

func (c *Checker) liveJob(ctx context.Context, p identity.Principal) (*job.Job, error) {
	id := p.JobTokenID()
	if id == "" || p.Subject == "" || !c.now().Before(p.TokenExpiresAt) {
		return nil, identity.ErrDenied
	}
	j, err := c.jobs.jobs.Get(ctx, job.ID(id))
	if err != nil || string(j.ID) != id || !jobtoken.JobStateLive(j.State) || j.StartedBy != p.Subject ||
		!j.Spec.Unit.IsUnit() ||
		j.Spec.Unit.UnitID() == "" {
		return nil, identity.ErrDenied
	}
	return &j, nil
}

func (s *JobReads) checkFollowsRule(ctx context.Context, unit, source identity.Object) error {
	var p jobProbe
	consumer, err := s.placement(ctx, unit)
	if err != nil {
		return errTriggerStart
	}
	p.consumer = consumer
	p.producer, err = s.placement(ctx, source)
	if err != nil || p.producer.Unit.String() != source.String() {
		return errTriggerStart
	}
	rules, ruleErr := s.rules.Find(ctx, p.producer, p.consumer)
	p.ruleErr = ruleErr
	if p.ruleErr != nil && !errors.Is(p.ruleErr, outputshare.ErrNoRule) {
		return errTriggerStore
	}
	// A rule of a unit counts only when it names the tool of the source.
	p.rules = slices.DeleteFunc(matching(rules, p.producer, p.consumer), func(r outputshare.Rule) bool {
		return r.Producer.IsUnit() && r.Producer.Tool() != source.Tool()
	})
	if !p.allowedByRule() {
		return errTriggerStart
	}
	return nil
}

func followsPlan(j *job.Job) bool {
	if j.Agent != "" || j.AgentMode != "" || j.Spec.Operation != job.OperationPlan {
		return false
	}
	if j.Current < 0 || j.Current >= len(j.Phases) {
		return false
	}
	phase := &j.Phases[j.Current]
	return phase.Kind == job.PhasePlan && phase.Operation != ""
}

func triggerRead(j *job.Job, req *outputshare.ReadRequest) trigger.OutputRead {
	u := j.Spec.Unit
	return trigger.OutputRead{
		Namespace: u.Namespace(), Trigger: trigger.ID(j.Trigger.ID),
		Unit:   graph.Unit{Namespace: u.Namespace(), Tool: u.Tool(), ID: u.UnitID()},
		Source: req.Producer.Unit, Secret: req.Secrets, Caller: nil,
	}
}

func (c *Checker) probeJob(ctx context.Context, req *outputshare.ReadRequest, j *job.Job) jobProbe {
	if j.Source == job.SourceTrigger {
		var p jobProbe
		p.consumer.Unit = j.Spec.Unit
		// Defense in depth: the claim can change after authentication.
		// Check it again before reading the service or its grants.
		if err := jobclaim.Recheck(ctx, req.Caller, j); err != nil {
			p.followErr = errTriggerStart
			if class := c.claimCause(ctx, req.Caller, err); class != "" {
				p.followErr = class
			}
			return p
		}
		err := c.jobs.CheckFollowsAuthority(ctx, j, req)
		// A live claim and current grants do not prove which delivery
		// started the job. Refuse before reading state.
		p.followErr = followsCause(err)
		return p
	}
	unit := j.Spec.Unit
	consumer, unitErr := c.jobs.placement(ctx, unit)
	producer, producerErr := c.jobs.placement(ctx, req.Producer.Unit)
	if producer.Unit.String() != req.Producer.Unit.String() {
		producerErr = outputshare.ErrUnknownProducer
	}
	var rules []outputshare.Rule
	var ruleErr error
	if unit.UnitID() != req.Producer.Unit.UnitID() {
		rules, ruleErr = c.jobs.rules.Find(ctx, producer, consumer)
	}
	caller := req.Caller
	caller.Admin = false
	caller.TemporaryAdministrator = false
	caller.TemporaryExpiresAt = time.Time{}
	return jobProbe{
		followErr: nil, consumer: consumer,
		producer:    producer,
		rules:       matching(rules, producer, consumer),
		grants:      c.jobGrants(ctx, j, caller, req),
		callerOK:    unitErr == nil,
		producerErr: producerErr,
		ruleErr:     ruleErr,
	}
}

func triggerJob(j *job.Job) bool {
	return j.Trigger != nil || j.Source == job.SourceTrigger || identity.IsNamespaceServiceSubject(j.StartedBy)
}

// jobGrants uses the live job for both the token binding and the trigger
// reference. The saver at start is an audit label only.
func (c *Checker) jobGrants(
	ctx context.Context, j *job.Job, caller identity.Principal, req *outputshare.ReadRequest,
) probe {
	if !triggerJob(j) {
		return c.probe(ctx, caller, req.Producer.Unit)
	}
	var g probe
	g.state, g.stateErr = c.states.Latest(ctx, req.Producer.Unit)
	g.outputsErr = errTriggerStart
	// Defense in depth: the job store also validates the reference. A
	// missing or damaged reference must never select the starter's grants.
	if j.Trigger == nil || j.Trigger.Validate() != nil || c.jobs.triggers == nil {
		return g
	}
	if j.Source != job.SourceAPI || identity.IsNamespaceServiceSubject(j.StartedBy) {
		return g
	}
	in := triggerRead(j, req)
	in.Caller = &caller
	// checkJob gives a context that reads the memberships and roles of both the
	// saver and the caller again for each check.
	if err := c.jobs.triggers.Allow(ctx, in); err != nil {
		g.outputsErr = triggerCause(err)
		return g
	}
	g.outputsErr = nil
	return g
}

type readPhase uint8

const (
	finalRead readPhase = iota
	beforeLoad
)

func (c *Checker) checkJob(
	ctx context.Context,
	req *outputshare.ReadRequest,
	latest *string,
	phase readPhase,
) (outputshare.Decision, error) {
	j, err := c.liveJob(ctx, req.Caller)
	var unit identity.Object
	if err == nil {
		unit = j.Spec.Unit
	}
	if err != nil || unit.Namespace() != req.Producer.Unit.Namespace() {
		// Defense in depth: the routes refuse a job of another namespace
		// before they resolve the unit; this check stays so that a caller
		// that skips the route check reads no rule of another namespace.
		c.writeJobRefusal(
			ctx, req.Caller, req.Producer.Unit.Namespace().String(), req.Producer.Unit.UnitID(),
			jobRefusal{check: outputshare.CheckCaller, cause: ""},
		)
		return outputshare.Decision{}, &outputshare.DeniedError{
			Err:      identity.ErrDenied,
			Check:    outputshare.CheckCaller,
			Producer: req.Producer.Unit,
			Consumer: unit,
			Hidden:   true,
		}
	}
	// The route and the check before the load can have read the callers earlier.
	// Each check reads the starter, its groups and the saver of a trigger again.
	current := access.WithCurrentCallers(ctx, access.Maker{ID: j.StartedByID, Subject: j.StartedBy})
	p := c.probeJob(current, req, j)
	if latest != nil {
		*latest = p.grants.state.ID
		if req.Latest == "" {
			req.Latest = p.grants.state.ID
		}
	}
	return c.settleJob(ctx, req, &p, jobPhase{phase: phase, pinned: latest != nil, trigger: triggerJob(j)})
}

// jobPhase says which check of a read settleJob decides.
type jobPhase struct {
	phase readPhase
	// pinned is true for the Reader, which gives the ID of the state that it
	// loaded.
	pinned  bool
	trigger bool
}

// settleJob decides the read from what the checker learned, and writes the audit
// entry.
func (c *Checker) settleJob(
	ctx context.Context, req *outputshare.ReadRequest, p *jobProbe, at jobPhase,
) (outputshare.Decision, error) {
	dec := p.decision(req.Loaded)
	check, cause := p.failure(req, &dec)
	if check == outputshare.CheckLatest && at.pinned && p.grants.moved(req.Latest) {
		// Every other check passed, and a new state came in during the load. The
		// caller answers no value, so no entry says that the job read a state.
		return outputshare.Decision{}, outputshare.ErrStateMoved
	}
	// A pinned read checks the live rule again after loading the checkpoint.
	// Record a refusal immediately and a success only at the final check.
	if check != "" || at.phase == finalRead {
		auditErr := c.recordJob(ctx, req, jobOutcome{probe: p, decision: &dec, check: check, cause: cause})
		if auditErr != nil {
			return outputshare.Decision{}, auditErr
		}
	}
	if check != "" {
		return outputshare.Decision{}, &outputshare.DeniedError{
			Err:      cause,
			Check:    check,
			Producer: req.Producer.Unit,
			Consumer: p.consumer.Unit,
			Hidden:   check == outputshare.CheckGrant && at.trigger,
		}
	}
	return dec, nil
}

// decision returns what the job may get of the outputs in loaded. No rule limits
// a read of the own unit.
func (p *jobProbe) decision(loaded []outputshare.OutputName) outputshare.Decision {
	if p.ownUnit() {
		return outputshare.Unfiltered(outputshare.ReadByJob, false)
	}
	return outputshare.SharedBy(outputshare.ReadByJob, p.rules, loaded)
}

func (p *jobProbe) ownUnit() bool {
	return p.consumer.Unit.UnitID() != "" && p.consumer.Unit.UnitID() == p.producer.Unit.UnitID()
}

// moved reports whether the latest state is another one than loaded.
func (p *probe) moved(loaded string) bool {
	return p.stateErr == nil && p.state.ID != "" && loaded != "" && p.state.ID != loaded
}

func (p *jobProbe) failure(req *outputshare.ReadRequest, dec *outputshare.Decision) (string, error) {
	g := &p.grants
	switch {
	case p.followErr != nil:
		return outputshare.CheckGrant, p.followErr
	case !p.callerOK:
		return outputshare.CheckCaller, identity.ErrDenied
	case p.producerErr != nil || errors.Is(g.stateErr, outputshare.ErrUnknownProducer):
		return outputshare.CheckProducer, outputshare.ErrUnknownProducer
	case !p.allowedByRule():
		return outputshare.CheckRule, outputshare.ErrNoRule
	case g.outputsErr != nil:
		return outputshare.CheckGrant, g.outputsErr
	case req.Secrets || p.namedSecret(req, dec):
		return outputshare.CheckSecrets, identity.ErrDenied
	default:
		return failedJobState(req, g)
	}
}

// failedJobState runs the checks of the state for a job. A job never reads a
// state that the client encrypted.
func failedJobState(req *outputshare.ReadRequest, g *probe) (string, error) {
	switch {
	case g.stateErr == nil && g.state.ID == "":
		return outputshare.CheckProducer, outputshare.ErrUnknownProducer
	case g.state.ClientEncrypted:
		return outputshare.CheckClientEncrypted, errClientEncrypted
	default:
		return failedState(req, g)
	}
}

// namedSecret reports whether the route answers one output, and this output is a
// secret that a rule shares. A secret that no rule shares does not count: the
// route answers it as an output that does not exist.
func (p *jobProbe) namedSecret(req *outputshare.ReadRequest, dec *outputshare.Decision) bool {
	return req.Single && !p.ownUnit() && slices.ContainsFunc(req.Loaded, func(o outputshare.OutputName) bool {
		return o.Secret && dec.Shares(o.Name)
	})
}

// matching returns the rules that match, ordered by ID.
func matching(rules []outputshare.Rule, producer, consumer outputshare.Placement) []outputshare.Rule {
	var out []outputshare.Rule
	for i := range rules {
		if matches(&rules[i], producer, consumer) {
			out = append(out, rules[i])
		}
	}
	slices.SortFunc(out, func(a, b outputshare.Rule) int { return strings.Compare(string(a.ID), string(b.ID)) })
	return out
}

func ruleIDs(rules []outputshare.Rule) []outputshare.ID {
	ids := make([]outputshare.ID, 0, len(rules))
	for i := range rules {
		ids = append(ids, rules[i].ID)
	}
	return ids
}

// joinIDs returns ids with one ID on each line.
func joinIDs(ids []outputshare.ID) string {
	lines := make([]string, 0, len(ids))
	for _, id := range ids {
		lines = append(lines, string(id))
	}
	return strings.Join(lines, "\n")
}

// matches checks both ends of a rule again. A damaged row cannot widen a read.
func matches(r *outputshare.Rule, producer, consumer outputshare.Placement) bool {
	if r.Validate() != nil || r.Producer.Namespace() != producer.Unit.Namespace() ||
		r.Consumer.Namespace != consumer.Unit.Namespace() {
		return false
	}
	if r.Producer.IsUnit() && r.Producer.UnitID() != producer.Unit.UnitID() {
		return false
	}
	if r.Producer.IsCollection() && r.Producer.CollectionID() != producer.Collection.CollectionID() {
		return false
	}
	switch r.Consumer.Kind {
	case outputshare.ConsumerUnit:
		return r.Consumer.ID == consumer.Unit.UnitID()
	case outputshare.ConsumerCollection:
		return r.Consumer.ID == consumer.Collection.CollectionID()
	case outputshare.ConsumerNamespace:
		return true
	default:
		return false
	}
}

// jobOutcome is what the checks of a read by a job gave.
type jobOutcome struct {
	probe    *jobProbe
	decision *outputshare.Decision
	cause    error
	check    string
}

// recordJob must succeed before a job can receive outputs. An unavailable
// producer namespace has no audit log and can never serve an allowed read.
func (c *Checker) recordJob(ctx context.Context, req *outputshare.ReadRequest, o jobOutcome) error {
	p, check := o.probe, o.check
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), denialWriteTimeout)
	defer cancel()
	entry := c.readEntry(req.Caller, req.Producer.Unit)
	withRequestFacts(ctx, &entry)
	if check != "" {
		entry.Reason = denialReasonPrefix + check + " for " + p.consumer.Unit.UnitID()
		if class, ok := errors.AsType[triggerDenialError](o.cause); ok {
			entry.Reason += ": " + string(class)
		}
		return c.writeLimited(ctx, c.jobs.limiter, jobKey(req.Caller, p.consumer.Unit.Namespace()), entry)
	}
	entry.Outcome = audit.OutcomeSuccess
	entry.Version = req.Latest
	entry.Reason = "output read by " + p.consumer.Unit.UnitID()
	if len(p.rules) > 0 {
		entry.Changes = append(outputChanges(o.decision.Shared()), audit.Change{
			Key: "rules", Old: nil, New: joinIDs(ruleIDs(p.rules)), Layer: "", TakesEffect: "",
		})
	}
	if err := c.appendEntry(ctx, entry); err != nil {
		return ErrJobReadAudit
	}
	return nil
}

func (p *jobProbe) allowedByRule() bool {
	if p.consumer.Unit.Namespace() != p.producer.Unit.Namespace() {
		return false
	}
	if p.consumer.Unit.UnitID() == p.producer.Unit.UnitID() {
		return true
	}
	return p.ruleErr == nil && len(p.rules) > 0
}

// SharedJobRead reports whether a job asks for another unit in its own namespace.
// A route can check the namespace before it knows the stable ID. A unit
// with no stable ID never counts as the unit of the job. Principal-only
// installations retain whole-state authorization for jobs.
func (c *Checker) SharedJobRead(ctx context.Context, p identity.Principal, u identity.Object) (bool, error) {
	if c.jobs == nil {
		return false, nil
	}
	j, err := c.liveJob(ctx, p)
	if err != nil || j.Spec.Unit.Namespace() != u.Namespace() {
		return c.refuseScope(ctx, p, u, "")
	}
	if j.Source == job.SourceTrigger {
		// Defense in depth: the claim checked at authentication can change
		// before the TFE route checks the grants of the starter. The check of
		// the trigger start refuses this job later too.
		if err := jobclaim.Recheck(ctx, p, j); err != nil {
			return c.refuseScope(ctx, p, u, c.claimCause(ctx, p, err))
		}
	}
	return j.Spec.Unit.UnitID() != u.UnitID(), nil
}

// refuseScope records the refusal of the scope check and hides the producer.
func (c *Checker) refuseScope(
	ctx context.Context, p identity.Principal, u identity.Object, cause triggerDenialError,
) (bool, error) {
	c.writeJobRefusal(ctx, p, u.Namespace().String(), u.UnitID(),
		jobRefusal{check: outputshare.CheckCaller, cause: cause})
	return false, outputshare.ErrUnknownProducer
}

// claimCause returns the class of a store failure, and no class for a lost
// claim. It also logs the failure. A request that ended is not logged: the
// caller can cause it.
func (c *Checker) claimCause(ctx context.Context, p identity.Principal, err error) triggerDenialError {
	if !errors.Is(err, jobclaim.ErrUnavailable) {
		return ""
	}
	if ctx.Err() == nil {
		c.logger.WarnContext(ctx, "check of the claim of a job could not complete", slog.String("job", p.JobTokenID()))
	}
	return errTriggerStore
}
