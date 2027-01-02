package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The name, the kind and the interval of the reconcile schedule. The name and
// the kind match, as for the other schedules of the server, so the key of the
// operation of a tick names its schedule.
const (
	// ReconcileName is the name of the reconcile schedule.
	ReconcileName = "job.reconcile"
	// KindReconcile is the durable kind of the operation that one tick of the
	// reconcile schedule starts.
	KindReconcile durable.Kind = "job.reconcile"
	// ReconcileVersion is the version of KindReconcile.
	ReconcileVersion = 1
	// ReconcileInterval is the time between two ticks of the reconcile
	// schedule.
	ReconcileInterval = time.Minute
)

// Limits of one run of the reconcile.
const (
	// DefaultReconcileBatch is the number of jobs that one query of the
	// reconcile reads.
	DefaultReconcileBatch = 200
	// maxReconcilePages bounds the pages that one run reads for one kind of
	// work, so a very long queue cannot hold a run for longer than a tick.
	maxReconcilePages = 10
)

// ReconcilerConfig configures a Reconciler. A zero timeout, age or batch takes
// its default.
type ReconcilerConfig struct {
	// Recheck reads the approval defaults for the ID, NamespaceID and
	// Spec of a queued job. A missing reader or an error blocks a phase
	// that changes the unit.
	Recheck func(context.Context, *Job) (Decision, error)
	// DecidePlan evaluates the gates of change.planned for the stored plan of
	// the phase before the current phase of a queued job, and writes the
	// decision record. The fence is the one of the namespace of the job. A deny
	// is a decision and not an error. The reconcile calls it one time for each
	// stored plan, before the apply phase waits for approvals or dispatches, and
	// again some minutes after a decision that ended in an error.
	// When the write of the decision into the job fails, the reconcile calls it
	// again, and that call writes another record.
	//
	// ErrUnitGone ends the job. Each other error, and a missing function, keeps
	// the job queued, so no apply starts.
	DecidePlan func(context.Context, *Job, namespace.Fence) (PlanDecision, error)

	Store Store
	// Principal is the identity that the reconcile acts as. Its audit entries
	// name it. It is required and has no default. It holds no action that
	// starts a job.
	Principal identity.Principal
	// Authorizer decides, before each change of a job, whether Principal may
	// do identity.ActionJobReconcile on the unit of the job. It is required and
	// has no default.
	Authorizer identity.Authorizer
	// Namespaces gives the current fence of the namespace of a job.
	Namespaces NamespaceReader
	// QueueTimeout is the time that a job stays queued before it expires.
	// Zero takes DefaultQueueTimeout.
	QueueTimeout time.Duration
	// DispatchTimeout is the time that a job stays dispatched, with no claim,
	// before it expires. Zero takes DefaultDispatchTimeout.
	DispatchTimeout time.Duration
	// StateTimeout is the time that a write-back job waits for the state
	// version that closes it before it expires. Zero takes
	// DefaultStateTimeout.
	StateTimeout time.Duration
	// MaxPlanAge is the oldest plan that an apply phase applies. Zero takes
	// DefaultMaxPlanAge.
	MaxPlanAge time.Duration
	// Approvers decides which signatures count when the reconcile reads the
	// gate of a queued job, as at the dispatch of a phase: a dev subject
	// fills no slot on a production installation. The zero value is a
	// production installation that matches no dev subject, and then no
	// signature counts: fail closed.
	Approvers gate.ApproverPolicy
	// FreshGuard tells whether the gate of a queued job counts an approval that
	// records auth none. Make it with NewFreshGuard. The zero value requires
	// the step: fail closed.
	FreshGuard freshstep.Guard
	// Reviews reads the review request of a job that waits for it (Job.WaitsForReview)
	// before it expires, and returns the change that it makes: ReviewMerged or
	// ReviewRejected. It returns false for an open one. Each error means that the
	// state is not known. Nil reads none.
	Reviews func(ctx context.Context, j *Job) (Change, bool, error)
	// Batch is the number of jobs that one query reads. Zero takes
	// DefaultReconcileBatch.
	Batch int
	// Now is the time source, for the time of the timeouts and of the audit
	// entries. Nil takes time.Now.
	Now func() time.Time
	// Log receives the jobs that one run could not change. Nil discards.
	Log *slog.Logger
}

// Reconciler does the periodic work of the job model: it ends the orphans,
// expires the jobs past their timeouts and dispatches the queued jobs whose
// wait ended. The reconcile schedule runs it once each tick on one instance.
// Every change is one Store.Apply bound to the version that the run read, so a
// change that another instance, a cancel or an executor made first wins and
// the run skips the job. A job that a run cannot dispatch stays queued and shows
// what holds it, and the next tick tries again.
type Reconciler struct {
	cfg    ReconcilerConfig
	denier StartDenier
}

// NewReconciler checks cfg, fills its defaults and returns a Reconciler. It
// returns ErrInvalid for a config with no store or no namespace reader, or a
// negative timeout, age or batch, for a config with no principal or no
// authorizer, and for a store that is no StartDenier: each refusal of the
// reconcile writes its denial entry through the store, so a store that cannot
// write it cannot run the reconcile.
func NewReconciler(cfg ReconcilerConfig) (*Reconciler, error) {
	if err := checkReconcilerConfig(&cfg); err != nil {
		return nil, err
	}

	denier, ok := cfg.Store.(StartDenier)
	if !ok {
		return nil, fmt.Errorf("%w: a reconciler needs a job store that records a denied change", ErrInvalid)
	}

	cfg.QueueTimeout = durationOr(cfg.QueueTimeout, DefaultQueueTimeout)
	cfg.DispatchTimeout = durationOr(cfg.DispatchTimeout, DefaultDispatchTimeout)
	cfg.StateTimeout = durationOr(cfg.StateTimeout, DefaultStateTimeout)
	cfg.MaxPlanAge = durationOr(cfg.MaxPlanAge, DefaultMaxPlanAge)

	if cfg.Batch == 0 {
		cfg.Batch = DefaultReconcileBatch
	}

	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}

	return &Reconciler{cfg: cfg, denier: denier}, nil
}

// checkReconcilerConfig returns ErrInvalid for a config that NewReconciler
// refuses, apart from the check of the StartDenier.
func checkReconcilerConfig(cfg *ReconcilerConfig) error {
	if cfg.Store == nil || cfg.Namespaces == nil {
		return fmt.Errorf("%w: a reconciler needs a job store and a namespace reader", ErrInvalid)
	}

	if err := checkHousekeepingIdentity(cfg.Principal, cfg.Authorizer); err != nil {
		return fmt.Errorf("a reconciler needs a principal and an authorizer: %w", err)
	}

	if cfg.QueueTimeout < 0 || cfg.DispatchTimeout < 0 || cfg.StateTimeout < 0 || cfg.MaxPlanAge < 0 || cfg.Batch < 0 {
		return fmt.Errorf("%w: a reconciler needs timeouts, a plan age and a batch of 0 or more", ErrInvalid)
	}

	return nil
}

// durationOr returns d, or def when d is zero.
func durationOr(d, def time.Duration) time.Duration {
	if d == 0 {
		return def
	}

	return d
}

// ReconcileResult counts what one run of the reconcile changed.
type ReconcileResult struct {
	// Ended counts the orphans that the run ended (AfterOperationEnded).
	Ended int
	// Expired counts the jobs that the run expired.
	Expired int
	// Dispatched counts the queued jobs that the run dispatched.
	Dispatched int
	// Gated counts the queued jobs that the run moved to awaiting-approval,
	// because the gate of their current phase is not open.
	Gated int
	// Opened counts the jobs in awaiting-approval that the run moved to queued,
	// because every gate of their current phase is open.
	Opened int
	// Replanned counts the queued jobs that the run sent back to their plan
	// phase, because their plan was stale.
	Replanned int
	// Waiting counts the queued jobs that the run left queued, because the
	// defaults cannot be checked, the gates did not decide the plan, the unit is
	// busy, a freeze is active or a manual lock covers the unit.
	Waiting int
	// Skipped counts the jobs that a concurrent change or a stale fence kept
	// the run from changing. The next tick sees them again.
	Skipped int
	// Failed counts the jobs that the run could not change, for a reason that
	// it logged.
	Failed int
}

// Reconcile runs the work once: first it ends the orphans, so that their units
// are free, then it expires the jobs past a timeout, then it moves the waiting
// jobs with open gates to queued, and last it dispatches the queued jobs. It
// returns an error for a read of the last three steps that failed and for
// maintenance mode, which refuses every write. A failed read of the orphans is
// logged and counted, and the run goes on. A job that it cannot change is in
// the result and in the log, not in the error.
func (r *Reconciler) Reconcile(ctx context.Context) (ReconcileResult, error) {
	run := r.newRun()

	steps := []func(context.Context) error{run.endOrphans, run.expire, run.openWaiting, run.dispatchQueued}
	for _, step := range steps {
		if err := step(ctx); err != nil {
			return run.res, err
		}
	}

	return run.res, nil
}

// newRun returns the state of a run that starts now.
func (r *Reconciler) newRun() *reconcileRun {
	return &reconcileRun{
		r:       r,
		cause:   "",
		now:     r.cfg.Now().UTC(),
		fences:  make(map[namespace.Name]namespace.Fence),
		damaged: make(map[ID]struct{}),
		reading: 0,
		res: ReconcileResult{
			Ended:      0,
			Expired:    0,
			Opened:     0,
			Dispatched: 0,
			Gated:      0,
			Replanned:  0,
			Waiting:    0,
			Skipped:    0,
			Failed:     0,
		},
	}
}

// reconcileRun is the state of one run: its time, the fences that it read and
// the count of its changes.
type reconcileRun struct {
	// cause says what started the run, or is empty for the schedule.
	cause  string
	r      *Reconciler
	now    time.Time
	fences map[namespace.Name]namespace.Fence
	// damaged holds the job IDs of the damaged rows that the run reported, so
	// that one row is logged once in one run.
	damaged map[ID]struct{}
	res     ReconcileResult
	// reading is the time that the run waited for review requests.
	reading time.Duration
}

// fence returns the current fence of ns, read once for each run.
func (run *reconcileRun) fence(ctx context.Context, ns namespace.Name) (namespace.Fence, error) {
	if f, ok := run.fences[ns]; ok {
		return f, nil
	}

	n, err := run.r.cfg.Namespaces.GetNamespace(ctx, ns)
	if err != nil {
		return namespace.Fence{}, fmt.Errorf("namespace %s: %w", ns, err)
	}

	f := n.Fence()
	run.fences[ns] = f

	return f, nil
}

// endOrphans applies the event of AfterOperationEnded to each job that
// Store.Orphans returns. The pages repeat while the previous page ended jobs:
// an ended job leaves the next read.
func (run *reconcileRun) endOrphans(ctx context.Context) error {
	for range maxReconcilePages {
		orphans, damaged, err := run.r.cfg.Store.Orphans(ctx, run.r.cfg.Batch)
		if err != nil {
			// The expiry and the dispatch do not need the orphans. They run in
			// this tick, and the next tick reads the orphans again.
			run.res.Failed++
			run.r.cfg.Log.WarnContext(
				ctx,
				"job reconcile could not read the orphans",
				slog.String("error", err.Error()),
			)

			return nil
		}

		run.reportDamaged(ctx, damaged)

		ended := 0

		for i := range orphans {
			ok, err := run.endOrphan(ctx, &orphans[i])
			if err != nil {
				return err
			}

			if ok {
				ended++
			}
		}

		if ended == 0 || len(orphans)+len(damaged) < run.r.cfg.Batch {
			return nil
		}
	}

	return nil
}

// endOrphan ends one orphan, and reports whether it did.
func (run *reconcileRun) endOrphan(ctx context.Context, o *Orphan) (bool, error) {
	j := &o.Job

	ev, reason, err := AfterOperationEnded(o)
	if err != nil {
		run.fail(j, "end orphan", err)

		return false, nil
	}

	changed, err := run.apply(ctx, j, &Change{
		Job: j.ID, Version: j.Version, Event: ev, Wait: WaitNone, Reason: reason, Dispatch: nil,
		PlanNotBefore: time.Time{}, Executor: "", Claim: nil, Delivery: nil, MergedAt: time.Time{}, Approval: nil,
		End: nil,
	}, ActionJobCancel, orphanWhy(o, reason))
	if err != nil {
		return false, err
	}

	if changed {
		run.res.Ended++
	}

	return changed, nil
}

// orphanWhy returns the reason of the audit entry of the end of o, with the reason of the job
// or empty when the job recorded its delivery. entry limits its length.
func orphanWhy(o *Orphan, reason string) string {
	if reason == "" {
		reason = "the job recorded its delivery before the phase ended"
	}

	return fmt.Sprintf(
		"job %s was %s and its phase operation %s: %s", o.Job.ID, o.Job.State, operationLoss(o), reason,
	)
}

// operationLoss says how the operation of an orphan was lost.
func operationLoss(o *Orphan) string {
	if o.Missing {
		return "does not exist"
	}

	return "ended with no result for the job"
}

// expiry is one timeout: the state whose jobs it limits, and its length.
type expiry struct {
	state   State
	timeout time.Duration
}

// expire ends the jobs past their queue, dispatch or state timeout with
// EventExpire. A job that expires is final: it does not start again, and its
// reason says which timeout it hit.
func (run *reconcileRun) expire(ctx context.Context) error {
	cfg := &run.r.cfg
	limits := []expiry{
		{StateQueued, cfg.QueueTimeout},
		{StateDispatched, cfg.DispatchTimeout},
		{StateAwaitingState, cfg.StateTimeout},
	}

	for _, lim := range limits {
		before := run.now.Add(-lim.timeout)

		err := run.eachJob(ctx, stateFilter(lim.state, before), func(j *Job) error {
			return run.expireJob(ctx, j, lim)
		})
		if err != nil {
			return err
		}
	}

	return nil
}

// expireJob expires j, which has been in the state of lim for longer than its
// timeout.
func (run *reconcileRun) expireJob(ctx context.Context, j *Job, lim expiry) error {
	reason := j.withPush(fmt.Sprintf("the job stayed %s for more than %s", lim.state, lim.timeout))

	if j.WaitsForReview() {
		ended, err := run.expireReviewed(ctx, j)

		switch {
		case errors.Is(err, errReviewUnread):
			reason += ", and " + errReviewUnread.Error()
		case err != nil || ended:
			return err
		default:
		}
	}

	changed, err := run.apply(ctx, j, &Change{
		Job: j.ID, Version: j.Version, Event: EventExpire, Wait: WaitNone, Reason: reason, Dispatch: nil,
		PlanNotBefore: time.Time{}, Executor: "", Claim: nil, Delivery: nil, MergedAt: time.Time{}, Approval: nil,
		End: nil,
	}, ActionJobCancel, reason)
	if err != nil {
		return err
	}

	if changed {
		run.res.Expired++
	}

	return nil
}

// openWaiting moves each job in awaiting-approval whose gates are all open to
// queued. A verdict moves its job itself. This step is for a change with no
// verdict: the installation setting freshAuthEnabled went off, or a default
// shortened a window that the recorded steps still meet. No later verdict could
// move such a job, because its gates accept none. The dispatch reads the
// approval defaults and counts the gates again.
func (run *reconcileRun) openWaiting(ctx context.Context) error {
	return run.eachJob(ctx, stateFilter(StateAwaitingApproval, time.Time{}), func(j *Job) error {
		return run.openJob(ctx, j)
	})
}

// openJob applies EventApproved to the waiting job j when its phase has gates
// and all of them are open.
//
// Defense in depth: the store counts the gates again in the transaction of the
// change. This count stays, because only it applies the approver policy.
func (run *reconcileRun) openJob(ctx context.Context, j *Job) error {
	if j.Current < 0 || j.Current >= len(j.Phases) {
		run.fail(j, "open", fmt.Errorf("%w: job %s waits with no phase left", ErrInvalid, j.ID))

		return nil
	}

	p := &j.Phases[j.Current]

	status := GatesStatus(p.Gates, p.Approvals, j.StartedBy, run.r.cfg.Approvers, run.r.cfg.FreshGuard.Required(ctx))
	if len(p.Gates) == 0 || status != GateOpen {
		return nil
	}

	action, err := reconcileAction(j)
	if err != nil {
		run.fail(j, "open", err)

		return nil
	}

	changed, err := run.apply(ctx, j, &Change{
		Job: j.ID, Version: j.Version, Event: EventApproved, Wait: WaitNone, Reason: "", Dispatch: nil,
		PlanNotBefore: time.Time{}, Executor: "", Claim: nil, Delivery: nil, MergedAt: time.Time{}, Approval: nil,
		End: nil,
	}, action, "the recorded approvals meet every requirement of phase "+string(p.Kind)+" under the current settings")
	if err != nil {
		return err
	}

	if changed {
		run.res.Opened++
	}

	return nil
}

// expireReviewed applies what a person did with the review request of j, and reports
// whether j needs no expiry now. It returns errReviewUnread when the server could not
// read the review request. The authorizer decides before the read, so a revoked grant
// stops the call to the Git host too.
//
// A slow Git host must not hold back the other work of the schedule. So a run starts
// no read after its reads took reviewReadTime, and the job stays for the next run.
// Each run reads at least one, so the jobs all get their turn.
func (run *reconcileRun) expireReviewed(ctx context.Context, j *Job) (bool, error) {
	if run.reading >= reviewReadTime {
		return true, nil
	}

	ok, err := run.allowed(ctx, j)
	if err != nil || !ok {
		return true, err
	}

	start := run.r.cfg.Now()
	seen := reviewFirst(ctx, run.r.cfg.Reviews, run.r.cfg.Log, j, run.r.cfg.Now)
	run.reading += run.r.cfg.Now().Sub(start)

	if run.reading >= reviewReadTime {
		run.r.cfg.Log.WarnContext(ctx,
			"the Git host is slow: this run reads no more review requests of expired jobs",
			slog.Duration("reads", run.reading))
	}

	c := seen.change
	if c == nil {
		return false, seen.err
	}

	why := c.Reason
	if c.Event == EventMerged {
		why = "a person merged the review request"
	}

	_, err = run.apply(ctx, j, c, identity.ActionJobReconcile, why)

	return true, err
}

// dispatchQueued tries each queued job once. A job whose gate is not open goes
// to awaiting-approval, a job with a stale plan goes back to its plan phase,
// and any other job dispatches. A refusal for a busy unit, a freeze or a manual
// lock leaves the job queued. The job then shows the wait and what holds it.
func (run *reconcileRun) dispatchQueued(ctx context.Context) error {
	return run.eachJob(ctx, stateFilter(StateQueued, time.Time{}), func(j *Job) error {
		return run.dispatchJob(ctx, j)
	})
}

// dispatchJob moves the queued job j forward, if its wait ended.
func (run *reconcileRun) dispatchJob(ctx context.Context, j *Job) error {
	if j.Current < 0 || j.Current >= len(j.Phases) {
		run.fail(j, "dispatch", fmt.Errorf("%w: job %s is queued with no phase left", ErrInvalid, j.ID))

		return nil
	}

	if !matchesPhases(j) {
		return run.denyDefaults(ctx, j)
	}

	// The gates decide the plan first, so no person approves a plan that a gate
	// denies.
	if proceed, err := run.decidePlan(ctx, j); !proceed || err != nil {
		return err
	}

	p := &j.Phases[j.Current]

	if p.Kind.Changes() {
		proceed, err := run.recheck(ctx, j)
		if !proceed || err != nil {
			return err
		}
	}

	status := GatesStatus(p.Gates, p.Approvals, j.StartedBy, run.r.cfg.Approvers, run.r.cfg.FreshGuard.Required(ctx))
	if status == GateOpen {
		return run.dispatch(ctx, j)
	}

	if status == GateWaiting {
		return run.gate(ctx, j)
	}

	// A rejected gate ends the job at the rejection, so a queued job never
	// holds one. The job stays for a person to read.
	run.fail(j, "dispatch", fmt.Errorf("%w: job %s is queued behind a gate that is not open", ErrInvalid, j.ID))

	return nil
}

// checkFreeze refuses the dispatch of the current phase of j when a freeze of
// its namespace is active and j has no break-glass.
//
// Defense in depth: the store refuses a change dispatch in a freeze in the
// transaction of the dispatch. This check stays so that a store that misses the
// rule never dispatches a job in a freeze. It does not rely on the store.
// The freezes come from the job store. A store that is no FreezeStore reads no
// freeze, so the reconcile dispatches no job that changes a unit: fail closed.
func (run *reconcileRun) checkFreeze(ctx context.Context, j *Job) error {
	freezes, ok := run.r.cfg.Store.(FreezeStore)
	if !ok {
		return ErrNoFreezeStore
	}

	freezeGate, err := NewFreezeGate(ctx, freezes, j.Spec.Unit.Namespace(), run.now)
	if err != nil {
		return err
	}

	return freezeGate.Allow(j.Phases[j.Current].Kind, j.BreakGlass)
}

// denyFrozen writes the denial entry of a dispatch that a freeze refused, with
// recordFrozen's text, in one fenced transaction. The job stays queued. A
// refusal that is not ErrFrozen gets the fixed reason of gateFailureReason,
// and its raw error goes to the log only: a raw error can hold a line break or
// more text than the limit of an audit reason. A failed write is logged and
// counted for the job: the dispatch stays refused.
//
// A changed wait and its denial commit together. If the job already shows
// the wait or cannot show it, write only the denial for this pass.
func (run *reconcileRun) denyFrozen(ctx context.Context, j *Job, refusal error) {
	frozen := errors.Is(refusal, ErrFrozen)

	action, err := reconcileAction(j)
	if err != nil {
		run.fail(j, "dispatch", err)

		return
	}

	fence, err := run.fence(ctx, j.Spec.Unit.Namespace())
	if err != nil {
		run.skip(j, err)

		return
	}

	reason := "dispatch refused: "
	if frozen {
		reason += frozenReason(refusal)
	} else {
		reason += gateFailureReason(refusal)
		run.r.cfg.Log.WarnContext(ctx, "job reconcile could not check the freezes of a job",
			slog.String("job", string(j.ID)), slog.String("error", refusal.Error()))
	}
	denial := run.entry(j, action, reason)
	denial.Outcome = audit.OutcomeDenied

	if frozen && run.hold(ctx, j, holdOf(refusal), fence, &denial) {
		return
	}

	if err := run.r.denier.DenyStart(ctx, fence, denial); err != nil {
		run.fail(j, "dispatch", fmt.Errorf("%w; the denial entry is not written: %w", refusal, err))
	}
}

// holdOf returns the wait of a dispatch that err refused, with the name of what
// holds the job when err names it.
func holdOf(err error) WaitHold {
	h := WaitHold{Reason: WaitUnitBusy, For: ""}

	switch {
	case errors.Is(err, ErrFrozen):
		h.Reason = WaitFrozen
		if e, ok := errors.AsType[*FrozenError](err); ok {
			h.For = e.Freeze
		}
	case errors.Is(err, ErrLocked):
		h.Reason = WaitLocked
		if e, ok := errors.AsType[*manuallock.LockedError](err); ok {
			h.For = string(e.Lock.Target.Kind)
		}
	case errors.Is(err, ErrChangeHold):
		h.Reason = WaitChangeHold
		if e, ok := errors.AsType[*changehold.HeldError](err); ok {
			h.For = e.Job
		}
	default:
		if e, ok := errors.AsType[*BusyError](err); ok {
			h.For = string(e.Holder)
		}
	}

	// Defense in depth: the store checks the holder too. A holder that is not valid
	// never hides the wait reason.
	if !ValidWaitsFor(h.For) {
		h.For = ""
	}

	return h
}

// shows reports whether the job j shows the wait h already. A hold with no known
// holder changes nothing for a job that shows the same reason: the reconcile
// writes when the reason or the holder changes, and not at each pass.
func (j *Job) shows(h WaitHold) bool {
	return j.Hold() == h || h.For == "" && j.Wait == h.Reason
}

// holdBlocked shows the wait of the queued job j whose dispatch a busy unit, a
// change hold or a manual lock refused. It writes the wait and one denied entry when the job does
// not show this wait yet, and nothing otherwise.
func (run *reconcileRun) holdBlocked(ctx context.Context, j *Job, refusal error) {
	h := holdOf(refusal)

	fence, err := run.fence(ctx, j.Spec.Unit.Namespace())
	if err != nil {
		run.skip(j, err)

		return
	}

	why := "dispatch refused: the job waits with the reason " + string(h.Reason)
	if h.For != "" {
		why += " for " + h.For
	}

	denial := run.entry(j, identity.ActionJobReconcile, why)
	denial.Outcome = audit.OutcomeDenied

	run.hold(ctx, j, h, fence, &denial)
}

// hold writes the wait h of the queued job j with the denied entry e, and reports
// whether the write committed. It writes nothing for a job that shows h already. A
// principal that may not change the job writes no wait, and e then says so. A failed
// write is logged: the dispatch stays refused, and the next pass tries again.
func (run *reconcileRun) hold(
	ctx context.Context, j *Job, h WaitHold, fence namespace.Fence, e *audit.Entry,
) bool {
	store, ok := run.r.cfg.Store.(defaultStore)
	if !ok || j.State != StateQueued || j.shows(h) {
		return false
	}

	err := authorizeHousekeeping(ctx, run.r.cfg.Authorizer, run.r.cfg.Principal, identity.ActionJobReconcile,
		j.Spec.Unit)
	if err != nil {
		e.Reason += "; the job does not show the wait: " +
			deniedReason(run.r.cfg.Principal.Subject, identity.ActionJobReconcile, err)
	} else {
		err = store.Hold(ctx, j, h, fence, *e)
	}

	if err != nil {
		run.r.cfg.Log.WarnContext(ctx, "job reconcile could not show the wait of a job",
			slog.String("job", string(j.ID)), slog.String("wait", string(h.Reason)), slog.String("error", err.Error()))
	}

	return err == nil
}

// dispatch applies EventDispatch to j. A freeze leaves the job queued, and
// denyFrozen records the refusal.
func (run *reconcileRun) dispatch(ctx context.Context, j *Job) error {
	if err := run.checkFreeze(ctx, j); err != nil {
		run.res.Waiting++

		run.denyFrozen(ctx, j, err)

		return nil
	}

	dispatch, err := dispatchOf(j)
	if err != nil {
		return err
	}

	c := Change{
		Job: j.ID, Version: j.Version, Event: EventDispatch, Wait: WaitNone, Reason: "", Dispatch: dispatch,
		PlanNotBefore: time.Time{}, Executor: "", Claim: nil, Delivery: nil, MergedAt: time.Time{}, Approval: nil,
		End: nil,
	}

	if j.Current > 0 && j.Phases[j.Current].Kind == PhaseApply && j.Phases[j.Current-1].Kind == PhasePlan {
		c.PlanNotBefore = run.now.Add(-run.r.cfg.MaxPlanAge)
	}

	action, err := reconcileAction(j)
	if err != nil {
		run.fail(j, "dispatch", err)

		return nil
	}

	why := "the wait of the job ended: phase " + string(j.Phases[j.Current].Kind) + " dispatched"
	if j.Wait != WaitNone {
		why += " after the wait " + string(j.Wait)
	}

	changed, err := run.apply(ctx, j, &c, action, why)
	if err != nil {
		return err
	}

	if changed {
		run.res.Dispatched++
	}

	return nil
}

// gate applies EventNeedApproval to the queued job j whose gate is not open.
func (run *reconcileRun) gate(ctx context.Context, j *Job) error {
	action, err := reconcileAction(j)
	if err != nil {
		run.fail(j, "gate", err)

		return nil
	}

	changed, err := run.apply(ctx, j, &Change{
		Job: j.ID, Version: j.Version, Event: EventNeedApproval, Wait: WaitNone, Reason: "", Dispatch: nil,
		PlanNotBefore: time.Time{}, Executor: "", Claim: nil, Delivery: nil, MergedAt: time.Time{}, Approval: nil,
		End: nil,
	}, action, "the gate of phase "+string(j.Phases[j.Current].Kind)+" needs approval")
	if err != nil {
		return err
	}

	if changed {
		run.res.Gated++
	}

	return nil
}

// reconcileAction returns the action that lets a principal start j: the action
// that a dispatch by the reconcile is an effect of.
func reconcileAction(j *Job) (identity.Action, error) {
	reqs, err := StartRequirements(j.Spec, j.BreakGlass)
	if err != nil {
		return "", err
	}

	if len(reqs) == 0 {
		return "", fmt.Errorf("%w: job %s has no start action", ErrInvalid, j.ID)
	}

	return reqs[0].Action, nil
}

// stateFilter selects the jobs in state s whose state changed before the time
// before, or every job in s when before is the zero time.
func stateFilter(s State, before time.Time) Filter {
	return Filter{
		Namespace:          "",
		UnitID:             "",
		States:             []State{s},
		Limit:              0,
		After:              "",
		StateChangedBefore: before,
		StateChangedAfter:  time.Time{},
	}
}

// eachJob calls fn for each job that f selects, newest first, in pages. A page
// reads Batch rows, and a run reads at most maxReconcilePages pages. A damaged
// row is not a job: the run reports it once and goes on.
func (run *reconcileRun) eachJob(ctx context.Context, f Filter, fn func(*Job) error) error {
	f.Limit = run.r.cfg.Batch

	for range maxReconcilePages {
		page, err := run.r.cfg.Store.List(ctx, f)
		if err != nil {
			return fmt.Errorf("list jobs: %w", err)
		}

		run.reportDamaged(ctx, page.Damaged)

		for i := range page.Jobs {
			if err := fn(&page.Jobs[i]); err != nil {
				return err
			}
		}

		if page.After == "" {
			return nil
		}

		f.After = page.After
	}

	return nil
}

// reportDamaged logs each damaged row of the run once, with its job ID and the
// kind of the damage. A damaged row stays where it is: the run never
// dispatches, expires or closes it. A person reads the row and cancels the job
// by its ID.
func (run *reconcileRun) reportDamaged(ctx context.Context, rows []DamagedRow) {
	for i := range rows {
		id := rows[i].ID
		if _, seen := run.damaged[id]; seen {
			continue
		}

		run.damaged[id] = struct{}{}

		run.r.cfg.Log.WarnContext(ctx, "job reconcile skipped a damaged job row", slog.String("job", string(id)),
			slog.String("reason", rows[i].Reason))
	}
}

// denyReconcile writes the denial entry of a change that the authorizer
// refused, with the principal, the action identity.ActionJobReconcile and the
// unit of j, in one fenced transaction. The job stays as it is. A failed write
// is returned: a refusal with no audit entry is not allowed to pass as done.
func (run *reconcileRun) denyReconcile(ctx context.Context, j *Job, cause error) error {
	run.fail(j, "authorize", cause)

	fence, err := run.fence(ctx, j.Spec.Unit.Namespace())
	if err != nil {
		// The denial entry needs the fence of the namespace. With no fence
		// there is no entry, so the refusal is returned with the read error
		// and is not a silent skip.
		run.r.cfg.Log.WarnContext(ctx, "job reconcile could not read the fence of a denial entry",
			slog.String("job", string(j.ID)), slog.String("error", err.Error()))

		return errors.Join(cause, fmt.Errorf("job reconcile: read the fence of the denial entry: %w", err))
	}

	denial := run.entry(j, identity.ActionJobReconcile,
		deniedReason(run.r.cfg.Principal.Subject, identity.ActionJobReconcile, cause))
	denial.Outcome = audit.OutcomeDenied

	if err := run.r.denier.DenyStart(ctx, fence, denial); err != nil {
		run.r.cfg.Log.WarnContext(ctx, "job reconcile could not write a denial entry",
			slog.String("job", string(j.ID)), slog.String("error", err.Error()))

		return errors.Join(cause, fmt.Errorf("job reconcile: write the denial entry: %w", err))
	}

	return nil
}

// allowed asks the authorizer whether the principal of the reconcile may do
// identity.ActionJobReconcile on the unit of j. It reports true for an allow.
// A denial, and an authorizer that fails, write the denial entry and report
// false. A failed write of the entry is returned.
func (run *reconcileRun) allowed(ctx context.Context, j *Job) (bool, error) {
	err := authorizeHousekeeping(ctx, run.r.cfg.Authorizer, run.r.cfg.Principal, identity.ActionJobReconcile,
		j.Spec.Unit)
	if err != nil {
		return false, run.denyReconcile(ctx, j, err)
	}

	return true, nil
}

// apply applies c to j with one audit entry, and reports whether the job
// changed. Before it changes anything, it asks the authorizer whether the
// principal of the reconcile may do identity.ActionJobReconcile on the unit of
// j. A denial changes nothing and writes a denial entry. A conflict, a stale
// fence and a namespace that left are not errors: another writer got there
// first, or the namespace is gone, and the next tick reads the job again. A
// refusal of the dispatch rules counts the job as waiting. Maintenance mode is
// an error, because it refuses every write. Any other error is logged and
// counted for the job.
func (run *reconcileRun) apply(
	ctx context.Context,
	j *Job,
	c *Change,
	action identity.Action,
	why string,
) (bool, error) {
	// Each change of the reconcile passes here, so no change skips the check.
	// The principal holds job:reconcile and no start action: a revoke of the
	// grant stops the reconcile.
	ok, err := run.allowed(ctx, j)
	if err != nil || !ok {
		return false, err
	}

	fence, err := run.fence(ctx, j.Spec.Unit.Namespace())
	if err != nil {
		run.skip(j, err)

		return false, nil
	}

	_, err = run.r.cfg.Store.Apply(ctx, *c, fence, []audit.Entry{run.entry(j, action, why)})

	return run.afterApply(ctx, j, c, err)
}

// afterApply handles the error of Store.Apply of the change c to j, as apply
// describes it.
func (run *reconcileRun) afterApply(ctx context.Context, j *Job, c *Change, err error) (bool, error) {
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, maintenance.ErrInMaintenance):
		return false, fmt.Errorf("apply %s to job %s: %w", c.Event, j.ID, err)
	case errors.Is(err, ErrConflict) || errors.Is(err, namespace.ErrFenced) || errors.Is(err, namespace.ErrNotFound) ||
		errors.Is(err, ErrNotFound) || errors.Is(err, ErrFinished) || errors.Is(err, ErrTransition):
		run.skip(j, err)

		return false, nil
	case c.Event == EventDispatch:
		return run.afterRefusedDispatch(ctx, j, err)
	default:
		run.fail(j, string(c.Event), err)

		return false, nil
	}
}

// afterRefusedDispatch handles the error of a dispatch. A busy unit, a freeze,
// a change hold and a manual lock are waits: the job stays queued, and it shows the wait and what
// holds it. A stale plan sends the job back to its plan phase. A missing plan and a
// unit that is gone end the job. Any other error is a failure of this pass, and the
// job stays queued.
func (run *reconcileRun) afterRefusedDispatch(ctx context.Context, j *Job, err error) (bool, error) {
	switch {
	case errors.Is(err, ErrFrozen):
		run.res.Waiting++

		run.denyFrozen(ctx, j, err)

		return false, nil
	case errors.Is(err, ErrUnitBusy) || errors.Is(err, ErrLocked) || errors.Is(err, ErrChangeHold):
		run.res.Waiting++

		run.holdBlocked(ctx, j, err)

		return false, nil
	case errors.Is(err, ErrNoPlan):
		// Checked before ErrPlanStale, which an ErrNoPlan error also wraps: a
		// new plan phase would store no plan either, so the job would plan
		// again with no end.
		return false, run.failQueued(ctx, j, ReasonNoPlan)
	case errors.Is(err, ErrUnitGone):
		// A new unit with the name gets a new ID. A restore of the deleted unit
		// brings the ID back, but its state can be older than the plan of the job.
		return false, run.failQueued(ctx, j, ReasonUnitGone)
	case errors.Is(err, ErrPlanStale):
		return false, run.replan(ctx, j, err)
	default:
		run.fail(j, string(EventDispatch), err)

		return false, nil
	}
}

// ReasonNoPlan is the reason of a job that failed because its plan phase
// stored no plan and the next phase needs one.
const ReasonNoPlan = "the plan phase stored no plan, so the next phase cannot run: read the log of the plan phase " +
	"and start a new job"

// ReasonUnitGone is the reason of a job that failed because its unit left the
// inventory while the job was in the queue.
const ReasonUnitGone = "the stack or workspace of the job does not exist: it was deleted while the job was in the queue"

// failQueued applies EventPhaseFailed to the queued job j with the reason. No
// later pass could dispatch the job.
func (run *reconcileRun) failQueued(ctx context.Context, j *Job, reason string) error {
	action, err := reconcileAction(j)
	if err != nil {
		run.fail(j, "end the queued job", err)

		return nil
	}

	changed, err := run.apply(ctx, j, &Change{
		Job: j.ID, Version: j.Version, Event: EventPhaseFailed, Wait: WaitNone, Reason: reason, Dispatch: nil,
		PlanNotBefore: time.Time{}, Executor: "", Claim: nil, Delivery: nil, MergedAt: time.Time{}, Approval: nil,
		End: nil,
	}, action, reason)
	if err != nil {
		return err
	}

	if changed {
		run.res.Ended++
	}

	return nil
}

// replan applies EventReplan to the queued job j whose plan is stale. stale is
// the error of the refused dispatch: it names the state version that the plan
// read and the current one, so the reason of the replan holds both.
func (run *reconcileRun) replan(ctx context.Context, j *Job, stale error) error {
	action, err := reconcileAction(j)
	if err != nil {
		run.fail(j, "replan", err)

		return nil
	}

	reason := stale.Error()

	changed, err := run.apply(ctx, j, &Change{
		Job: j.ID, Version: j.Version, Event: EventReplan, Wait: WaitNone, Reason: reason, Dispatch: nil,
		PlanNotBefore: time.Time{}, Executor: "", Claim: nil, Delivery: nil, MergedAt: time.Time{}, Approval: nil,
		End: nil,
	}, action, reason)
	if err != nil {
		return err
	}

	if changed {
		run.res.Replanned++
	}

	return nil
}

// skip counts a job that a concurrent change kept the run from changing.
func (run *reconcileRun) skip(j *Job, err error) {
	run.res.Skipped++
	run.r.cfg.Log.Debug("job reconcile skipped a job", slog.String("job", string(j.ID)),
		slog.String("reason", err.Error()))
}

// fail counts and logs a job that the run could not change.
func (run *reconcileRun) fail(j *Job, what string, err error) {
	run.res.Failed++
	run.r.cfg.Log.Warn("job reconcile could not change a job", slog.String("job", string(j.ID)),
		slog.String("step", what), slog.String("error", err.Error()))
}

// entry returns the audit entry of an automatic change of j: the subject of
// the principal of the reconcile, the action that the change is an effect of, the unit, the job and
// the reason. When an approval caused the run and not the schedule, the entry has the
// cause and names the approval. It cuts a long reason: the audit log refuses it, and the
// store would then refuse the change in each run.
func (run *reconcileRun) entry(j *Job, action identity.Action, why string) audit.Entry {
	unit := j.Spec.Unit

	why = ReconcileName + ": " + why

	var changes []audit.Change

	if run.cause != "" {
		why = joinCause(why, run.cause)
		changes = lastApproval(j)
	}

	return audit.Entry{
		At:            run.now,
		Namespace:     unit.Namespace(),
		Subject:       run.r.cfg.Principal.Subject,
		IDPSubject:    "",
		TokenID:       "",
		Action:        string(action),
		Object:        unit.String(),
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       changes,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      unit.UnitID(),
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: audit.PrincipalKindService,
		JobID:         string(j.ID),
		Reason:        cutRunes(why, audit.MaxReasonLen),
		Origin:        nil,
	}
}

func (run *reconcileRun) denyDefaults(ctx context.Context, j *Job) error {
	run.res.Waiting++
	f, err := run.fence(ctx, j.Spec.Unit.Namespace())
	if err != nil {
		run.skip(j, err)
		return nil
	}
	e := run.entry(j, identity.ActionJobReconcile, "cannot verify the approval defaults")
	e.Outcome = audit.OutcomeDenied
	// The job document shows the wait, so a person can see why the job does
	// not dispatch. A job that already shows it gets the entry only.
	if run.hold(ctx, j, WaitHold{Reason: WaitApprovalDefaults, For: ""}, f, &e) {
		return nil
	}
	if err := run.r.denier.DenyStart(ctx, f, e); err != nil {
		return fmt.Errorf("record the approval default refusal: %w", err)
	}
	return nil
}

// recheck lets dispatch continue only after a successful read with no
// increase. An increase and its approval wait commit together.
func (run *reconcileRun) recheck(ctx context.Context, j *Job) (bool, error) {
	read := run.r.cfg.Recheck
	if read == nil {
		return false, run.denyDefaults(ctx, j)
	}
	// The reader needs the spec and namespace identity only. Keep the
	// stored phase and its approval records private to the reconcile.
	var request Job
	request.ID, request.NamespaceID, request.Spec = j.ID, j.NamespaceID, j.Spec
	d, err := read(ctx, &request)
	if errors.Is(err, ErrUnitGone) {
		return false, run.failQueued(ctx, j, ReasonUnitGone)
	}
	kind := j.Phases[j.Current].Kind
	defaults, found := d.Gates[kind]
	if err != nil || !d.Allow || len(d.Gates) > 0 && (!found || len(defaults) == 0 || len(d.Gates) != 1) {
		return false, run.denyDefaults(ctx, j)
	}
	_, changed, err := QueuedDefaults(j, defaults)
	if err != nil {
		return false, run.denyDefaults(ctx, j)
	}
	if !changed {
		return true, nil
	}
	return false, run.requireDefaults(ctx, j, defaults)
}

func (run *reconcileRun) requireDefaults(ctx context.Context, j *Job, defaults []Gate) error {
	store, ok := run.r.cfg.Store.(defaultStore)
	if !ok {
		return run.denyDefaults(ctx, j)
	}
	action, err := reconcileAction(j)
	if err != nil {
		return run.denyDefaults(ctx, j)
	}
	f, err := run.fence(ctx, j.Spec.Unit.Namespace())
	if err != nil {
		run.skip(j, err)
		return nil
	}
	allowed, err := run.allowed(ctx, j)
	if err != nil || !allowed {
		return err
	}
	e := run.entry(j, action, ReasonApprovalDefault)
	err = store.RequireDefaults(ctx, j, defaults, f, e)
	if err != nil {
		if errors.Is(err, ErrInvalid) {
			return run.denyDefaults(ctx, j)
		}
		var c Change
		c.Event = EventNeedApproval
		_, err = run.afterApply(ctx, j, &c, err)
		return err
	}
	run.res.Gated++
	return nil
}
