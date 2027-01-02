package job

import (
	"context"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Change is one transition of a job: from the version that the caller
// read, by an event, to the next state.
type Change struct {
	Job     ID
	Version int64
	Event   Event
	// Wait is the new wait reason of a job that stays queued.
	Wait WaitReason
	// Reason is the reason of a terminal state, or the reason of a replan
	// that keeps the job queued.
	Reason string
	// Dispatch is set on EventDispatch: the store starts the durable
	// operation in the transaction of the change. Its key is PhaseKey.
	Dispatch *durable.StartRequest
	// PlanNotBefore is now minus the maximum plan age, on EventDispatch of
	// an apply phase after a plan phase. A plan made before it is stale.
	PlanNotBefore time.Time
	// Executor names the runner or the instance, on EventClaim.
	Executor string
	// Claim is set on EventClaim of a phase that a runner claimed as a
	// durable operation. The store checks it in the transaction of the
	// change, before it applies the event: the job must be at the phase of
	// the operation of Claim, and Claim must be the live claim of that
	// operation (its token current, its lease not expired on the clock of
	// the store). Else the change fails with ErrClaimLost and changes
	// nothing, so a holder that lost its claim to a takeover leaves neither
	// the executor, the claim count nor the audit entry of the claim in the
	// job. It is nil for an executor that holds no durable claim.
	Claim *durable.Claim
	// Delivery is set on EventDelivered: the store keeps it in the job.
	Delivery *DeliveryResult
	// MergedAt is set on EventMerged: the time of the merge, as the forge
	// reported it. The store keeps it in the delivery of the job.
	MergedAt time.Time
	// Approval is set when the change records an approval.
	Approval *Approval
	// End is set on EventRelease, EventHeld, EventHold, EventDefer, EventBlocked, EventPhaseFailed, EventPhaseDone,
	// EventLastPhaseDone and EventDelivered of a claimed phase: the store
	// ends the durable operation of the claim in the transaction of the
	// change, and so the end and the event commit together or not at all.
	// The claim binds the event: it applies only while the job is at the
	// phase of the operation of the claim and the claim is the live claim of
	// that operation.
	End *OperationEnd
}

// EndKind says how Change.End ends the durable operation of a claim.
type EndKind string

// The kinds of OperationEnd.
const (
	// EndComplete ends the operation succeeded. While a cancel is requested
	// it ends the operation canceled, as EndRelease does. So for the last
	// phase of a job during a cancel, the event (EventLastPhaseDone) ends the
	// job succeeded, because the change happened, and the durable record of
	// the operation says canceled. With no change the event is EventPhaseDone, and
	// the job ends canceled too.
	EndComplete EndKind = "complete"
	// EndFail ends the attempt with OperationEnd.Failure, as
	// durable.Store.Fail does.
	EndFail EndKind = "fail"
	// EndRelease returns the operation to pending, or ends it canceled
	// while a cancel is requested, as durable.Store.Release does. A cancel
	// can end the operation canceled while the job fails instead, when a
	// step that changes resources began: the operation is canceled and the
	// job is failed.
	EndRelease EndKind = "release"
)

// OperationEnd is the end of the durable operation of Claim, with the rule
// of Kind.
type OperationEnd struct {
	Claim durable.Claim
	Kind  EndKind
	// Failure is the failure of EndFail, and empty for the other kinds.
	Failure durable.Failure
	// Refusal is the reason of a claim that the runner refused, or empty. The
	// store appends a Refusal with it to Phase.Refusals of the current phase in
	// the transaction of the end. Only EventRelease and EventPhaseFailed accept
	// it.
	Refusal ReleaseReason
	// Delay is the time of EndRelease before the next claim, on the clock of
	// the store. A delay above zero on EventRelease adds 1 to
	// Phase.Waits. The delay is zero for the
	// other kinds, and at most MaxPostpone.
	Delay time.Duration
	// Avoid keeps the released operation from some runners for a time. It
	// replaces an earlier one, and an empty one ends it. Nil is for an end
	// after which no runner claims the operation again, and for a release that is no
	// refusal, which keeps an earlier one. Only EndRelease with a
	// Refusal accepts it.
	Avoid *durable.Avoidance
	// NoPush is the cause of a direct push that made no commit, or empty. The store
	// writes Job.NoPush with it in the transaction of the end (RecordNoPush). Only
	// DurableClaimer.EndWithoutPush sets it.
	NoPush NoPushCause
	// Reported is true for the end that the holder of the claim reported as
	// the result of the phase. Only such an end can confirm a change. Each
	// other end of a phase that began a change leaves the change hold of the
	// unit in place.
	Reported bool
	// LeaseLost says that the launcher could not confirm its last renewal.
	// Such a result cannot confirm that a change ended.
	LeaseLost bool
	// UnstoredState is the recovery file fact of the finish, or nil when the
	// launcher reported none. A kept or lost file keeps the hold.
	UnstoredState *UnstoredState
}

// Validate returns ErrInvalid for an end that names no operation, no owner or
// no token, or a kind that is unknown, for a delay that its kind cannot have, for a
// Refusal that does not count as a refusal, and for an Avoid on another end than a
// refused release, or for an invalid NoPush.
func (e *OperationEnd) Validate() error {
	if err := e.UnstoredState.Validate(); err != nil {
		return err
	}
	if err := e.validateClaim(); err != nil {
		return err
	}
	if err := e.validateKind(); err != nil {
		return err
	}
	if e.Refusal != "" && !e.Refusal.Counts() {
		return fmt.Errorf("%w: the reason %q is no refusal", ErrInvalid, string(e.Refusal))
	}
	if e.Delay != 0 {
		return e.validateDelay()
	}
	if e.Avoid != nil && e.NoPush == "" {
		return e.validateAvoid()
	}

	return e.checkNoPush()
}

// Refuse returns refusals with the refusal of e at the end, at the time now of the
// store. The Avoid of e replaces the one of an earlier refusal, and an end that fails
// the phase leaves nothing to claim. So the time of each earlier refusal ends at now at
// the latest.
func (e *OperationEnd) Refuse(refusals []Refusal, now time.Time) []Refusal {
	out := slices.Clone(refusals)
	last := Refusal{Runner: e.Claim.Owner, Reason: e.Refusal, At: now, OthersFirstUntil: time.Time{}}

	for i := range out {
		if out[i].OthersFirstUntil.After(now) {
			out[i].OthersFirstUntil = now
		}
	}

	if e.Avoid != nil && e.Avoid.For > 0 {
		last.OthersFirstUntil = now.Add(e.Avoid.For)
	}

	return append(out, last)
}

// validateClaim returns ErrInvalid for an end that names no operation, no owner
// or no token.
func (e *OperationEnd) validateClaim() error {
	if e.Claim.Operation == "" || e.Claim.Owner == "" || e.Claim.Token <= 0 {
		return fmt.Errorf("%w: the end of an operation needs a claim with an operation, an owner and a token",
			ErrInvalid)
	}

	return nil
}

func (e *OperationEnd) validateKind() error {
	if e.Kind != EndComplete && e.Kind != EndFail && e.Kind != EndRelease {
		return fmt.Errorf("%w: unknown end %q of operation %s", ErrInvalid, e.Kind, e.Claim.Operation)
	}

	return nil
}

// validateDelay returns ErrInvalid for a delay that is out of its bounds, or that the end
// cannot have. The store applies one rule to the operation: of a delay and an Avoid, one
// would get lost.
func (e *OperationEnd) validateDelay() error {
	if e.Delay < 0 || e.Delay > MaxPostpone || e.Kind != EndRelease || e.Refusal != "" || e.Avoid != nil ||
		e.NoPush != "" {
		return fmt.Errorf("%w: the end %q of operation %s cannot have a delay of %s", ErrInvalid, e.Kind,
			e.Claim.Operation, e.Delay)
	}

	return nil
}

// validateAvoid returns ErrInvalid for an Avoid that is not valid, or that is on
// another end than a refused release.
func (e *OperationEnd) validateAvoid() error {
	if e.Kind != EndRelease || e.Refusal == "" {
		return fmt.Errorf("%w: only a refused release can leave operation %s to another runner", ErrInvalid,
			e.Claim.Operation)
	}

	if err := e.Avoid.Validate(); err != nil {
		return fmt.Errorf("%w: the runners that operation %s avoids: %w", ErrInvalid, e.Claim.Operation, err)
	}

	return nil
}

// ValidateClaim returns ErrInvalid for a change that carries a claim on
// another event than EventClaim, or a claim that names no operation, no owner
// or no token. A change with no claim is valid.
func (c *Change) ValidateClaim() error {
	switch {
	case c.Claim == nil:
		return nil
	case c.Event != EventClaim:
		return fmt.Errorf("%w: event %s cannot carry a claim", ErrInvalid, c.Event)
	case c.Claim.Operation == "" || c.Claim.Owner == "" || c.Claim.Token <= 0:
		return fmt.Errorf("%w: the claim of an event needs an operation, an owner and a token", ErrInvalid)
	default:
		return nil
	}
}

// SetsReason reports whether the store replaces the reason of the job with c.Reason when
// c moves the job to the state to, with the phase current of phases. An end records why
// the job ended, a replan why it plans again, and a wait for the next try why it waits.
// The claim or the hold of a phase that changes resources then clears the text of that
// wait. Dispatch already clears the replan reason through SetsReason.
func (c *Change) SetsReason(to State, phases []Phase, current int) bool {
	if to.Terminal() || c.Event == EventReplan || c.Event == EventDefer {
		return true
	}

	stops := c.Event == EventClaim || c.Event == EventHold

	return stops && current >= 0 && current < len(phases) && phases[current].Kind.Changes()
}

// ValidateDefer returns ErrInvalid for an EventDefer on j that does not say why the
// phase waits, or whose end does not give the operation back after a pause. Without
// the pause, the next poll takes the same operation again and no other job of the
// pool runs. It also refuses a phase whose change began.
//
// Defense in depth: the claimer fails a phase that began a change and never lets it
// wait. This check stays so that a new caller of the store cannot repeat a change, and
// it does not rely on the claimer.
func (c *Change) ValidateDefer(j *Job) error {
	if j.Current < 0 || j.Current >= len(j.Phases) || !j.Phases[j.Current].Kind.Changes() ||
		j.CurrentPhaseChangeBegan() {
		return fmt.Errorf("%w: job %s has no phase that can wait for its change", ErrInvalid, j.ID)
	}

	if c.Reason == "" || c.End == nil || c.End.Kind != EndFail || c.End.Refusal != "" || c.End.Failure.Final ||
		c.End.Failure.RetryAfter <= 0 {
		return fmt.Errorf("%w: event %s needs a reason and an end with a pause", ErrInvalid, EventDefer)
	}

	return nil
}

// AllowsEnd reports whether ev can carry Change.End: the events that end or
// give back a claimed phase.
func AllowsEnd(ev Event) bool {
	switch ev { //nolint:exhaustive // Every other event ends no claim.
	case EventRelease, EventHeld, EventHold, EventDefer, EventBlocked, EventPhaseFailed, EventPhaseDone,
		EventLastPhaseDone, EventDelivered:
		return true
	default:
		return false
	}
}

// Filter selects jobs for List. A zero field matches every job. Limit 0
// takes the default page size of the adapter.
type Filter struct {
	Namespace namespace.Name
	// Unit selects the jobs of one unit, by its stable unit ID.
	UnitID string
	States []State
	Limit  int
	// After is the ID of the last row of the page before, as Page.After
	// gives it. The ID may name a damaged row.
	After ID
	// StateChangedBefore selects the jobs whose state last changed before this
	// time. The zero time selects every job.
	StateChangedBefore time.Time
	// StateChangedAfter selects the jobs whose state last changed after this
	// time. The zero time selects every job.
	StateChangedAfter time.Time
}

// DamagedRow is one stored job row that Store.List or Store.Orphans read and
// could not decode: the body is not JSON, or it holds a value that this
// version of the server does not know. The row stays in the store.
type DamagedRow struct {
	// ID is the job ID of the row.
	ID ID
	// UnitID is the stable ID of the unit of the row, from its unit_id
	// column. It never comes from the body: the body did not decode.
	UnitID string
	// Reason names the kind of the damage, for example "the body is not
	// JSON". It never holds a value that the body stored.
	Reason string
	// State is the state of the row, from its state column. It never comes
	// from the body: the body did not decode.
	State State
	// Version is the version of the row, from its version column.
	Version int64
}

// DamagedCancel is what Store.CancelDamaged stored for a damaged row. It holds
// the values that the cancel answer needs and that the row columns keep, as
// the body did not decode.
type DamagedCancel struct {
	// Version is the version that the cancel stored for the row.
	Version int64
	// CreatedAt is the creation time of the row, from its created column.
	CreatedAt time.Time
	// ChangedAt is the time of the cancel: the update time of the row and the
	// time of its last state change.
	ChangedAt time.Time
}

// Page is one page of Store.List: the jobs that decoded, the damaged rows
// that did not, and the cursor of the next page.
type Page struct {
	// Jobs holds the jobs of the page that decoded, newest first.
	Jobs []Job
	// Damaged holds one entry for each row of the page that did not decode,
	// newest first. A damaged row is not in Jobs.
	Damaged []DamagedRow
	// After is the ID of the last row of the page, whether it decoded or
	// not, and it is empty when the page reached the end of the list. A
	// caller gives it as Filter.After for the next page, so a damaged row
	// never hides the rows behind it.
	After ID
}

// StartDenier records a start that the server refused. Each SQL store adapter
// implements it beside Store and runs its cases in package jobtest. For a
// Store that does not implement it, the service still refuses the start, and
// its error says that no denial entry exists.
type StartDenier interface {
	// DenyStart appends e, the entry of a start that the server refused, in
	// one fenced transaction. It changes nothing else. It returns
	// namespace.ErrFenced for a stale fence, and ErrInvalid for an entry
	// whose outcome is not denied, or that fails audit.Entry.Validate, or
	// that names another namespace than the fence. An error stores nothing.
	DenyStart(ctx context.Context, fence namespace.Fence, e audit.Entry) error
}

// defaultStore persists approval defaults at reconcile time.
type defaultStore interface {
	// RequireDefaults adds or raises the approval defaults of the queued
	// phase and moves the job to awaiting-approval with one audit entry.
	// It returns ErrConflict for a stale job, ErrNotFound outside the fence
	// and ErrInvalid for an incompatible gate or no increase.
	RequireDefaults(ctx context.Context, expected *Job, defaults []Gate, fence namespace.Fence, e audit.Entry) error
	// Hold keeps the queued job at the wait h and appends e, the denied entry of
	// the refused dispatch, in one transaction. It changes no gate and no
	// approval. It returns ErrConflict for a stale job or a job that is not
	// queued, ErrNotFound outside the fence, and ErrInvalid for a wait that is
	// not valid (WaitHold.Validate) or an entry that is not a denied entry of
	// the job.
	Hold(ctx context.Context, expected *Job, h WaitHold, fence namespace.Fence, e audit.Entry) error
}

// planDecisionStore persists the decision of the gates for a stored plan.
type planDecisionStore interface {
	// DecidePlan stores d as the decision of the queued apply phase and appends
	// e in one transaction. It sets d.At and clears the wait reason, and it does
	// not change the state. The outcome of e is success for an allow, else denied.
	// It returns ErrConflict for a stale job or a job that is not queued,
	// ErrNotFound outside the fence, and ErrInvalid for the errors of
	// QueuedPlanDecision and for an entry that does not describe d. It returns
	// ErrUnitGone when the unit is not in the inventory, and ErrPlanStale when
	// the plan read another state version than the current one or was redacted.
	DecidePlan(ctx context.Context, expected *Job, d PlanDecision, fence namespace.Fence, e audit.Entry) error
	// HoldPlan works as Hold, with the wait reason WaitPlanGates and the holder h.
	// It writes nothing when that is no news for the job (Job.HoldPlan). It
	// returns ErrInvalid for an unknown holder, and ErrUnitGone and ErrPlanStale as
	// DecidePlan does.
	HoldPlan(ctx context.Context, expected *Job, h PlanHolder, fence namespace.Fence, e audit.Entry) error
	// StartPlan stores the start of a person in the decision of the queued apply
	// phase, sets start.At, clears the wait and appends the success entry e, in
	// one transaction. It returns the errors of QueuedPlanStart, ErrConflict for a
	// stale job, ErrNotFound outside the fence, ErrInvalid for an incomplete start
	// or an entry that does not describe it, and ErrUnitGone and ErrPlanStale as
	// DecidePlan does. As the last step of the transaction it finishes the
	// idempotency.Completion of ctx, with the stored Job as the result.
	StartPlan(ctx context.Context, expected *Job, start PlanStart, fence namespace.Fence, e audit.Entry) error
}

// StartStore stores the job of a start, and finds the job of a retry.
type StartStore interface {
	Lookup

	// Create persists j as queued with its wait reason j.Wait, with e, and
	// returns it. When dispatch is not nil, the job starts dispatched and
	// the store starts the durable operation in the same transaction, with
	// the checks of a dispatch in Apply: ErrLocked, ErrUnitGone, ErrUnitBusy
	// and ErrFrozen, and ErrTransition for a gate that is not open. Such an error
	// stores nothing. Service.Start then calls
	// Create again with no dispatch and j.Wait set to WaitLocked for
	// ErrLocked or WaitUnitBusy for ErrUnitBusy, and the reconcile schedule
	// dispatches the job when the unit is free. A create with no dispatch
	// stores the job whatever manual lock covers the unit: the lock stops
	// the dispatch, not the queue. A second create with the
	// key of j returns the first job and created false, when the stable ID of
	// the starter and the spec are equal, or for a job with edits when
	// SameEditStart is true. A key names
	// its job for 24 hours from the creation of that job: a later create with
	// the same key stores a new job. It returns
	// ErrKeyConflict when the key names a live job with another spec, and
	// a *LimitError, which wraps ErrLimit, when the unit has MaxOpenPerUnit
	// jobs that are not terminal, or the namespace MaxOpenPerNamespace. When
	// both are full, it names the unit. It returns
	// ErrInvalid with ErrUnitOutsideFence when the unit ID names no live unit
	// of the namespace of fence. When the store cannot read the unit, the error
	// also matches ErrCheckUnavailable and holds no text of the driver.
	Create(ctx context.Context, j Job, dispatch *durable.StartRequest, fence namespace.Fence,
		e []audit.Entry) (stored Job, created bool, err error)
	// CreateWithSource is Store.Create for a job whose code the server fetches.
	// In the transaction of the job it links the job to the live source
	// snapshot of its connection, repository, commit and filter, and starts
	// the fetch of a snapshot that it had to make. When the key of the job names a
	// job already, it links nothing and starts no fetch. It returns ErrInvalid
	// when the location has no connection, no repository or no full commit ID,
	// and ErrSourceUnavailable when other writes kept it from a live snapshot.
	// On every error it stores nothing: no job, no snapshot, no link and no
	// operation. It does not change w.
	CreateWithSource(ctx context.Context, w *SourceWrite) (stored Job, created bool, err error)
}

// Store is the persistence port for jobs. Each SQL store adapter implements
// it in its own SQL and runs the conformance suite in package jobtest.
//
// A job is data of its namespace: the backup of the namespace holds it, and
// every write checks fence and appends its audit entries in its
// transaction. The durable operations of its phases are control data, which
// a restore keeps. The reconcile schedule (Reconciler) applies
// AfterOperationEnded to each job that Orphans returns, expires the jobs past
// a timeout (Filter.StateChangedBefore) and dispatches the queued jobs. A phase
// that changes resources never dispatches again on its own.
//
// One change at a time on a unit: a SQL adapter holds the rule with a
// partial unique index on the unit ID of the jobs table, over the rows
// whose state holds the unit (State.HoldsUnit) and whose current phase
// changes (PhaseKind.Changes). A second dispatch then fails on the index in
// its own transaction, and the adapter returns ErrUnitBusy.
//
// Every method that writes returns namespace.ErrFenced for a stale fence,
// and changes nothing on an error: its audit entries roll back with it.
type Store interface {
	StartStore
	ResultStore

	// Get returns the job id, or ErrNotFound. It returns an error that wraps
	// ErrDamaged for a row whose body does not decode.
	Get(ctx context.Context, id ID) (Job, error)
	// List returns the jobs that f selects, newest first, in a Page. A row
	// that does not decode is in Page.Damaged, with its job ID, its unit ID
	// and the kind of the damage, and is not in Page.Jobs: one damaged row
	// never hides the jobs of a page, and Page.After continues behind it. A
	// batch reader skips a damaged row: the server never dispatches, expires
	// or closes it.
	List(ctx context.Context, f Filter) (Page, error)
	// CancelDamaged ends the job id as failed, with e, and
	// reads no body. The state is not canceled, because that state says that
	// nothing changed: a row that a reader cannot decode can still be
	// canceled by its ID, and a damaged row is not dispatched, expired or
	// closed by any reader. It returns ErrNotFound for an unknown job and
	// for a job of another namespace, ErrInvalid for a row that is not
	// damaged, ErrFinished for a job that already ended, and the error of a
	// stale fence. The row keeps the rest of its columns and its body. A
	// caller uses it only for a row that List or Orphans reported as
	// damaged: a job whose body decodes is canceled through Apply with
	// EventCancel, which also ends its operation. It returns the version
	// and the times that the cancel stored for the row.
	CancelDamaged(ctx context.Context, id ID, fence namespace.Fence, e []audit.Entry) (DamagedCancel, error)
	// GetDamaged returns the damaged row id and the namespace of its row,
	// and reads no body: a caller that Get answered with ErrDamaged uses it
	// to find the unit of the row, so that it can check the rights of a
	// person before CancelDamaged. It returns ErrNotFound for an unknown
	// job, and ErrInvalid for a row that decodes.
	GetDamaged(ctx context.Context, id ID) (DamagedRow, namespace.Name, error)
	// Apply makes c with Job.Next, and appends e, in one transaction. It returns
	// ErrNotFound for an unknown job, ErrConflict when the job is not at
	// c.Version, and the error of Job.Next for an event that the state does not
	// allow. It checks these rules in the transaction of the change:
	//   - An approval of a destroy needs an MFA proof with no agent. The
	//     proof must not be after the approval or the database clock, and
	//     its age on that clock must not exceed ConfirmFreshness. A missing,
	//     unknown or expired proof returns ErrAuthStale. A rejection needs
	//     no proof.
	//   - EventDispatch of any phase, also a plan phase: ErrLocked while a
	//     manual lock covers the unit (its own lock, the lock of its
	//     collection now, or the lock of its namespace). Break-glass does not
	//     pass it. ErrUnitGone when the inventory holds no unit with the unit
	//     ID of the job: no lock can be read, so the dispatch fails closed,
	//     and the job stays queued. The adapter reads the lock in the
	//     transaction of the change, with the same coverage as
	//     manuallock.Store.CoveringLock. A SQL adapter under READ COMMITTED
	//     reads the lock in a statement that runs after the transaction holds
	//     the namespace row FOR UPDATE. The
	//     append of the audit entry takes that row in every fenced audited
	//     change, and so do PutLock and this change. A manual lock that
	//     committed before is then seen, and a PutLock that starts later waits
	//     for the dispatch. A read before the row is held can miss a lock that
	//     commits before the dispatch does. A higher isolation level does not
	//     replace this order: the lock write does not read the job tables, so
	//     the database finds no conflict. An adapter needs a test that
	//     dispatches and locks in parallel. The job
	//     stays queued and keeps its queue timeout: EventExpire still
	//     ends it. Only a dispatch and a claim are refused for a lock, so a phase that
	//     runs when the lock arrives claims, writes and ends as before.
	//   - EventApproved and EventDispatch of a phase with gates: ErrTransition
	//     when the stored approvals, with the one of c, do not open every
	//     gate. The store reads the setting freshAuthEnabled in the same
	//     transaction. It applies no approver policy: the caller does.
	//   - EventDispatch of a phase that changes resources: ErrUnitBusy when
	//     another job holds the unit, and ErrFrozen when a freeze of the
	//     namespace is active and the job has no break-glass.
	//   - EventDispatch of an apply phase after a plan phase: the error of
	//     CheckPlan with the plan of that phase, the binding of each
	//     approval of the apply phase, the current state version of the
	//     unit and c.PlanNotBefore. A plan phase that stored no plan is
	//     ErrPlanStale too. ErrPlanStale leaves the job queued, and the
	//     caller applies EventReplan. Then the error of CheckPlanDecision:
	//     ErrPlanUndecided, ErrPlanDenied or ErrPlanHeld.
	//   - EventClaim of an apply phase after a plan phase: the error of
	//     CheckPlanDecision, also for a job that is already dispatched.
	//   - EventClaim of a plan phase: it sets Phase.StateVersion to the
	//     current state version of the unit, at each claim. It also clears
	//     the plan of an earlier claim of the phase, which a takeover or a
	//     release left. That plan stays as after EventReplan.
	//   - EventClaim of a phase that changes resources: ErrLocked, ErrUnitGone
	//     and ErrFrozen, with the rules of its EventDispatch. A freeze or a
	//     lock can start between the dispatch and the claim. The caller then
	//     applies EventHold, or EventPhaseFailed after ErrUnitGone. The claim
	//     of a plan phase meets none of them, and so does the claim of a
	//     deliver phase that began its commit.
	//   - EventClaim of an apply phase of an OpenTofu workspace: the store claims
	//     the whole workspace for the job in the same transaction, for the plan
	//     of the plan phase before it and the state version that the plan read.
	//     It is a UnitHeldError while another holder has a live claim or the lock
	//     of the workspace, and ErrPlanStale, as in EventDispatch, for another
	//     current state version. It is ErrStateEncryptionUnknown while the store does
	//     not know whether the client encrypted the current state. The caller applies
	//     EventBlocked after UnitHeld, EventHold after ErrPlanStale, and after
	//     ErrStateEncryptionUnknown it reads the state and claims again. When it
	//     cannot read the state now, it applies EventDefer. A takeover keeps the
	//     claim.
	//   - EventClaim and EventHold of a phase that changes resources replace the
	//     reason of the job with c.Reason, so the text of an EventDefer goes away.
	//   - EventDefer of a phase that changes resources, with c.Reason and with
	//     c.End of the kind EndFail that is not final and has a pause: the phase
	//     stays dispatched, and its operation runs again after the pause. It is
	//     ErrInvalid for another phase or end, and when a claim of the phase
	//     began a change.
	//   - EventHold of a phase that changes resources, with c.End of the kind
	//     EndComplete: it counts the claim, keeps its token in
	//     Phase.HeldToken and clears the operation of the phase, so that the
	//     phase dispatches again. The approvals stay. It is ErrInvalid for
	//     another phase, with no end, and when a claim of the phase began a
	//     change.
	//   - EventReplan: Current moves back to the plan phase before it, and
	//     the plan and the refusals of that phase, and the approvals and the
	//     plan decision of the next phase, are cleared. The old plan stays as a
	//     history item until its retention ends. The phase keeps the record
	//     of the old attempt in Phase.Earlier. The next EventDispatch of the
	//     plan phase starts its ended operation again, and the claim token
	//     goes on, so no claim of the run before is live and no step record
	//     is replaced.
	//     The dispatch of another phase that had a claim is ErrInvalid,
	//     unless EventHold stopped its last claim. Its operation then runs
	//     again only when no later claim took it.
	//   - c.End: it ends the durable operation of c.End.Claim in the same
	//     transaction, with the rules of durable.Store.Complete, Fail or
	//     Release, and checks the token of the claim and its expiry on the
	//     clock of the store. The job must be at the phase whose operation
	//     the claim names. An error of the end (durable.ErrClaimLost, with
	//     ErrClaimLost) or of the event changes nothing: the operation and the
	//     job both stay as they were. So a holder that lost its claim to a
	//     takeover changes neither the operation nor the job, and nobody can
	//     see the end without the event. c.End on another event is
	//     ErrInvalid.
	//   - EventClaim with c.Claim: it checks the claim in the same transaction,
	//     before it applies the event (see Change.Claim). A claim that is not
	//     live is ErrClaimLost, with durable.ErrClaimLost.
	//   - EventClaim of a dispatched phase: ErrStarterClassified when the
	//     starter of the job (Job.StartedByID) has a classification as a
	//     service principal. The adapter reads it in the transaction of the
	//     change. A takeover of a running phase is not refused.
	//   - EventCancel of a job with a live durable operation: it applies
	//     durable.Store.Cancel to the operation. A dispatched job whose earlier
	//     claim began a change ends failed (Job.Next).
	//   - EventMerged and EventDelivered: when the last final state version
	//     of the unit closes the job (Job.ClosedBy), it also applies
	//     EventStateObserved with that version, sets the Verification to
	//     pending and starts the operation of KindVerify. So a merge that
	//     the review watcher sees after the state version, or a commit that
	//     a takeover finds by its trailer after the state version, still
	//     closes the job.
	//   - EventDelivered of a review request that stays in awaiting-state:
	//     it starts the operation of KindReviewWatch.
	//   - Each event that ends a job for which Job.NeedsAbandon is true: it
	//     starts the operation of KindAbandon.
	Apply(ctx context.Context, c Change, fence namespace.Fence, e []audit.Entry) (Job, error)
	// Orphans returns at most limit jobs that are dispatched, running or
	// canceling, but whose durable operation does not exist or ended with
	// no Finish. A row that does not decode is in the damaged result, with
	// its job ID, its unit ID and the kind of the damage, and is not in the
	// jobs. A restore makes the first kind. A durable failure at the
	// limit of expired claims makes the second. A claim that expires during
	// a cancel does not: the claimer takes such an operation and ends the
	// phase (durable.ClaimRequest.TakeCanceled). The claimer never leaves a
	// job with an operation that ended and no event, because it ends the
	// operation and applies the event in one transaction (Change.End). The reconcile schedule
	// (Reconciler) applies the event of AfterOperationEnded to each job that
	// this method returns: a change that began fails the job,
	// and a canceling job with no change ends canceled.
	Orphans(ctx context.Context, limit int) ([]Orphan, []DamagedRow, error)
}

// FinalVersion is the last final state version of one unit, as the state
// write of the unit recorded it.
type FinalVersion struct {
	UnitID    string
	VersionID string
	Commit    string
	Job       ID
	At        time.Time
}

// FinalVersionReader reads the last final state version of a unit. It is a
// separate port, so that other implementations of Store stay valid, as for
// FreezeStore.
type FinalVersionReader interface {
	// FinalVersion returns the last final state version of the unit unitID
	// in ns. It returns false and no error when the store recorded no final
	// version for the unit in ns. It returns an error that wraps ErrInvalid
	// for an empty ns or an empty unitID. It changes nothing.
	FinalVersion(ctx context.Context, ns namespace.Name, unitID string) (FinalVersion, bool, error)
}

// Orphan is a job that Store.Orphans returns. Missing is true when the
// operation of its current phase does not exist, and false when it ended.
type Orphan struct {
	Job     Job
	Missing bool
}

// StartRequest is what a caller gives to start a job. The REST API and
// every feature of the server that starts a job use it, through Service.
type StartRequest struct {
	// Unit is the unit reference.
	Unit      identity.Object
	Operation Operation
	// Purpose is empty, or PurposeDriftCheck for a drift check. A drift check
	// has the operation refresh and the one phase plan, and needs the action
	// of a plan on the unit.
	Purpose Purpose
	// Executor is empty to take the executor that the unit settings name.
	Executor ExecutorKind
	// Location is empty to take the code location of the unit. Revision may
	// stay empty: the server resolves the head of the ref at start.
	Location Location
	// Pool is empty to take the pool of the unit settings. It must be a
	// pool of the namespace of the unit. A request has no steps: the server
	// takes them from the settings of the unit, its blueprint or its tool,
	// and only unit:define-steps changes those.
	Pool string
	// RequiredLabels is optional. It holds the labels that a runner must hold
	// to claim a phase of the job (Spec.WithRequiredLabels). The caller sets
	// each label explicitly: the server sets no default label, and a nil or
	// empty map requires no label. ValidateRequiredLabels gives the syntax.
	RequiredLabels map[string]string
	// Edits and Delivery are for a write-back job.
	Edits    []FileEdit
	Delivery Delivery
	// Source tells where the start came from. Empty takes SourceAgent for an
	// agent and SourceAPI for any other actor. Only a feature of the server
	// sets it: the REST API always starts a job with SourceAPI. A source
	// kind that is not in SourceKinds fails with ErrInvalid.
	Source SourceKind
	// IdempotencyKey makes a retry of the start safe: two starts with one key
	// and one spec by one principal give one job. Empty makes a new job each
	// time.
	IdempotencyKey string
	// Reason is the text that the caller gives for the change. The audit
	// entry of the start holds it.
	Reason string
	// BreakGlass starts the job through an active freeze. It needs the
	// break-glass action on the namespace, and a person: an agent cannot
	// ask for it.
	BreakGlass *BreakGlass
	// Trigger names the run trigger that starts the job. Only a feature of the
	// server sets it: the REST API of jobs never does. The job keeps it.
	// The generic start methods accept only a manual fire. The reference
	// alone cannot authorize an automatic start or select its service.
	Trigger *TriggerRef
	// Channel is where the request came from, for the audit entry.
	Channel audit.Channel
	// SourceIP, UserAgent and RequestID describe the request for the audit
	// entry. They are empty for a start that no request made. The service
	// holds them as given: the caller bounds them.
	SourceIP  string
	UserAgent string
	RequestID string
}

// Service is what a caller uses to start and drive a job. The REST API
// adapter and every feature of the server that starts a job call it. Dusty
// runs in the server, as an agent loop on durable operations, and calls it
// directly with an Actor that names the user who asked and the agent. The
// actions of the user decide. The service checks the actions, the freezes
// and the policy, writes the audit entries, and calls the Executor and the
// Store.
//
// Every method that takes a job ID returns ErrNotFound when the principal
// of a lacks job:read on the unit of the job, so that a caller cannot
// learn that the job exists. With job:read, a missing action of the
// operation (see StartRequirements) returns an error that wraps
// identity.ErrDenied.
type Service interface {
	// Start checks req, decides, and creates the job. For an agent, it
	// applies CheckAgent with the switches of the server, the namespace and
	// the user, and adds the confirmation gates of WithConfirmations to the
	// gates of PolicyGates. When the
	// first phase has no gate, it creates the job with a dispatch. When that
	// create fails with ErrUnitBusy, it creates the job again with no
	// dispatch, queued with WaitUnitBusy, and returns it with no error. For
	// ErrLocked it does the same with WaitLocked, also for a job with
	// break-glass, and for a plan phase. It
	// returns ErrInvalid for a request that is not valid, ErrUnsupported
	// for an operation that the executor cannot do, ErrPolicyDenied with
	// the reason of the policy, ErrFrozen when a freeze is active and req
	// has no break-glass, ErrAgentDenied for a break-glass that an agent
	// asks for and for a start that the agent mode does not allow, ErrLimit
	// above a limit of open jobs, and ErrKeyConflict for a key that names
	// another spec. The job may stay queued with a wait reason, or wait for
	// approval.
	Start(ctx context.Context, a Actor, req StartRequest) (Job, error)
	// Get returns the job id, or ErrNotFound.
	Get(ctx context.Context, a Actor, id ID) (Job, error)
	// Cancel asks to stop the job id. A job with no executor ends canceled
	// at once. A running job goes to canceling, and its executor stops at
	// its next write. A second cancel changes nothing. It returns the error
	// of CheckCancel: ErrFinished for a job that already ended, and
	// ErrDelivered for a write-back job whose change is in git for good.
	Cancel(ctx context.Context, a Actor, id ID, reason string) (Job, error)
	// Approve records the verdict of a on the gate of the current phase.
	// plan is the binding of the plans that the approver saw. It returns
	// ErrTransition when the job does not wait for approval,
	// ErrAgentDenied for an approval that an agent records (an agent can
	// record a rejection), ErrSelfApproval for an approval by the starter
	// that the gate does not allow, also when the starter used an agent,
	// ErrPlanChanged when plan is not the binding of the stored plans,
	// ErrPlanStale for plans older than the maximum plan age, and
	// ErrFinished for a job that ended.
	//
	// Approve records verdicts for the gates of type GateApproval. A
	// confirmation goes through Confirm.
	//
	// It returns ErrNotFound for a job that the principal cannot read, a
	// *DeniedError for a principal that cannot approve on the unit (also when
	// the authorizer fails), ErrInvalid for a verdict or a comment that is not
	// valid, and ErrAuthStale for the approval of a destroy with no fresh MFA
	// step. The first approvals keep the job in awaiting-approval
	// (EventApprovalRecorded). The approval that opens every gate moves it to
	// queued (EventApproved), and a rejection ends it rejected. Each verdict
	// and its audit entry commit together.
	Approve(ctx context.Context, a Actor, id ID, v Verdict, plan PlanBinding, comment string) (Job, error)
	// Confirm records the verdict of the person who asked the agent, on the
	// confirmation gate of the current phase. It needs the start action of
	// the job on its unit, not job:approve. The request must come from the
	// person, with no agent, and with a fresh authentication of the kind
	// a.ConfirmAuth: a new MFA step, or a new authentication at the SSO
	// provider with ConfirmFreshness as its maximum age. It records
	// a.ConfirmAuth in Approval.Auth and a.AuthAt in Approval.AuthAt. It
	// returns ErrTransition when the job does not wait for a confirmation,
	// ErrAgentDenied for an agent, ErrNotRequester for a principal that is
	// not Job.StartedBy, ErrAuthStale when the fresh authentication is
	// missing or older than ConfirmFreshness, ErrPlanChanged and
	// ErrPlanStale as Approve does, and ErrFinished for a job that ended. A
	// rejection ends the job rejected. A rejection needs the state checks,
	// no agent and the requester; it needs no fresh authentication and no
	// plan binding.
	Confirm(ctx context.Context, a Actor, id ID, v Verdict, plan PlanBinding) (Job, error)
	// StartAfterWarn records that a person starts the apply of the job id after
	// the gates gave the warn of the decision record. It needs the start action of
	// the job on its unit. It returns ErrPersonNeeded for a service, an agent, a job
	// token and a CI token, ErrPlanChanged when the job has another decision,
	// ErrPlanStale for a plan that is no longer current, ErrTransition for a job
	// that does not wait for this start, and ErrFinished for a job that ended.
	// The approvals of the job still hold.
	StartAfterWarn(ctx context.Context, a Actor, id ID, record gate.RecordID) (Job, error)
	// RedactLog replaces each match of subs in the log version with the ID
	// version, of the job id, writes the result as the next version with
	// ArtifactStore.ReplaceLog, and then redacts version through
	// history.Redactor, with history.CauseRequest and reason as the reason
	// of the redaction. It needs the action unit:redact on the unit. It
	// returns the new version, history.ErrInProgress for a log that is not
	// closed, history.ErrRedacted for a version that is redacted already,
	// the error of history.ValidateReason for a bad reason, and ErrInvalid
	// for no substitution or an empty match. When an earlier RedactLog of
	// version wrote the next version and its redaction of version failed, a
	// retry fails closed with ErrConflict and no write: the step record keeps
	// the current version only, so this version cannot find version to
	// redact it, and version still holds the text. The audit entry never holds the text of
	// subs.
	//
	// This version finds version in the step records of the job, so a
	// version that is not one of them is ErrNotFound. It returns
	// ErrUnsupported when the server has no ArtifactStore.
	RedactLog(ctx context.Context, a Actor, id ID, req RedactRequest) (LogRef, error)
}

// RedactRequest is the request of Service.RedactLog.
type RedactRequest struct {
	// Version is the ID of the log version to redact.
	Version string
	// Substitutions are the texts to replace. The server never keeps them.
	Substitutions []Substitution
	// Reason is the reason of the redaction, for the audit entry and the
	// history model.
	Reason string
}

// ResultStore records what a durable operation found after the end of a job. The
// writes change no state and store no event.
type ResultStore interface {
	// SetVerification records the result of the verify operation of the
	// closed job id, with e. It returns ErrNotFound for an unknown job,
	// ErrInvalid for a job with no closing state version or for a result that
	// VerificationResult.Validate refuses, and ErrConflict for a job with a different
	// result. It changes nothing when the job has r already.
	SetVerification(ctx context.Context, id ID, r VerificationResult, fence namespace.Fence, e []audit.Entry) error
	// SetCleanup records c as the result of the abandon operation of the job
	// id, with e and the time of the store. It returns ErrNotFound for an
	// unknown job, and ErrInvalid for a cleanup that fails Validate, for a job
	// with no intent and for a job for which Job.NeedsAbandon is false. It
	// changes nothing, and stores no entry, when the job has this result
	// already.
	SetCleanup(ctx context.Context, id ID, c Cleanup, fence namespace.Fence, e []audit.Entry) error
}

// Lookup reads one job.
type Lookup interface {
	// Get returns the job id, or ErrNotFound. It returns an error that wraps
	// ErrDamaged for a row whose body does not decode.
	Get(ctx context.Context, id ID) (Job, error)
	// JobOfKey returns the job of the namespace ns that the stored key names
	// (Job.IdempotencyKey), and false when the key is empty, names no job, or
	// names a job that is older than the retention of keys. It changes nothing.
	JobOfKey(ctx context.Context, ns namespace.Name, key string) (Job, bool, error)
}
