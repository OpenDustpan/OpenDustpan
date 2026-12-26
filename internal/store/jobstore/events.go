package jobstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// writeRules holds what a change checks besides its own fields: the database
// clock of the transaction, whether the installation requires a fresh step,
// and the principal of the approval subject. The principal is read in the
// transaction for destroy approvals, confirmations and verdicts with authentication none.
type writeRules struct {
	now           time.Time
	freshRequired bool
	approverFound bool
	approverKind  identity.Kind
}

// change makes the fields of c on next, and checks the rules of its event.
// It keeps nothing on an error.
func change(ctx context.Context, tx Tx, next *job.Job, c *job.Change, rules writeRules) error {
	now := rules.now

	// Defense in depth: the service and the HTTP handler check the session
	// proof before this write, with the same policy. Check its age again on
	// the database clock in this transaction, so that a new caller cannot
	// skip it.
	if err := checkApproval(next, c.Approval, rules); err != nil {
		return err
	}

	if c.Approval != nil && next.Current < len(next.Phases) {
		next.Phases[next.Current].Approvals = append(next.Phases[next.Current].Approvals, c.Approval.Clone())
	}

	if err := checkGates(next, c.Event, rules); err != nil {
		return err
	}

	return changeEvent(ctx, tx, next, c, now)
}

// checkApproval checks the verdict ap, or nothing for a change with none.
func checkApproval(j *job.Job, ap *job.Approval, rules writeRules) error {
	if err := checkDestroyProof(j, ap, rules); err != nil {
		return err
	}

	if err := checkApprover(j, ap, rules); err != nil {
		return err
	}

	return checkWindowProof(j, ap, rules)
}

// changeEvent counts a refusal and makes the fields that the event of c writes
// on next.
func changeEvent(ctx context.Context, tx Tx, next *job.Job, c *job.Change, now time.Time) error {
	if err := countRefusal(next, c); err != nil {
		return err
	}

	//nolint:exhaustive // Every event that is not listed changes the state only.
	switch c.Event {
	case job.EventDispatch:
		return dispatch(ctx, tx, next, c, now)
	case job.EventClaim:
		return claim(ctx, tx, next, c, now)
	case job.EventReplan:
		return replan(next)
	case job.EventPhaseDone, job.EventLastPhaseDone, job.EventDelivered:
		return finish(next, c, now)
	case job.EventMerged:
		return merge(next, c)
	default:
		// Every other event changes the state only.
		return nil
	}
}

// checkGates refuses an event that moves the job past gates that are not open.
// It counts the stored approvals of the locked row, with the setting
// freshAuthEnabled of the transaction. It has no approver policy, so it counts
// each subject: the service and the reconcile also apply the policy.
//
// Defense in depth: the service and the reconcile count the gates before they
// send the event. This check stays so that no caller of the store can queue or
// dispatch a phase that nobody approved. It relies on neither.
func checkGates(j *job.Job, ev job.Event, rules writeRules) error {
	if !passesGates(j, ev) {
		return nil
	}

	p := &j.Phases[j.Current]
	policy := gate.ApproverPolicy{Production: false, IsDev: nil}

	status := job.GatesStatus(p.Gates, p.Approvals, j.StartedBy, policy, rules.freshRequired)
	if status != job.GateOpen {
		return fmt.Errorf("%w: %s on a phase whose gates are %s", job.ErrTransition, ev, status)
	}

	return nil
}

// countRefusal adds 1 to Phase.Refusals of the current phase when the end of
// the change asks for it. Only a release or a failed phase of a claimed phase
// counts a refusal.
//
// Defense in depth: the claimer chooses the event, and the handler checks the
// reason. This check stays so that a new caller of the store cannot count a
// refusal on another event.
func countRefusal(next *job.Job, c *job.Change) error {
	if c.End == nil || !c.End.Refusal {
		return nil
	}

	if c.Event != job.EventRelease && c.Event != job.EventPhaseFailed {
		return fmt.Errorf("%w: event %s cannot count a refusal", job.ErrInvalid, c.Event)
	}

	if next.Current >= len(next.Phases) {
		return fmt.Errorf("%w: job %s has no phase to refuse", job.ErrInvalid, next.ID)
	}

	next.Phases[next.Current].Refusals++

	return nil
}

// checkDestroyProof refuses an approval whose proof expired before the
// signature write. Confirmations also need a step. A rejection needs no fresh step. When the installation
// requires no fresh step (the setting freshAuthEnabled is off), an approval
// of a person that records the authentication none needs no proof. An agent
// is refused in each case. The authentication none is refused for any change
// that is not an approval of a destroy, and for a principal that is not a
// person.
func checkDestroyProof(j *job.Job, ap *job.Approval, rules writeRules) error {
	if ap == nil {
		return nil
	}

	if err := checkNoneAuth(j, ap, rules); err != nil {
		return err
	}

	if err := checkRejection(j, ap, rules); err != nil {
		return err
	}
	if (j.Spec.Operation != job.OperationDestroy && ap.Gate != job.GateConfirmation) ||
		ap.Verdict == job.VerdictReject {
		return nil
	}

	// Defense in depth: the handler and service check the approver too.
	// Read the current kind even when the caller supplied a fresh step.
	if ap.Verdict != job.VerdictApprove || ap.Agent != "" || !rules.approverFound ||
		(rules.approverKind != identity.KindPerson && !machineApproval(j, ap, rules)) {
		return job.ErrAuthStale
	}

	return checkSignature(j, ap, rules)
}

// checkApprover refuses an approval of an approval gate whose approver is
// neither a person in a session nor a machine that each named gate accepts. The
// kind and the ID come from the transaction of the write.
//
// Defense in depth: the HTTP handler and the service check the approver too.
// This check stays so that a new caller of the store cannot record an approval
// for a machine that the requirement does not name, or for a person on a
// requirement that names machines only. It relies on neither.
func checkApprover(j *job.Job, ap *job.Approval, rules writeRules) error {
	if ap == nil || ap.Verdict != job.VerdictApprove || ap.Gate == job.GateConfirmation {
		return nil
	}

	person := ap.Credential == identity.CredentialSession && ap.MachineID == "" &&
		rules.approverFound && rules.approverKind == identity.KindPerson && !fillsMachinesOnly(j, ap)
	if person || machineApproval(j, ap, rules) {
		return nil
	}

	return fmt.Errorf("%w: the store refuses the approver", job.ErrApproverCredential)
}

// fillsMachinesOnly reports whether ap names a gate of the current phase that
// names machines only.
func fillsMachinesOnly(j *job.Job, ap *job.Approval) bool {
	if j.Current < 0 || j.Current >= len(j.Phases) {
		return false
	}

	return slices.ContainsFunc(j.Phases[j.Current].Gates, func(g job.Gate) bool {
		return g.MachinesOnly() && slices.Contains(ap.For, g.Name)
	})
}

// tokenHolder reports whether the approver is an enabled person or service
// principal, the kinds that hold an access token.
func tokenHolder(rules writeRules) bool {
	return rules.approverFound &&
		(rules.approverKind == identity.KindPerson || rules.approverKind == identity.KindService)
}

// machineApproval reports whether ap is the approval of a machine that did not
// start j, and that each gate in ap.For accepts by its stable ID.
func machineApproval(j *job.Job, ap *job.Approval, rules writeRules) bool {
	if !ap.Machine() || ap.MachineID == "" || ap.Agent != "" || ap.Subject == j.StartedBy || !tokenHolder(rules) {
		return false
	}

	return len(ap.For) > 0 && j.Current >= 0 && j.Current < len(j.Phases) && namedByAll(&j.Phases[j.Current], ap)
}

// namedByAll reports whether each gate of p that ap names accepts its machine.
func namedByAll(p *job.Phase, ap *job.Approval) bool {
	for _, name := range ap.For {
		i := slices.IndexFunc(
			p.Gates,
			func(g job.Gate) bool { return g.Type != job.GateConfirmation && g.Name == name },
		)
		if i < 0 || !p.Gates[i].AcceptsMachine(ap.MachineID) {
			return false
		}
	}

	return true
}

// checkWindowProof refuses an approval that names a gate with a fresh
// authentication window when its step does not meet the window on the database
// clock, or when the approver is not a person. While the installation requires
// no fresh step, no window applies.
//
// Defense in depth: the HTTP handler and the service check the step against the
// window too. This check stays so that a new caller of the store cannot name a
// gate in For whose window the step does not meet. It relies on neither.
func checkWindowProof(j *job.Job, ap *job.Approval, rules writeRules) error {
	if !rules.freshRequired || !fillsWindow(j, ap) {
		return nil
	}

	if ap.Agent != "" || !rules.approverFound || rules.approverKind != identity.KindPerson {
		return fmt.Errorf("%w: %w", job.ErrAuthStale, job.ErrStepWindow)
	}

	if err := checkProofAge(ap, rules.now); err != nil {
		return fmt.Errorf("%w: %w", err, job.ErrStepWindow)
	}

	for i := range j.Phases[j.Current].Gates {
		g := &j.Phases[j.Current].Gates[i]
		if namesWindow(g, ap) && !g.AcceptsStep(ap.Auth, ap.AuthAt, rules.now) {
			return fmt.Errorf("%w: %w", job.ErrAuthStale, job.ErrStepWindow)
		}
	}

	return nil
}

func checkRejection(j *job.Job, ap *job.Approval, rules writeRules) error {
	// Defense in depth: the handler and service check the requester too.
	// A rejection needs no step, but the starter must still own the subject.
	if ap.Gate == job.GateConfirmation && ap.Verdict == job.VerdictReject &&
		(!rules.approverFound || rules.approverKind != identity.KindPerson || ap.Agent != "" || !requesterConfirmation(j, ap)) {
		return job.ErrNotRequester
	}
	return nil
}

func checkSignature(j *job.Job, ap *job.Approval, rules writeRules) error {
	if ap.Gate == job.GateConfirmation {
		if !requesterConfirmation(j, ap) || !ap.Auth.Valid() {
			return job.ErrAuthStale
		}
		return checkProofAge(ap, rules.now)
	}
	if !rules.freshRequired && ap.Auth == job.ConfirmAuthNone && ap.AuthAt.IsZero() {
		return nil
	}

	if ap.Auth != job.ConfirmAuthMFA {
		return job.ErrAuthStale
	}
	return checkProofAge(ap, rules.now)
}

// checkNoneAuth refuses the authentication none for a change that is not an
// approval of a destroy, and for a principal that is neither a person nor a
// machine that each named gate accepts. It checks
// any approval with the authentication none, so the kind of the approver is
// read for each of them, in the transaction of the write.
//
// Defense in depth: the service records the authentication none only for an
// approval of a destroy by such an approver, and the handler and the service check the
// kind too. This check stays so that a new caller of the store cannot record it
// for another operation, or for a principal that cannot approve the destroy.
func checkNoneAuth(j *job.Job, ap *job.Approval, rules writeRules) error {
	if ap.Auth != job.ConfirmAuthNone {
		return nil
	}

	if j.Spec.Operation != job.OperationDestroy || !rules.approverFound ||
		(rules.approverKind != identity.KindPerson && !machineApproval(j, ap, rules)) {
		return job.ErrAuthStale
	}

	return nil
}

// Defense in depth: the service checks the requester and gate too. A
// caller cannot use SSO for an approval by changing the type of the gate.
func requesterConfirmation(j *job.Job, ap *job.Approval) bool {
	if j.StartedByID == "" || ap.Subject == "" || ap.Subject != j.StartedBy || j.Current < 0 ||
		j.Current >= len(j.Phases) {
		return false
	}
	phase := &j.Phases[j.Current]
	for i := range phase.Approvals {
		if phase.Approvals[i].Gate == job.GateConfirmation {
			return false
		}
	}
	for i := range phase.Gates {
		if phase.Gates[i].Type == job.GateConfirmation {
			return true
		}
	}
	return false
}

// checkProofAge refuses an approval with no proof time, or with a proof that
// expired before the signature write at now.
func checkProofAge(ap *job.Approval, now time.Time) error {
	// The database clock has millisecond precision, as the stored times do.
	atMs, proofMs, currentMs := ap.At.UnixMilli(), ap.AuthAt.UnixMilli(), now.UnixMilli()
	if ap.AuthAt.IsZero() || proofMs > atMs || proofMs > currentMs || atMs > currentMs ||
		currentMs-proofMs > job.ConfirmFreshness.Milliseconds() {
		return job.ErrAuthStale
	}

	return nil
}

// dispatch checks the rules of a dispatch and starts its operation.
func dispatch(ctx context.Context, tx Tx, next *job.Job, c *job.Change, now time.Time) error {
	if c.Dispatch == nil {
		return fmt.Errorf("%w: a dispatch needs a start request", job.ErrInvalid)
	}

	return startDispatch(ctx, tx, next, c.Dispatch, dispatchTimes{notBefore: c.PlanNotBefore, now: now})
}

// claim records a claim or a takeover of the current phase. The claim of a
// plan phase also records the current state version of the unit.
func claim(ctx context.Context, tx Tx, next *job.Job, c *job.Change, now time.Time) error {
	if next.Current >= len(next.Phases) {
		return fmt.Errorf("%w: job %s has no phase to claim", job.ErrInvalid, next.ID)
	}

	p := &next.Phases[next.Current]

	if p.Kind == job.PhasePlan {
		v, err := tx.StateVersion(ctx, next.Spec.Unit.Namespace(), next.Spec.Unit.UnitID())
		if err != nil {
			return err
		}

		p.StateVersion = v
	}

	p.Claims++
	p.Executor = c.Executor

	if p.StartedAt.IsZero() {
		p.StartedAt = now
	}

	return nil
}

// replan moves the job back to the plan phase before the current phase.
func replan(next *job.Job) error {
	if next.Current == 0 || next.Phases[next.Current-1].Kind != job.PhasePlan {
		return fmt.Errorf("%w: no plan phase before phase %d", job.ErrInvalid, next.Current)
	}

	next.Phases[next.Current].Approvals = nil
	next.Current--
	next.Phases[next.Current].Plan = nil
	next.Phases[next.Current].StateVersion = ""
	next.Phases[next.Current].Operation = ""
	next.Phases[next.Current].Refusals = 0
	next.Phases[next.Current].StartedAt = time.Time{}
	next.Phases[next.Current].FinishedAt = time.Time{}

	return nil
}

// finish ends the current phase, and keeps the delivery of a deliver phase.
func finish(next *job.Job, c *job.Change, now time.Time) error {
	if next.Current >= len(next.Phases) {
		return fmt.Errorf("%w: job %s has no phase to end", job.ErrInvalid, next.ID)
	}

	next.Phases[next.Current].FinishedAt = now
	next.Current++

	if c.Delivery != nil {
		d := *c.Delivery
		next.Delivery = &d
	}

	return nil
}

// merge records the merge of the review request.
func merge(next *job.Job, c *job.Change) error {
	if next.Delivery == nil || next.Delivery.Delivery != job.DeliveryReviewRequest || c.MergedAt.IsZero() {
		return fmt.Errorf("%w: a merge needs a review request and a time", job.ErrInvalid)
	}

	next.Delivery.MergedAt = c.MergedAt

	return nil
}

// afterChange starts or cancels the operations that the change of cur to
// next needs.
func afterChange(ctx context.Context, tx Tx, cur, next *job.Job, ev job.Event) error {
	// A refused claim (EventBlocked) ends the operation of the phase as a
	// cancel does, so no operation stays open and no executor runs the phase.
	if (ev == job.EventCancel || ev == job.EventBlocked) && cur.State.HoldsUnit() && cur.Current < len(cur.Phases) {
		id := durable.ID(cur.Phases[cur.Current].Operation)

		// A missing operation has nothing to cancel: a restore can leave a
		// job with no operation. The reconcile schedule ends such a job.
		err := tx.CancelOperation(ctx, id)
		if err != nil && !errors.Is(err, durable.ErrFinished) && !errors.Is(err, durable.ErrNotFound) {
			return fmt.Errorf("cancel %s: %w", id, err)
		}
	}

	if k, ok := followUpOf(next, ev); ok {
		return followUp(ctx, tx, next, k)
	}

	return nil
}

// followUp starts the follow-up operation of kind k of the job j.
func followUp(ctx context.Context, tx CloseTx, j *job.Job, k durable.Kind) error {
	key := job.FollowUpKey(j.ID, k)
	if k == job.KindAbandon {
		key = job.AbandonKey(j.ID, j.StateChangedAt)
	}

	req := durable.StartRequest{Key: key, Kind: k, Version: 1, Input: nil}

	if _, err := tx.StartOperation(ctx, &req); err != nil {
		return fmt.Errorf("start %s: %w", k, err)
	}

	return nil
}

// followUpOf returns the kind of the follow-up operation that the event ev
// to next starts, and false when it starts none.
func followUpOf(next *job.Job, ev job.Event) (durable.Kind, bool) {
	switch {
	case ev == job.EventDelivered && next.Delivery != nil &&
		next.Delivery.Delivery == job.DeliveryReviewRequest && next.State == job.StateAwaitingState:
		return job.KindReviewWatch, true
	case next.NeedsAbandon():
		return job.KindAbandon, true
	default:
		return "", false
	}
}

// closeJob applies EventStateObserved with the closing version v to next,
// sets its verification to pending and starts its verify operation.
func closeJob(ctx context.Context, tx CloseTx, next *job.Job, v job.StateVersion) error {
	to, err := job.Next(next.State, job.EventStateObserved)
	if err != nil {
		return err
	}

	if err := followUp(ctx, tx, next, job.KindVerify); err != nil {
		return err
	}

	closing := v
	next.State, next.Closed, next.Verification = to, &closing, job.VerificationPending

	return nil
}

// closeLate closes next on the last final state version of its unit, after
// EventMerged or EventDelivered, when that version closes it.
func closeLate(ctx context.Context, tx Tx, next *job.Job, ev job.Event) error {
	if ev != job.EventMerged && ev != job.EventDelivered {
		return nil
	}

	f, ok, err := tx.FinalVersion(ctx, next.Spec.Unit.Namespace(), next.Spec.Unit.UnitID())
	if err != nil || !ok {
		return err
	}

	v := job.StateVersion{
		Unit: next.Spec.Unit, VersionID: f.VersionID, Commit: f.Commit, Job: f.Job, At: f.At, Final: true,
	}
	if !next.ClosedBy(v) {
		return nil
	}

	return closeJob(ctx, tx, next, v)
}
