package job

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The keys of the changes of a cancel entry.
const (
	changeKeyJob       = "job"
	changeKeyOperation = "operation"
	changeKeyAgent     = "agent"
	// changeKeyDeletedUnit holds the stable ID of the unit of a damaged job
	// when the unit is deleted.
	changeKeyDeletedUnit = "deletedUnit"
)

// Cancel implements Service. Each check fails closed, and the order is the
// order of what a caller may learn:
//
//  1. The reason, at the boundary.
//  2. The job, then job:read (a denial is ErrNotFound, as Get does), then
//     job:cancel on the unit of the job (a denial, or a failure of the
//     authorizer, is a *DeniedError).
//  3. The state: CheckCancel gives ErrFinished and ErrDelivered.
//  4. The review request, for a job that waits for one. A merge is recorded and
//     gives ErrDelivered. A close, or a merge that is not the one of the job, ends
//     the job as rejected.
//
// A job that is canceling already changes nothing: the call returns the job and
// writes no entry. Any other job gets EventCancel, which the store applies in
// one transaction with the audit entry and with the end of its durable
// operation.
func (s *service) Cancel(ctx context.Context, a Actor, id ID, reason string) (Job, error) {
	err := ctx.Err()
	if err != nil {
		return Job{}, fmt.Errorf("cancel job: %w", err)
	}

	// Defense in depth: no phase gives a job token this action, and the API
	// refuses it too. This check stays so that a role with too many actions never
	// lets a job stop itself or another job.
	if a.Principal.ClaimsJob() {
		return Job{}, fmt.Errorf("%w: a job token cannot cancel a job", ErrPolicyDenied)
	}

	err = audit.ValidateReason(reason)
	if err != nil {
		return Job{}, fmt.Errorf("%w: reason: %w", ErrInvalid, err)
	}

	var last error

	// A runner can change the job between the read and the write, for example
	// while it claims the phase. The cancel then reads the job again, with the
	// state that the change left.
	for range maxCancelAttempts {
		stored, retry, err := s.cancelAttempt(ctx, a, id, reason)
		if !retry || ctx.Err() != nil {
			return stored, err
		}

		last = err
	}

	return Job{}, last
}

// maxCancelAttempts is the number of reads of a cancel that the store may
// refuse with ErrConflict for a change of its job.
const maxCancelAttempts = 5

// cancelAttempt reads the job and applies its cancel once. retry is true when
// another change wrote the job before the cancel, so the caller reads again.
func (s *service) cancelAttempt(ctx context.Context, a Actor, id ID, reason string) (Job, bool, error) {
	j, err := s.authorizedFor(ctx, a, id, ActionJobCancel)
	if errors.Is(err, ErrDamaged) {
		stored, cancelErr := s.cancelDamaged(ctx, a, id, reason)

		return stored, false, cancelErr
	}

	if err != nil {
		return Job{}, false, err
	}

	err = CheckCancel(&j)
	if err != nil {
		return Job{}, false, err
	}

	// A second cancel changes nothing, so it leaves no second entry.
	if j.State == StateCanceling {
		return j, false, nil
	}

	fence, err := s.fences.Fence(ctx, j.Spec.Unit.Namespace())
	if err != nil {
		return Job{}, false, fmt.Errorf("fence of %s: %w", j.Spec.Unit.Namespace(), err)
	}

	// A merge puts the change in git for good, so the cancel must not hide it.
	seen := reviewFirst(ctx, s.reviews, s.log, &j, s.now)
	if seen.change != nil {
		stored, reviewErr := s.reviewed(ctx, &j, seen.change, fence,
			s.cancelEntry(ctx, &j, a, seen.change.Event, reason))

		return stored, errors.Is(reviewErr, ErrConflict), reviewErr
	}

	c := cancelOf(&j, &a, s.now(), reason)
	entry := withUnread(s.cancelEntry(ctx, &j, a, EventCancel, reason), seen.err)

	stored, err := s.store.Apply(ctx, c, fence, []audit.Entry{entry})
	if err != nil {
		return Job{}, errors.Is(err, ErrConflict), fmt.Errorf("cancel job: %w", err)
	}

	return stored, false, nil
}

// cancelOf returns the change that cancels j for the reason that a gave at the time at.
func cancelOf(j *Job, a *Actor, at time.Time, reason string) Change {
	// The cancel of a phase that waits for its next claim ends the job here, with
	// no executor that can tell of its change. The job then ends failed (Job.Next).
	// The audit entry keeps the reason of the caller.
	ended := cancelReason(a.Principal.Subject, at, reason)
	if began, ok := j.changeReason(); ok && j.State == StateDispatched {
		// The text to search for comes first, so a long reason cannot cut it.
		ended = cutRunes(strings.TrimSuffix(began, ".")+". The job was "+ended, audit.MaxReasonLen)
	}

	return Change{
		Job: j.ID, Version: j.Version, Event: EventCancel, Wait: WaitNone, Reason: ended, Dispatch: nil,
		PlanNotBefore: time.Time{}, Executor: "", Claim: nil, Delivery: nil, MergedAt: time.Time{}, Approval: nil,
		End: nil,
	}
}

// withUnread returns e, and says in it that the cancel did not know the state of the
// review request when unread is not nil.
func withUnread(e audit.Entry, unread error) audit.Entry {
	if unread != nil {
		e.Changes = append(e.Changes, audit.Change{
			Key: "reviewRequest", Old: nil, New: unread.Error(), Layer: "", TakesEffect: "",
		})
	}

	return e
}

// reviewed applies the change c that a cancel found on the review request of j. The
// caller gets ErrDelivered after a merge. Else the job ended as rejected, and the
// caller gets it. entry is the audit entry of the cancel, with the event of c.
func (s *service) reviewed(
	ctx context.Context, j *Job, c *Change, fence namespace.Fence, entry audit.Entry,
) (Job, error) {
	if c.Event == EventMerged {
		entry.Outcome = audit.OutcomeDenied
	}

	stored, err := s.store.Apply(ctx, *c, fence, []audit.Entry{entry})
	if err != nil {
		return Job{}, fmt.Errorf("cancel job: %w", err)
	}

	if c.Event == EventMerged {
		return Job{}, fmt.Errorf("%w: job %s", ErrDelivered, j.ID)
	}

	return stored, nil
}

// maxCancelSubject is the count of characters of the subject that cancelReason keeps.
// The audit entry of the cancel has the full subject.
const maxCancelSubject = 128

// cancelReason returns the reason of a job that the principal subject canceled at the time
// at, with the reason reason, which can be empty. It names the person and the time, so a reader of
// the job knows who stopped it. It is display text only: no code parses it. It has at
// most audit.MaxReasonLen characters.
func cancelReason(subject string, at time.Time, reason string) string {
	// Defense in depth: the authenticator and the check of the reason refuse a control
	// character too. This text does not rely on them.
	out := "canceled by " + cutRunes(logText(subject), maxCancelSubject) + " at " + at.UTC().Format(time.RFC3339)
	if reason != "" {
		out += ": " + logText(reason)
	}

	return cutRunes(out, audit.MaxReasonLen)
}

// cutRunes returns the first limit characters of s.
func cutRunes(s string, limit int) string {
	if r := []rune(s); len(r) > limit {
		return string(r[:limit])
	}

	return s
}

// ReasonDamagedCancel is the reason of a damaged job that a principal canceled. The
// answer of the cancel has it. The row cannot store it, because its body does not decode.
const ReasonDamagedCancel = "the job was canceled, but the server cannot read its record, so it cannot " +
	"tell if a change began: read the state of the unit before you start a new job"

// cancelDamaged cancels the job id, whose stored body does not decode, so that
// an operator can clear it. It checks job:read and job:cancel on the unit of
// the row, which it finds from the unit ID column of the row and not from the
// body, as Cancel does for a job that decodes. For a deleted unit it checks
// both actions on the namespace of the row, so a grant on the unit alone never
// counts, and then the access limits of the deleted unit. A row with an
// invalid unit ID, or with a unit of another namespace, is ErrNotFound, and no
// caller learns more. The store ends no durable operation for such a row: the
// job stays stopped and holds no body to read.
// It returns a Job that holds only what the row proves: the ID, the unit (or
// the namespace when the unit is deleted), the state failed with
// ReasonDamagedCancel, and the version and the times that the store wrote. The
// state is not canceled, because a change can have begun.
func (s *service) cancelDamaged(ctx context.Context, a Actor, id ID, reason string) (Job, error) {
	row, unit, err := s.damagedUnit(ctx, id)
	if err != nil {
		return Job{}, err
	}

	err = s.authorizeDamaged(ctx, a.Principal, ActionJobRead, unit, row.UnitID)

	switch {
	case err == nil:
	case errors.Is(err, ErrLimitsUnknown):
		// The grants let the caller read the job, and no limit is known to hide
		// it. So the answer is the refusal of the cancel and not an unknown job.
		return Job{}, &DeniedError{Action: ActionJobCancel, Object: unit, Err: err}
	case errors.Is(err, identity.ErrDenied):
		return Job{}, ErrNotFound
	default:
		return Job{}, fmt.Errorf("authorize %s: %w", ActionJobRead, err)
	}

	err = s.authorizeDamaged(ctx, a.Principal, ActionJobCancel, unit, row.UnitID)
	if errors.Is(err, ErrConflict) {
		return Job{}, fmt.Errorf("authorize %s: %w", ActionJobCancel, err)
	}

	if err != nil {
		// Fail closed: a failure of the authorizer allows no one.
		return Job{}, &DeniedError{
			Action: ActionJobCancel, Object: unit, Err: fmt.Errorf("%w: %w", identity.ErrDenied, err),
		}
	}

	fence, err := s.fences.Fence(ctx, unit.Namespace())
	if err != nil {
		return Job{}, fmt.Errorf("fence of %s: %w", unit.Namespace(), err)
	}

	var j Job

	// The row has no body that decodes, so the job holds only what the
	// columns of the row give: the state that the cancel finds, which is the
	// old value of the audit entry.
	j.ID, j.Spec.Unit, j.State = id, unit, row.State

	entry := s.cancelEntry(ctx, &j, a, EventCancel, reason)
	entry.Changes = append(
		entry.Changes,
		audit.Change{Key: "damaged", Old: nil, New: row.Reason, Layer: "", TakesEffect: ""},
		audit.Change{Key: "state", Old: nil, New: string(StateFailed), Layer: "", TakesEffect: ""},
	)

	// The entry names the namespace as its object when the unit is deleted, so
	// it holds the ID of the unit as a change.
	if !unit.IsUnit() {
		entry.Changes = append(entry.Changes, audit.Change{
			Key: changeKeyDeletedUnit, Old: nil, New: row.UnitID, Layer: "", TakesEffect: "",
		})
	}

	stored, err := s.store.CancelDamaged(ctx, id, fence, []audit.Entry{entry})
	if errors.Is(err, ErrInvalid) {
		return Job{}, errRepaired
	}

	if err != nil {
		return Job{}, fmt.Errorf("cancel damaged job: %w", err)
	}

	j.State, j.Wait, j.Version, j.Reason = StateFailed, WaitNone, stored.Version, ReasonDamagedCancel
	j.CreatedAt, j.UpdatedAt, j.StateChangedAt = stored.CreatedAt, stored.ChangedAt, stored.ChangedAt

	return j, nil
}

// authorizeDamaged authorizes action on the object of a damaged row: its live
// unit, or the namespace when the unit unitID is deleted. The access limits are
// conditions on a unit, so the authorizer does not check them for a namespace:
// the limits of the deleted unit are a check of their own.
func (s *service) authorizeDamaged(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object, unitID string,
) error {
	if err := s.authorizer.Authorize(ctx, p, action, obj); err != nil {
		return fmt.Errorf("grants: %w", err)
	}

	if obj.IsUnit() {
		return nil
	}

	if s.deleted == nil {
		// Fail closed: a limit that nobody can check refuses.
		return fmt.Errorf("%w: the server cannot check the access limits of a deleted unit", identity.ErrDenied)
	}

	if err := s.deleted(ctx, p, action, obj.Namespace(), unitID); err != nil {
		return fmt.Errorf("access limits of deleted unit: %w", err)
	}

	return nil
}

// authorizedFor returns the job id for a principal that may read it and do
// action on its unit. A principal that may not read it gets ErrNotFound, so it
// learns nothing about the job. A principal that may read it but not do action
// gets a *DeniedError, and an error of the authorizer is a denial too (fail
// closed).
func (s *service) authorizedFor(ctx context.Context, a Actor, id ID, action identity.Action) (Job, error) {
	return s.authorizedBy(ctx, a, id, func(*Job) (identity.Action, error) { return action, nil })
}

// authorizedBy is authorizedFor for an action that depends on the job: pick
// gives the action after the caller may read the job. An error of pick is
// returned as it is, so a caller that may not read the job never sees it.
func (s *service) authorizedBy(
	ctx context.Context, a Actor, id ID, pick func(*Job) (identity.Action, error),
) (Job, error) {
	if !strings.HasPrefix(string(id), IDPrefix) {
		return Job{}, ErrNotFound
	}

	j, err := s.store.Get(ctx, id)
	if err != nil {
		return Job{}, fmt.Errorf("get job: %w", err)
	}

	err = s.authorizer.Authorize(ctx, a.Principal, ActionJobRead, j.Spec.Unit)

	switch {
	case err == nil:
	case errors.Is(err, identity.ErrDenied):
		return Job{}, ErrNotFound
	default:
		return Job{}, fmt.Errorf("authorize %s: %w", ActionJobRead, err)
	}

	action, err := pick(&j)
	if err != nil {
		return Job{}, err
	}

	err = s.authorizer.Authorize(ctx, a.Principal, action, j.Spec.Unit)

	switch {
	case err == nil:
		return j, nil
	case errors.Is(err, identity.ErrDenied):
		return Job{}, &DeniedError{Action: action, Object: j.Spec.Unit, Err: err}
	default:
		// The authorizer failed. A failure allows no one, and the caller gets
		// a denial that the audit log records.
		return Job{}, &DeniedError{
			Action: action, Object: j.Spec.Unit,
			Err: fmt.Errorf("%w: the authorizer failed: %w", identity.ErrDenied, err),
		}
	}
}

// cancelEntry returns the audit entry of a cancel that applies the event ev: who, on which unit, the job,
// the state that the cancel found (the old value of the event), and the agent when there is one. The reason
// is the reason of the entry.
func (s *service) cancelEntry(ctx context.Context, j *Job, a Actor, ev Event, reason string) audit.Entry {
	was := string(j.State)

	changes := []audit.Change{
		{Key: changeKeyJob, Old: nil, New: string(j.ID), Layer: "", TakesEffect: ""},
		{Key: "event", Old: &was, New: string(ev), Layer: "", TakesEffect: ""},
		{Key: changeKeyOperation, Old: nil, New: string(j.Spec.Operation), Layer: "", TakesEffect: ""},
	}

	if a.Agent != "" {
		changes = append(
			changes,
			audit.Change{Key: changeKeyAgent, Old: nil, New: string(a.Agent), Layer: "", TakesEffect: ""},
		)
	}

	e := s.changeEntry(j, a, ActionJobCancel, changes, reason)
	e.Channel = audit.ChannelFrom(ctx)

	return e
}

// changeEntry returns the audit entry of a change that the principal of a made
// to the unit of j with action. It holds the changes and the reason, and no
// request data.
func (s *service) changeEntry(
	j *Job, a Actor, action identity.Action, changes []audit.Change, reason string,
) audit.Entry {
	return audit.Entry{
		At: s.now().UTC(), Namespace: j.Spec.Unit.Namespace(), Subject: a.Principal.Subject, IDPSubject: "",
		TokenID: a.Principal.TokenID, Action: string(action), Object: j.Spec.Unit.String(), Version: "",
		ValuePath: "", ValueCount: nil, Changes: changes, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: j.Spec.Unit.UnitID(),
		PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: string(a.Principal.Kind), JobID: "",
		Reason: reason,
		Origin: nil,
	}
}

// damagedUnit reads the damaged row id and finds the unit that the row names.
// It returns the damaged row and the unit.
// It checks that the unit is the one that the row names, in the namespace of
// the row. For a deleted unit it returns the namespace of the row in place of
// the unit: a grant on the whole namespace is then the only one that counts.
func (s *service) damagedUnit(ctx context.Context, id ID) (DamagedRow, identity.Object, error) {
	row, ns, err := s.store.GetDamaged(ctx, id)

	switch {
	case errors.Is(err, ErrInvalid):
		// The row was repaired after Get reported it as damaged. The caller
		// sends the request again and cancels the job through its body.
		return DamagedRow{}, identity.Object{}, errRepaired
	case err != nil:
		return DamagedRow{}, identity.Object{}, fmt.Errorf("get damaged job: %w", err)
	}

	unit, err := s.units.UnitByID(ctx, ns, row.UnitID)
	// Defense in depth: the resolver refuses an empty ID too. This check stays
	// so that a row with no unit ID never counts as a row of a deleted unit.
	if errors.Is(err, ErrUnitGone) && row.UnitID != "" {
		return row, identity.NamespaceObject(ns), nil
	}

	if err != nil {
		return DamagedRow{}, identity.Object{}, fmt.Errorf("get unit of damaged job: %w", err)
	}

	// Defense in depth: the resolver looks the unit up by its ID, and the
	// store looks the row up by its ID alone. This check stays so that a
	// resolver or a store that answers for another namespace or another unit
	// cannot move the checks of the caller to a unit that the row does not name. It
	// does not rely on the checks of the resolver, of the store or of the
	// route of the API.
	if unit.Namespace() != ns || unit.UnitID() == "" || unit.UnitID() != row.UnitID {
		return DamagedRow{}, identity.Object{}, ErrNotFound
	}

	return row, unit, nil
}

// errRepaired is the answer when the row of a job was repaired between the
// read that reported it as damaged and the cancel. It is an ErrConflict.
var errRepaired = fmt.Errorf(
	"%w: the stored job was repaired while it was canceled; send the request again",
	ErrConflict,
)
