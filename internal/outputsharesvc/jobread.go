package outputsharesvc

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobtoken"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

// ErrJobReadLimited reports a repeated denial within the window of a job token.
var ErrJobReadLimited = errors.New("too many denied output reads for this job token")

// ErrJobReadAudit reports a job read whose audit entry could not be written.
var ErrJobReadAudit = errors.New("could not record the output read of the job")

// JobReads shares one denial budget across the routes that serve jobs.
type JobReads struct {
	jobs        job.Store
	units       inventory.Reader
	collections *collection.Service
	rules       outputshare.Store
	limiter     *denylimit.Limiter
}

// NewJobReads returns the ports of the job checks. A partial set cannot decide
// a read. now is the clock of the denial budget; nil means time.Now.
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
		jobs:        jobs,
		units:       units,
		collections: collections,
		rules:       rules,
		limiter: denylimit.New(
			denylimit.Config{Window: 0, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: now},
		),
	}, nil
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
	consumer    outputshare.Placement
	producer    outputshare.Placement
	rule        outputshare.Rule
	grants      probe
	callerOK    bool
	producerErr error
	ruleErr     error
}

// JobScope lets a route refuse a job of another namespace than the request
// path before it resolves the producer. It returns ErrUnknownProducer for a
// job that is not live or that belongs to another namespace, and writes the
// denied entry of the refusal through the denial budget of the job. The
// checker repeats this check before it reads any rule.
func (r *Reader) JobScope(ctx context.Context, p identity.Principal, pathNamespace, unitID string) error {
	c, ok := r.checker.(*Checker)
	if !ok || c.jobs == nil {
		return outputshare.ErrUnknownProducer
	}
	u, err := c.jobUnit(ctx, p)
	if err != nil || u.Namespace().String() != pathNamespace {
		c.recordJobRefusal(ctx, p, pathNamespace, unitID, outputshare.CheckCaller)
		return outputshare.ErrUnknownProducer
	}
	return nil
}

// Authentication has read the enabled starter of the token. Check its binding
// to the live job again before using that starter's current grants.
func (c *Checker) jobUnit(ctx context.Context, p identity.Principal) (identity.Object, error) {
	id := p.JobTokenID()
	if id == "" || p.Subject == "" || !c.now().Before(p.TokenExpiresAt) {
		return identity.Object{}, identity.ErrDenied
	}
	j, err := c.jobs.jobs.Get(ctx, job.ID(id))
	if err != nil || string(j.ID) != id || !jobtoken.JobStateLive(j.State) || j.StartedBy != p.Subject ||
		!j.Spec.Unit.IsUnit() ||
		j.Spec.Unit.UnitID() == "" {
		return identity.Object{}, identity.ErrDenied
	}
	return j.Spec.Unit, nil
}

func (c *Checker) probeJob(ctx context.Context, req *outputshare.ReadRequest, unit identity.Object) jobProbe {
	consumer, unitErr := c.jobs.placement(ctx, unit)
	producer, producerErr := c.jobs.placement(ctx, req.Producer.Unit)
	if producer.Unit.String() != req.Producer.Unit.String() {
		producerErr = outputshare.ErrUnknownProducer
	}
	var rule outputshare.Rule
	var ruleErr error
	if unit.UnitID() != req.Producer.Unit.UnitID() {
		rule, ruleErr = c.jobs.rules.Find(ctx, producer, consumer)
	}
	caller := req.Caller
	caller.Admin = false
	caller.TemporaryAdministrator = false
	caller.TemporaryExpiresAt = time.Time{}
	return jobProbe{
		consumer: consumer, producer: producer, rule: rule, grants: c.probe(ctx, caller, req.Producer.Unit),
		callerOK: unitErr == nil, producerErr: producerErr, ruleErr: ruleErr,
	}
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
	unit, err := c.jobUnit(ctx, req.Caller)
	if err != nil || unit.Namespace() != req.Producer.Unit.Namespace() {
		// Defense in depth: the routes refuse a job of another namespace
		// before they resolve the unit; this check stays so that a caller
		// that skips the route check reads no rule of another namespace.
		c.recordJobRefusal(
			ctx, req.Caller, req.Producer.Unit.Namespace().String(), req.Producer.Unit.UnitID(),
			outputshare.CheckCaller,
		)
		return outputshare.Decision{}, &outputshare.DeniedError{
			Err:      identity.ErrDenied,
			Check:    outputshare.CheckCaller,
			Producer: req.Producer.Unit,
			Consumer: unit,
			Hidden:   true,
		}
	}
	p := c.probeJob(ctx, req, unit)
	if latest != nil {
		*latest = p.grants.state.ID
		req.Latest = p.grants.state.ID
	}
	check, cause := p.failure(req)
	// A pinned read checks the live rule again after loading the checkpoint.
	// Record a refusal immediately and a success only at the final check.
	if check != "" || phase == finalRead {
		if auditErr := c.recordJob(ctx, req, &p, check); auditErr != nil {
			return outputshare.Decision{}, auditErr
		}
	}
	if check != "" {
		return outputshare.Decision{}, &outputshare.DeniedError{
			Err:      cause,
			Check:    check,
			Producer: req.Producer.Unit,
			Consumer: p.consumer.Unit,
			Hidden:   false,
		}
	}
	return outputshare.Decision{Kind: outputshare.ReadByJob, Rule: p.rule.ID, Secrets: false}, nil
}

func (p *jobProbe) failure(req *outputshare.ReadRequest) (string, error) {
	g := &p.grants
	switch {
	case !p.callerOK:
		return outputshare.CheckCaller, identity.ErrDenied
	case p.producerErr != nil || errors.Is(g.stateErr, outputshare.ErrUnknownProducer):
		return outputshare.CheckProducer, outputshare.ErrUnknownProducer
	case !p.allowedByRule():
		return outputshare.CheckRule, outputshare.ErrNoRule
	case g.outputsErr != nil:
		return outputshare.CheckGrant, g.outputsErr
	case req.Secrets:
		return outputshare.CheckSecrets, identity.ErrDenied
	case g.stateErr == nil && g.state.ID == "":
		return outputshare.CheckProducer, outputshare.ErrUnknownProducer
	case g.state.ClientEncrypted:
		return outputshare.CheckClientEncrypted, errClientEncrypted
	default:
		return failedState(req, g)
	}
}

// matches checks both ends of a rule again. A damaged row cannot widen a read.
func (p *jobProbe) matches() bool {
	r := &p.rule
	if r.Validate() != nil || r.Producer.Namespace() != p.producer.Unit.Namespace() ||
		r.Consumer.Namespace != p.consumer.Unit.Namespace() {
		return false
	}
	if r.Producer.IsUnit() && r.Producer.UnitID() != p.producer.Unit.UnitID() {
		return false
	}
	if r.Producer.IsCollection() && r.Producer.CollectionID() != p.producer.Collection.CollectionID() {
		return false
	}
	switch r.Consumer.Kind {
	case outputshare.ConsumerUnit:
		return r.Consumer.ID == p.consumer.Unit.UnitID()
	case outputshare.ConsumerCollection:
		return r.Consumer.ID == p.consumer.Collection.CollectionID()
	case outputshare.ConsumerNamespace:
		return true
	default:
		return false
	}
}

// recordJob must succeed before a job can receive outputs. An unavailable
// producer namespace has no audit log and can never serve an allowed read.
func (c *Checker) recordJob(ctx context.Context, req *outputshare.ReadRequest, p *jobProbe, check string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), denialWriteTimeout)
	defer cancel()
	entry := c.readEntry(req.Caller, req.Producer.Unit)
	if a, ok := ctx.Value(readAuditKey{}).(readAudit); ok {
		entry.SourceIP = a.facts.SourceIP()
		entry.UserAgent = a.facts.UserAgent()
		entry.RequestID = a.facts.RequestID()
		entry.Channel = a.facts.Channel()
	}
	if check != "" {
		entry.Reason = denialReasonPrefix + check + " for " + p.consumer.Unit.UnitID()
		return c.writeLimited(ctx, c.jobs.limiter, jobKey(req.Caller, p.consumer.Unit.Namespace()), entry)
	}
	entry.Outcome = audit.OutcomeSuccess
	entry.Version = req.Latest
	entry.Reason = "output read by " + p.consumer.Unit.UnitID()
	if p.rule.ID != "" {
		entry.Reason += " with rule " + string(p.rule.ID)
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
	return p.ruleErr == nil && p.matches()
}

// SharedJobRead reports whether a job asks for another unit in its own namespace.
// A route can check the namespace before it knows the stable ID. A unit
// with no stable ID never counts as the unit of the job. Principal-only
// installations retain whole-state authorization for jobs.
func (c *Checker) SharedJobRead(ctx context.Context, p identity.Principal, u identity.Object) (bool, error) {
	if c.jobs == nil {
		return false, nil
	}
	current, err := c.jobUnit(ctx, p)
	if err != nil || current.Namespace() != u.Namespace() {
		c.recordJobRefusal(ctx, p, u.Namespace().String(), u.UnitID(), outputshare.CheckCaller)
		return false, outputshare.ErrUnknownProducer
	}
	return current.UnitID() != u.UnitID(), nil
}
