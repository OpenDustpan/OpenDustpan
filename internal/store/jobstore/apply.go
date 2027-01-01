package jobstore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Apply implements job.Store.
func (s *Store) Apply(ctx context.Context, c job.Change, fence namespace.Fence, e []audit.Entry) (job.Job, error) {
	if err := checkEntries(e, fence); err != nil {
		return job.Job{}, err
	}

	if err := c.ValidateEnd(); err != nil {
		return job.Job{}, err
	}

	if err := c.ValidateClaim(); err != nil {
		return job.Job{}, err
	}

	var out job.Job

	err := s.run.Write(ctx, fence, func(tx Tx) error {
		// The setting is read in the transaction of the write, so that the
		// approval decides with the value that the write commits with.
		req := applyRequest{change: &c, fence: fence, by: actorOf(e), readFresh: s.readFresh}

		next, err := applyIn(ctx, tx, req)
		if err != nil {
			return err
		}

		if err := tx.AppendAudit(ctx, e); err != nil {
			return err
		}

		out = next

		return nil
	})

	return out, err
}

// applyRequest is one change of a job of the namespace of fence. by is the subject
// that caused it, or empty for the server. readFresh tells whether the
// installation requires a fresh step.
type applyRequest struct {
	change    *job.Change
	fence     namespace.Fence
	by        string
	readFresh freshFunc
}

// applyIn makes the change of req in the transaction tx, and returns the job
// after it. The job must belong to the namespace of the fence of req. applyIn calls
// readFresh only for a change whose rules use the answer (see rulesFor).
func applyIn(ctx context.Context, tx Tx, req applyRequest) (job.Job, error) {
	c := req.change

	cur, err := loadJob(ctx, tx, c.Job, req.fence.Namespace)
	if err != nil {
		return job.Job{}, err
	}

	if cur.Version != c.Version {
		return job.Job{}, job.ErrConflict
	}

	to, err := cur.Next(c.Event)
	if err != nil {
		return job.Job{}, err
	}

	rules, err := rulesFor(ctx, tx, &cur, c, req.readFresh)
	if err != nil {
		return job.Job{}, err
	}

	// The write moves the update time of the row even when the clock of the
	// database did not move since the last write. The clock time stays the
	// time of the phase records, of the state change and of the freeze
	// check: a reader compares those with the clock.
	updated := nextUpdateAt(rules.now, cur.UpdatedAt)

	next := cloneJob(&cur)

	if err := changeIn(ctx, tx, &next, c, rules); err != nil {
		return job.Job{}, err
	}

	settle(&next, to, c, cur.Version, updated)

	if err := effects(ctx, tx, &applied{cur: &cur, next: &next, req: req}, rules.now); err != nil {
		return job.Job{}, err
	}

	t := transition{from: cur.State, next: &next, at: rules.now, by: req.by}
	if err := updateAndNotify(ctx, tx, t, cur.Version); err != nil {
		return job.Job{}, err
	}

	return next, nil
}

// startsTimeout reports whether the event ev, which moved cur to next, starts the
// timeout of the state of next. A merge starts the timeout of the state version
// again.
func startsTimeout(cur, next *job.Job, ev job.Event) bool {
	return next.State != cur.State || ev == job.EventMerged
}

// applied is a change of a job from cur to next.
type applied struct {
	cur, next *job.Job
	req       applyRequest
}

// effects makes the writes that belong to the change a, besides the row of
// the job, in the transaction tx.
func effects(ctx context.Context, tx Tx, a *applied, now time.Time) error {
	cur, next, c := a.cur, a.next, a.req.change

	if err := checkStarter(ctx, tx, cur, c); err != nil {
		return err
	}

	return moveEffects(ctx, tx, move{cur: cur, next: next, event: c.Event, end: c.End, at: now}, func() error {
		if err := closeLate(ctx, tx, next, c.Event, now); err != nil {
			return err
		}

		if err := endOperation(ctx, tx, cur, c); err != nil {
			return err
		}

		t := transition{from: cur.State, next: next, at: now, by: a.req.by}
		if err := takePhase(ctx, tx, cur, t, a.req); err != nil {
			return err
		}

		if err := cancelPhase(ctx, tx, cur, c.Event); err != nil {
			return err
		}

		if err := settleHold(ctx, tx, a, now); err != nil {
			return err
		}

		return recordHoldResult(ctx, tx, a)
	})
}

// moveTx is the part of a transaction that moveEffects needs.
type moveTx interface {
	CloseTx
	// AppendAudit appends the entries to the audit chain of the namespace.
	AppendAudit(ctx context.Context, e []audit.Entry) error
}

// move is a move of a job from cur to next at the time at. event is the event
// that caused it, or empty for the end of a job by a restore. end is the end of the
// operation of the phase, or nil.
type move struct {
	cur, next *job.Job
	event     job.Event
	end       *job.OperationEnd
	at        time.Time
}

// moveEffects makes the writes that each move of a job needs, whatever caused
// it, besides the row of the job. A change of the job and a restore that ends it
// both use it, so a new step here applies to both. operations settles the
// operations of the phases in the way of the caller, and can still change the
// state of the job.
func moveEffects(ctx context.Context, tx moveTx, m move, operations func() error) error {
	if err := endProxyLogs(ctx, tx, &phaseEnd{cur: m.cur, next: m.next, op: m.end, now: m.at}); err != nil {
		return err
	}

	if err := operations(); err != nil {
		return err
	}

	// operations can end the job, so the time comes after it. The key of the
	// cleanup holds this time, so it comes before the follow-up. The follow-up
	// comes after operations, so a cancel there never ends the cleanup.
	if startsTimeout(m.cur, m.next, m.event) {
		m.next.StateChangedAt = m.at
	}

	if k, ok := followUpOf(m.next, m.event); ok {
		return followUp(ctx, tx, m.next, k)
	}

	return nil
}

// phaseEnd is a change of a job from cur to next at the time now, with the end of its
// operation, or nil.
type phaseEnd struct {
	cur, next *job.Job
	op        *job.OperationEnd
	now       time.Time
}

// endProxyLogs ends the proxy logs of the phase that the change e of a job
// ends, and appends their audit entry in the transaction tx. A phase ends when
// the job leaves it or when the job ends. A takeover or a release keeps the
// phase, so its proxy logs stay open for the entry.
func endProxyLogs(ctx context.Context, tx moveTx, e *phaseEnd) error {
	cur, next := e.cur, e.next
	if next.Current == cur.Current && !next.State.Terminal() {
		return nil
	}

	entry := job.EndProxyLogs(next, cur.Current, e.op, e.now)
	if entry == nil {
		return nil
	}

	// Defense in depth: the decode of the job refuses a stored value that an
	// audit entry cannot hold. This check stays so that no such value reaches
	// the audit log. It does not rely on the decode.
	// The error does not wrap job.ErrInvalid, because the request is not at
	// fault.
	if err := job.CheckStoredProxyLogs(&next.Phases[cur.Current]); err != nil {
		return fmt.Errorf("%w: end the proxy logs of job %s", ErrDamaged, next.ID)
	}

	return tx.AppendAudit(ctx, []audit.Entry{*entry})
}

// updateAndNotify stores the job of t in place of its version read, and
// appends the notification of the change in the same transaction.
func updateAndNotify(ctx context.Context, tx CloseTx, t transition, read int64) error {
	if err := update(ctx, tx, t.next, read); err != nil {
		return err
	}

	return appendNotice(ctx, tx, t)
}

// changeIn makes the change c on next in the transaction tx with the rules
// of the write. The principal of an approval is read in tx, for each
// approval, for each confirmation and for a verdict that claims none. The
// principal of a machine must still have the ID that the approval records.
func changeIn(ctx context.Context, tx Tx, next *job.Job, c *job.Change, rules writeRules) error {
	ap := c.Approval
	confirmation := ap != nil && ap.Gate == job.GateConfirmation
	if ap != nil && (confirmation || ap.Verdict == job.VerdictApprove || ap.Auth == job.ConfirmAuthNone) {
		expectedID := ap.MachineID
		if confirmation {
			expectedID = next.StartedByID
		}
		kind, found, err := tx.PrincipalKind(ctx, ap.Subject, expectedID)
		if err != nil {
			return fmt.Errorf("read the kind of the approver: %w", err)
		}

		rules.approverFound, rules.approverKind = found, kind
	}

	return change(ctx, tx, next, c, rules)
}

// endOperation ends the durable operation of c.End, in the transaction tx of
// the change of cur. It does nothing when c has no end. The end binds the
// event to its claim: the job must be at the phase whose operation the claim
// names, and the durable store checks that the claim is the live claim of
// that operation. A failed end rolls the whole change back.
func endOperation(ctx context.Context, tx Tx, cur *job.Job, c *job.Change) error {
	if c.End == nil {
		return nil
	}

	// Defense in depth: Apply checks the end before it opens the
	// transaction, and this check stays so that a new caller of applyIn cannot
	// end an operation with an event that carries no phase.
	if err := c.ValidateEnd(); err != nil {
		return err
	}

	if cur.Current >= len(cur.Phases) || cur.Phases[cur.Current].Operation != string(c.End.Claim.Operation) {
		return fmt.Errorf("%w: %w: job %s is not at the phase of operation %s", job.ErrClaimLost,
			durable.ErrClaimLost, cur.ID, c.End.Claim.Operation)
	}

	err := tx.EndOperation(ctx, c.End)
	if c.End.Kind == job.EndComplete && errors.Is(err, durable.ErrCanceled) {
		// A cancel arrived while the phase ran. The phase did end, so the
		// event of the job says so, and the release ends the operation
		// canceled.
		release := *c.End
		release.Kind = job.EndRelease
		err = tx.EndOperation(ctx, &release)
	}

	if errors.Is(err, durable.ErrClaimLost) {
		return fmt.Errorf("end operation %s: %w: %w", c.End.Claim.Operation, job.ErrClaimLost, err)
	}

	if err != nil {
		return fmt.Errorf("end operation %s: %w", c.End.Claim.Operation, err)
	}

	return nil
}

// bindClaim binds the event of c.Claim to its claim, in the transaction tx of
// the change of cur. It does nothing when c has no claim. The job must be at
// the phase whose operation the claim names, and the durable store must hold
// the claim as the live claim of that operation. A failed check rolls the
// whole change back, so no executor, claim count or audit entry of a claim
// that was lost is stored.
func bindClaim(ctx context.Context, tx Tx, cur *job.Job, c *job.Change) error {
	if c.Claim == nil {
		return nil
	}

	// Defense in depth: Apply checks the claim before it opens the
	// transaction, and this check stays so that a new caller of applyIn
	// cannot bind an event to a claim that names nothing.
	if err := c.ValidateClaim(); err != nil {
		return err
	}

	// Defense in depth: the claimer reads the job, checks that its current
	// phase names the operation of the claim, and sends the version that it
	// read, and applyIn refuses another version with job.ErrConflict before
	// this point. So the claimer never reaches this check. It stays so that
	// a new caller of Apply cannot bind a claim to a job at another phase.
	if cur.Current >= len(cur.Phases) || cur.Phases[cur.Current].Operation != string(c.Claim.Operation) {
		return fmt.Errorf("%w: %w: job %s is not at the phase of operation %s", job.ErrClaimLost,
			durable.ErrClaimLost, cur.ID, c.Claim.Operation)
	}

	// The dispatch can be older than the hold, so the claim checks it again.
	if cur.Phases[cur.Current].Kind.Changes() {
		now, err := tx.Now(ctx)
		if err != nil {
			return err
		}

		if err := checkHold(ctx, tx, cur, now); err != nil {
			return err
		}
	}

	err := tx.CheckClaim(ctx, *c.Claim)
	if errors.Is(err, durable.ErrClaimLost) {
		return fmt.Errorf("claim of operation %s: %w: %w", c.Claim.Operation, job.ErrClaimLost, err)
	}

	if err != nil {
		return fmt.Errorf("check claim of operation %s: %w", c.Claim.Operation, err)
	}

	return nil
}

// checkStarter returns job.ErrStarterClassified for the first claim of a
// dispatched phase whose starter has a classification. A takeover of a running
// phase does not meet the check, and a job with no starter record has nothing to
// check.
//
// Defense in depth: the claimer reads the classification before it applies the
// claim. This check stays so that a classification that commits between that read
// and this transaction starts no phase. It does not rely on the claimer.
func checkStarter(ctx context.Context, tx Tx, cur *job.Job, c *job.Change) error {
	if c.Event != job.EventClaim || cur.State != job.StateDispatched || cur.StartedByID == "" {
		return nil
	}

	classified, err := tx.Classified(ctx, cur.StartedByID)
	if err != nil {
		return fmt.Errorf("check the starter of job %s: %w", cur.ID, err)
	}

	if classified {
		return fmt.Errorf("claim of job %s: %w", cur.ID, job.ErrStarterClassified)
	}

	return nil
}

// loadJob returns the job id of the namespace ns, or job.ErrNotFound.
//
// Defense in depth: the fence names one namespace, and a job of another
// namespace is unknown to it, whatever its ID.
func loadJob(ctx context.Context, tx Tx, id job.ID, ns namespace.Name) (job.Job, error) {
	row, ok, err := tx.Job(ctx, id)
	if err != nil {
		return job.Job{}, err
	}

	if !ok || row.Namespace != ns {
		return job.Job{}, job.ErrNotFound
	}

	return jobOf(&row)
}

// settle sets the state, the version, the update time, the wait reason and
// the reason of next after the event of c moved the job from the version prev
// to state to. updated is the update time of the write.
func settle(next *job.Job, to job.State, c *job.Change, prev int64, updated time.Time) {
	from := next.State
	next.State, next.Version, next.UpdatedAt = to, prev+1, updated

	next.Wait, next.WaitsFor = job.WaitNone, ""
	if to == job.StateQueued || to == job.StateDispatched && (c.Event == job.EventRelease || c.Event == job.EventHeld) {
		next.Wait = c.Wait
	}

	if job.SetsReason(from, to, c.Event) || c.SetsReason(to, next.Phases, next.Current) && from != job.StateCanceling {
		next.Reason = c.Reason
	}
}

// CloseAwaiting closes the jobs of the unit v.UnitID of the namespace ns that
// wait for a state version, when the final version v closes them, in the
// transaction tx, and returns them. A store that publishes a final state
// version in the transaction of its own write calls it there, so the version
// and the close of the jobs that wait for it commit together. The caller
// records v as the last final version of the unit too.
//
// The closing record names the unit as the job itself names it: the caller
// names the unit by its ID only. A nil logger discards.
func CloseAwaiting(
	ctx context.Context, tx CloseTx, ns namespace.Name, v FinalVersion, log *slog.Logger,
) ([]job.Job, error) {
	rows, err := tx.Awaiting(ctx, ns, v.UnitID)
	if err != nil {
		return nil, err
	}

	return closeRun{tx: tx, ns: ns, log: log}.closeAwaiting(ctx, rows, closeVersion{
		VersionID: v.VersionID, Commit: v.Commit, Job: v.Job, At: v.At,
	})
}

// closeVersion is the final state version that closes the jobs that wait for
// one: its version ID, the job and the commit that its writer reported, and
// its time.
type closeVersion struct {
	VersionID string
	Commit    string
	Job       job.ID
	At        time.Time
}

// closeRun carries what the close of a state version reads with: the
// transaction, the namespace of the version, and the logger that records a
// damaged row.
type closeRun struct {
	tx  CloseTx
	ns  namespace.Name
	log *slog.Logger
}

// closeAwaiting closes each job of rows that the final version v closes, and
// returns them. It refuses a row of another namespace than the run, and it
// skips a row that does not decode: a damaged job is never closed, and the
// log records it once. The closing record names the unit as the job itself
// names it, so the record stays valid after a rename.
func (c closeRun) closeAwaiting(ctx context.Context, rows []Row, v closeVersion) ([]job.Job, error) {
	// The clock is read only when a job waits: a write that publishes a final
	// version and closes no job pays no extra query.
	if len(rows) == 0 {
		return nil, nil
	}

	now, nowErr := c.tx.Now(ctx)
	if nowErr != nil {
		return nil, nowErr
	}

	var closed []job.Job

	for i := range rows {
		j, done, err := c.closeRow(ctx, &rows[i], v, now)
		if err != nil {
			return nil, err
		}

		if !done {
			continue
		}

		closed = append(closed, j)
	}

	return closed, nil
}

// closeRow closes the job of the row r that the final version v closes, and
// returns it with true. It returns false for a row that does not wait for v,
// and for a row that does not decode: a damaged job is never closed, and the
// log records it once.
func (c closeRun) closeRow(ctx context.Context, r *Row, v closeVersion, now time.Time) (job.Job, bool, error) {
	var none job.Job

	// Defense in depth: the query of Awaiting filters by the namespace too;
	// this check stays so that a Tx that skips that filter cannot close the
	// job of another namespace.
	if r.Namespace != c.ns {
		return none, false, job.ErrNotFound
	}

	j, err := jobOf(r)
	if err != nil {
		if !errors.Is(err, job.ErrDamaged) {
			return none, false, err
		}

		// A damaged row stays where it is: the close loop cannot read
		// it, so it never closes it. A person reads the reason and
		// cancels the job by its ID.
		c.logger().WarnContext(ctx, "close of a state version skipped a damaged job row",
			slog.String("job", string(r.ID)), slog.String("reason", DamageReason(err)))

		return none, false, nil
	}

	closing := job.StateVersion{
		Unit: j.Spec.Unit, VersionID: v.VersionID, Commit: v.Commit, Job: v.Job, At: v.At, Final: true,
	}

	if !j.ClosedBy(closing) {
		return none, false, nil
	}

	from := j.State

	if err := closeJob(ctx, c.tx, &j, closing, now); err != nil {
		return none, false, err
	}

	at := nextUpdateAt(now, j.UpdatedAt)

	prev := j.Version
	j.Version++
	// The update time moves. closeJob set the state change to the time of the clock.
	j.UpdatedAt = at

	if err := updateAndNotify(ctx, c.tx, transition{from: from, next: &j, at: now, by: ""}, prev); err != nil {
		return none, false, err
	}

	return j, true, nil
}

// logger returns the logger of the run, or a logger that discards.
func (c closeRun) logger() *slog.Logger {
	if c.log != nil {
		return c.log
	}

	return slog.New(slog.DiscardHandler)
}

// SetVerification implements job.Store.
func (s *Store) SetVerification(ctx context.Context, id job.ID, r job.VerificationResult, fence namespace.Fence,
	e []audit.Entry,
) error {
	if err := checkEntries(e, fence); err != nil {
		return err
	}

	return s.run.Write(ctx, fence, func(tx Tx) error {
		changed, err := setVerificationIn(ctx, tx, id, r, fence.Namespace)
		if err != nil || !changed {
			return err
		}

		return tx.AppendAudit(ctx, e)
	})
}

// SetCleanup implements job.Store.
func (s *Store) SetCleanup(ctx context.Context, id job.ID, c job.Cleanup, fence namespace.Fence,
	e []audit.Entry,
) error {
	if err := checkEntries(e, fence); err != nil {
		return err
	}

	return s.run.Write(ctx, fence, func(tx Tx) error {
		j, err := loadJob(ctx, tx, id, fence.Namespace)
		if err != nil {
			return err
		}

		now, err := tx.Now(ctx)
		if err != nil {
			return err
		}

		now = nextUpdateAt(now, j.UpdatedAt)

		changed, err := job.SetCleanupRecord(&j, c, now)
		if err != nil || !changed {
			return err
		}

		prev := j.Version
		j.Version, j.UpdatedAt = prev+1, now

		if err := update(ctx, tx, &j, prev); err != nil {
			return err
		}

		return tx.AppendAudit(ctx, e)
	})
}

// setVerificationIn records r as the verification of the closed job id, and
// reports whether it changed the job.
func setVerificationIn(
	ctx context.Context, tx Tx, id job.ID, r job.VerificationResult, ns namespace.Name,
) (bool, error) {
	j, err := loadJob(ctx, tx, id, ns)
	if err != nil {
		return false, err
	}

	changed, err := job.SetVerificationRecord(&j, r)
	if err != nil || !changed {
		return false, err
	}

	now, err := tx.Now(ctx)
	if err != nil {
		return false, err
	}

	now = nextUpdateAt(now, j.UpdatedAt)

	prev := j.Version
	j.Version, j.UpdatedAt = prev+1, now

	return true, update(ctx, tx, &j, prev)
}

// AppendStepRecord appends r to the step records of the phase of pc, and
// raises the version of the job. It is the write of the recorder of a running
// phase, and it checks the claim like every write of the executor: in the
// transaction of the write, the namespace fence of pc is current, the job is
// running or canceling at the phase of pc with the operation of the claim of
// pc, the claim is the live claim of that operation on the clock of the
// database, and r carries the token of that claim. It returns
// job.ErrNotFound for an unknown job, job.ErrClaimLost (with
// durable.ErrClaimLost) for a claim that is not live or a phase that is not
// the current phase of the job with that operation, job.ErrInvalid for a record
// with another token, and namespace.ErrFenced for a stale fence. It does not
// refuse a requested cancel: the recorder refuses the begin of a step during
// a cancel, and still accepts the record of how a phase stopped.
func (s *Store) AppendStepRecord(ctx context.Context, pc job.PhaseClaim, r job.StepRecord) error {
	if r.Token != pc.Claim.Token {
		return fmt.Errorf("%w: the record of step %q carries token %d, the claim has token %d", job.ErrInvalid, r.Name,
			r.Token, pc.Claim.Token)
	}

	return s.run.Write(ctx, pc.Fence, func(tx Tx) error {
		j, err := loadJob(ctx, tx, pc.Job, pc.Fence.Namespace)
		if err != nil {
			return err
		}

		if !runsPhase(&j, pc) {
			return job.LostClaim(&j)
		}

		if claimErr := tx.CheckClaim(ctx, pc.Claim); claimErr != nil {
			return fmt.Errorf("claim of job %s: %w: %w", j.ID, job.ErrClaimLost, claimErr)
		}

		now, err := tx.Now(ctx)
		if err != nil {
			return err
		}

		if err := beginHold(ctx, tx, begunStep{job: &j, pc: &pc, name: r.Name, at: now}); err != nil {
			return err
		}

		now = nextUpdateAt(now, j.UpdatedAt)

		prev := j.Version
		j.Phases[pc.Phase].Steps = append(j.Phases[pc.Phase].Steps, r)
		j.Version, j.UpdatedAt = prev+1, now

		return update(ctx, tx, &j, prev)
	})
}

// runsPhase reports whether j is running or canceling at the phase of pc,
// with the operation of the claim of pc.
func runsPhase(j *job.Job, pc job.PhaseClaim) bool {
	return (j.State == job.StateRunning || j.State == job.StateCanceling) && j.Current == pc.Phase &&
		pc.Phase >= 0 && pc.Phase < len(j.Phases) && j.Phases[pc.Phase].Operation == string(pc.Claim.Operation)
}
