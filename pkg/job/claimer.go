package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// NamespaceReader reads a namespace for its current fence. namespace.Store
// and every SQL store adapter implement it.
type NamespaceReader interface {
	GetNamespace(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
}

// starterClasses tells whether a principal has a classification: a rule made it
// a service principal after it signed in. The claimer reads it for the starter
// of a job. The SQL store adapters implement it.
type starterClasses interface {
	// IsClassified reports whether the principal with the stable ID
	// principalID has a classification. An unknown principal has none.
	IsClassified(ctx context.Context, principalID string) (bool, error)
}

// ClaimObserver hears how many operations one Claim skipped past the bound
// maxSkippedClaims. The claimer tells it once per poll that reaches the bound,
// with the count of the operations that the poll ended or gave back. The
// server counts them, so an operator sees a poll that keeps operations from a
// runner. NoopClaimObserver is the default: a claimer that the caller gives no
// observer counts nothing.
type ClaimObserver interface {
	// SkippedClaims records that one Claim skipped n operations past the
	// bound. n is at least one.
	SkippedClaims(n int)
}

// NoopClaimObserver is the ClaimObserver that counts nothing. It is the
// default of a DurableClaimer.
type NoopClaimObserver struct{}

// SkippedClaims implements ClaimObserver. It does nothing.
func (NoopClaimObserver) SkippedClaims(int) {}

var _ ClaimObserver = NoopClaimObserver{}

// claimAttempts is how many times the claimer reads a job again after a
// concurrent change of it, before it gives the operation back.
const claimAttempts = 5

// maxSkippedClaims is how many operations one Claim ends or gives up before
// it returns durable.ErrNoWork. An operation that the poll gives back returns to
// the queue at the end of the poll, so the next poll gets it again.
const maxSkippedClaims = 64

// holdLimit is the time after which a poll that holds an operation it cannot run
// claims no other one. A slow store would otherwise keep up to maxSkippedClaims
// operations from every other server until their leases end. The shortest lease
// is 30 seconds.
const holdLimit = 5 * time.Second

// minHeld is the number of operations that a poll holds before holdLimit stops
// it: with one slow operation at the head of the queue, the poll still tries the
// next one.
const minHeld = 2

// pollCountLimit is the most matching candidates that one poll counts. The
// count runs before each runner poll, so the limit keeps its cost bounded
// when the queue is long. One poll adds at most pollCountLimit minus
// maxSkippedClaims to the counter.
const pollCountLimit = 1024

// endTimeout is the time that the end of a claim has, from its start. The end
// does not use the context of the request, so a runner that drops its
// connection cannot stop it between steps.
const endTimeout = 30 * time.Second

// reasonNoPhase is the reason of an operation that no job phase holds. The
// claimer ends such an operation failed, so it never blocks a kind.
const reasonNoPhase = "the operation does not belong to the current phase of a job"

// reasonNotRunnable is the reason of an operation whose job cannot take a
// claim, for example a job that expired while it was dispatched.
const reasonNotRunnable = "the job cannot take a claim on its current phase"

// ReasonNamespaceMissing is the reason of an operation whose job is in a
// namespace that does not exist. The claimer ends such an operation failed,
// so it never blocks a kind.
const ReasonNamespaceMissing = "the namespace of the job does not exist, so its phase cannot run"

// DurableClaimer is the Claimer over a durable.Store and a Store. A phase is
// a durable operation: the claim, its expiry and its cancel are the rules of
// package durable, and the claimer applies the matching event to the job.
//
// The end of a claim is one write. Release, Finish and the failure of a
// takeover pass the end of the durable operation in Change.End, so the store
// ends the operation and applies the event of the job in one transaction.
// That transaction checks the token of the claim and its expiry on the clock
// of the store, and the job store checks the fence, the version of the job
// and that the job is at the phase of the operation. So of several callers of
// one claim, one wins, and a holder that lost its claim to a takeover changes
// neither the operation nor the job. Nobody can see the end of the operation
// without its event, so a crash, a conflict, a stale fence or a dropped
// request leaves the phase either ended or as it was. The claim itself is two
// writes (the claim of the operation, then the event of the job): when a
// process stops between them, the claim expires and the next Claim takes the
// phase over. The event of the claim carries the claim (Change.Claim), so
// the store applies it only while the claim is the live claim of the
// operation: a claimer whose lease expired before its event gets
// ErrClaimLost from the store and leaves the operation to the holder after
// it.
//
// A claim that expires during a cancel does not leave the job canceling. The
// claimer asks for such an operation too (durable.ClaimRequest.TakeCanceled),
// and ends its phase with the rule of Release: the job ends canceled when no
// step that changes resources began, and failed when one began. The end of
// the operation commits with the event, as for a Release of a holder.
//
// Each claim meets the gates of the unit again, through the same GateGuard
// that the start of the job meets. A gate that someone saved after the start
// covers the job when a runner claims its phase. A claim that an enforced gate
// covers fails the phase in the write that ends the operation, with an audit
// entry of the refused claim. A job whose gates the guard cannot read waits, see
// waitUnread. The runner gets no phase in both cases. See gateRefusal.
//
// The first claim of a dispatched phase also reads the classification of the
// starter of the job. A starter with a classification fails the phase in the
// same way. See starterRefusal.
type DurableClaimer struct {
	jobs       Store
	operations durable.Store
	namespaces NamespaceReader
	gates      GateGuard
	// classes reads the classification of the starter of a job. A claimer with
	// a nil reader refuses each dispatched phase of a job that has a starter.
	classes   starterClasses
	applyGate ApplyClaimGate
	// revisions checks the profile revision that the execution settings of a
	// job fixed. Nil refuses a job that fixed one.
	revisions revisionCheck
	// denialAudit receives the audit entry of a denied apply.
	denialAudit DenialAuditor
	// remaining counts the resources that a destroy left.
	remaining remainingResources
	giveBacks *giveBackAudit
	// others finds another runner for a refused phase, or is nil: then every
	// runner can take the phase at once.
	others   otherRunners
	observer ClaimObserver
	// findEncryption fills the encryption record that a claim misses. A nil one
	// leaves the record unknown, and the claim is refused.
	findEncryption encryptionFinder
	pollSkipped    func(int64)
	now            func() time.Time
	log            *slog.Logger
}

var _ Claimer = (*DurableClaimer)(nil)

// ClaimerOption sets an option of a DurableClaimer.
type ClaimerOption func(*DurableClaimer)

// WithClaimerClock sets the time source of the claimer, for the time of its
// audit entries. The default is time.Now.
func WithClaimerClock(now func() time.Time) ClaimerOption {
	return func(c *DurableClaimer) { c.now = now }
}

// WithStarterClasses gives the claimer the reader of the classification of the
// starter of a job. A claimer that has no reader fails closed: it refuses each
// dispatched phase of a job that has a starter.
func WithStarterClasses(classes starterClasses) ClaimerOption {
	return func(c *DurableClaimer) { c.classes = classes }
}

// WithClaimerLogger sets the logger that records the end of a phase whose
// namespace does not exist. The default is a discard logger, so the claimer
// stays silent unless the caller passes a logger.
func WithClaimerLogger(logger *slog.Logger) ClaimerOption {
	return func(c *DurableClaimer) {
		if logger != nil {
			c.log = logger
		}
	}
}

// WithRevisionCheck gives the claimer the check of the profile revision that
// the execution settings of a job fixed. Without it, the claimer fails each
// phase of such a job.
func WithRevisionCheck(check revisionCheck) ClaimerOption {
	return func(c *DurableClaimer) { c.revisions = check }
}

// WithPollSkipCounter records the number of matching candidates after
// the poll bound. Only runner polls need this count.
func WithPollSkipCounter(add func(int64)) ClaimerOption {
	return func(c *DurableClaimer) { c.pollSkipped = add }
}

// WithClaimObserver sets the observer that hears how many operations one Claim
// skipped past the bound maxSkippedClaims. A nil observer is refused: the
// claimer keeps the no-op, so a caller that passes nil cannot turn the count
// off by mistake. The default is the no-op.
func WithClaimObserver(observer ClaimObserver) ClaimerOption {
	return func(c *DurableClaimer) {
		if observer != nil {
			c.observer = observer
		}
	}
}

// WithApplyDenialAudit gives the claimer the auditor that receives the audit
// entry of each apply that its gate denies, with the outcome denied. A claimer
// that holds the apply gate needs it: NewApplyClaimer and UseApplyGate refuse
// a claimer that has none.
func WithApplyDenialAudit(auditor DenialAuditor) ClaimerOption {
	return func(c *DurableClaimer) { c.denialAudit = auditor }
}

// ApplyClaimerConfig holds the dependencies of NewApplyClaimer. Every field is
// required.
type ApplyClaimerConfig struct {
	Jobs       Store
	Operations durable.Store
	Namespaces NamespaceReader
	Gates      GateGuard
	// Gate denies the end of an apply phase without an accepted claim.
	Gate ApplyClaimGate
	// Denials receives the audit entry of each denied apply.
	Denials DenialAuditor
}

// NewClaimer returns the claimer of the phases of jobs. namespaces gives the
// current fence of the namespace of a unit. gates tells which enforced gates
// cover the unit of a job at each claim. It is required: a claimer with a nil
// guard refuses every claim, so no phase runs past a gate that nobody checks.
// The logger of WithClaimerLogger records the end of a phase whose namespace
// does not exist.
func NewClaimer(
	jobs Store, operations durable.Store, namespaces NamespaceReader, gates GateGuard, opts ...ClaimerOption,
) *DurableClaimer {
	c := &DurableClaimer{
		jobs:           jobs,
		operations:     operations,
		namespaces:     namespaces,
		gates:          gates,
		classes:        nil,
		applyGate:      nil,
		revisions:      nil,
		denialAudit:    nil,
		remaining:      nil,
		findEncryption: nil,
		giveBacks:      nil,
		others:         nil,
		now:            time.Now,
		observer:       NoopClaimObserver{},
		pollSkipped:    nil,
		log:            slog.New(slog.DiscardHandler),
	}

	for _, o := range opts {
		o(c)
	}

	return c
}

// NewApplyClaimer returns the claimer of NewClaimer with the gate that denies
// the end of an apply phase without an accepted claim. A nil gate or a nil
// denial auditor gives ErrInvalid and no claimer, so a claimer that holds the
// gate always writes the audit entry of a denial.
func NewApplyClaimer(cfg ApplyClaimerConfig, opts ...ClaimerOption) (*DurableClaimer, error) {
	c := NewClaimer(cfg.Jobs, cfg.Operations, cfg.Namespaces, cfg.Gates, opts...)
	WithApplyDenialAudit(cfg.Denials)(c)

	if err := c.UseApplyGate(cfg.Gate); err != nil {
		return nil, err
	}

	return c, nil
}

// encryptionFinder finds out from the stored content whether the client encrypted the
// current state of unit, and stores the answer under fence. An error stores nothing.
type encryptionFinder func(ctx context.Context, unit identity.Object, fence namespace.Fence) error

// UseEncryptionFinder gives c the function that fills a missing encryption record, for
// example after a restore. It returns ErrInvalid, and leaves c as it was, for nil.
func (c *DurableClaimer) UseEncryptionFinder(
	find func(ctx context.Context, unit identity.Object, fence namespace.Fence) error,
) error {
	if find == nil {
		return fmt.Errorf("%w: no encryption finder", ErrInvalid)
	}

	c.findEncryption = find

	return nil
}

// UseApplyGate gives c the gate that denies the end of an apply phase without
// an accepted claim, for a claimer that a caller built before the gate exists.
// It returns ErrInvalid, and leaves c as it was, for a nil gate or when c has no
// denial auditor. A claimer that no caller gave a gate denies each Finish of an
// apply phase with ErrApplyClaimRequired.
func (c *DurableClaimer) UseApplyGate(gate ApplyClaimGate) error {
	if gate == nil {
		return fmt.Errorf("%w: no apply claim gate", ErrInvalid)
	}

	if c.denialAudit == nil {
		return fmt.Errorf("%w: a claimer with an apply claim gate needs a denial auditor", ErrInvalid)
	}

	c.applyGate = gate

	return nil
}

// UseOtherRunners gives c the reader that finds another runner for a phase that
// a runner refused, for a claimer that a caller built before the reader exists.
// It returns ErrInvalid, and leaves c as it was, for a nil reader. Without a
// reader, a refused phase goes back to every runner at once.
func (c *DurableClaimer) UseOtherRunners(others otherRunners) error {
	if others == nil {
		return fmt.Errorf("%w: no reader of the other runners", ErrInvalid)
	}

	c.others = others

	return nil
}

// Claim implements Claimer.
func (c *DurableClaimer) Claim(ctx context.Context, req ClaimRequest) (Assignment, error) {
	// The durable store matches the labels in the transaction of the claim,
	// so a runner that lost a label cannot take a phase that needs it.
	dreq := durable.ClaimRequest{
		Owner: req.Owner, Kinds: req.Kinds, MaxVersions: req.MaxVersions, Lease: req.Lease, TakeCanceled: true,
	}.WithLabels(req.Labels)
	if err := dreq.Validate(); err != nil {
		return Assignment{}, claimError(fmt.Errorf("claim request: %w", err))
	}

	// Take one snapshot before the first claim changes the queue. A poll
	// can return the first assignment without examining the other candidates.
	if c.pollSkipped == nil {
		return c.claimNext(ctx, dreq, 0)
	}

	n, err := c.operations.CountClaimable(ctx, dreq, pollCountLimit)
	if err != nil {
		c.log.WarnContext(ctx, "cannot count job poll candidates", slog.Any("error", err))
		return c.claimNext(ctx, dreq, 0)
	}

	return c.claimNext(ctx, dreq, n)
}

// Renew implements Claimer.
func (c *DurableClaimer) Renew(ctx context.Context, pc PhaseClaim, d time.Duration) (PhaseClaim, error) {
	if d <= 0 {
		return PhaseClaim{}, fmt.Errorf("%w: a lease must be positive", ErrInvalid)
	}

	j, err := c.jobs.Get(ctx, pc.Job)
	if err != nil {
		return PhaseClaim{}, fmt.Errorf("read job %s: %w", pc.Job, err)
	}

	err = c.checkFence(ctx, &pc, &j)
	if err != nil {
		return PhaseClaim{}, err
	}

	// Defense in depth: the restore also cancels the operation of the job, and
	// the durable store then ends the renewal. This check stays so that a
	// claim from before the restore gets no more time from an operation that
	// the restore did not reach.
	if j.EndedByRestore() {
		return PhaseClaim{}, LostClaim(&j)
	}

	claim, err := c.operations.Extend(ctx, pc.Claim, d)
	if err != nil {
		return PhaseClaim{}, claimError(err)
	}

	pc.Claim = claim

	return pc, nil
}

// Release implements Claimer. It ends the claim with the context of
// endContext, so a canceled request does not stop it. A refusal reason adds
// a Refusal to Phase.Refusals in the transaction of the release, and the third
// refusal fails the phase. Before that, the phase goes first to a runner that
// did not refuse it, when one can take it. See OthersFirst.
//
// Defense in depth: the handler of the runner API checks the reason with an
// allowlist too. This check stays so that a new caller cannot release with an
// unknown reason, and it does not rely on the handler.
func (c *DurableClaimer) Release(ctx context.Context, pc PhaseClaim, reason ReleaseReason) error {
	if !reason.Valid() {
		return fmt.Errorf("%w: unknown release reason %q", ErrInvalid, string(reason))
	}

	ctx, cancel := endContext(ctx)
	defer cancel()

	return c.end(ctx, &pc, func(j *Job) (phaseEnd, error) {
		pe := releaseEnd(j, pc.Phase, pc.Claim)
		// A phase that recorded its delivery did its work, so its end is no refusal.
		if !reason.Counts() || pe.event == EventDelivered {
			return pe, nil
		}

		pe.operation.Refusal = reason

		// A canceling job keeps its cancel: the release ends it canceled.
		if j.State == StateCanceling || pe.event == EventPhaseFailed {
			return pe, nil
		}

		if len(j.Phases[pc.Phase].Refusals)+1 >= MaxRefusals {
			pe.event = EventPhaseFailed
			pe.reason = RefusedReason(reason)
			pe.operation = OperationEnd{
				Claim: pc.Claim, Kind: EndFail, Reported: false, LeaseLost: false, Refusal: reason,
				Delay:         0,
				Avoid:         nil,
				Failure:       durable.Failure{Message: pe.reason, Final: true, RetryAfter: 0},
				UnstoredState: nil,
				NoPush:        "",
			}

			return pe, nil
		}

		pe.operation.Avoid = c.othersFirst(ctx, &pc, j)

		return pe, nil
	})
}

// Postpone implements Claimer. It ends the claim with the context of
// endContext, so a canceled request does not stop it.
func (c *DurableClaimer) Postpone(ctx context.Context, pc PhaseClaim, d time.Duration, why WaitReason) error {
	if d <= 0 || d > MaxPostpone || why != WaitGitHostBudget {
		return fmt.Errorf("%w: a phase cannot wait %s for %q", ErrInvalid, d, string(why))
	}

	ctx, cancel := endContext(ctx)
	defer cancel()

	return c.end(ctx, &pc, func(j *Job) (phaseEnd, error) {
		if j.Phases[pc.Phase].Kind != PhaseDeliver {
			return phaseEnd{}, fmt.Errorf("%w: only a deliver phase can wait for the Git host", ErrInvalid)
		}

		pe := releaseEnd(j, pc.Phase, pc.Claim)

		// A cancel ends the job now, and a failed phase does not run again.
		if pe.event == EventRelease && j.State != StateCanceling {
			pe.wait, pe.operation.Delay = why, d
		}

		return pe, nil
	})
}

// releaseEnd returns the end of the phase of j that the holder of claim gives
// back, or that a claimer finds with a requested cancel: the rule of
// AfterLostClaim with EventRelease, and Job.afterRelease for a canceling job.
// A step that changes resources and began fails the phase. A canceling job that recorded
// its delivery gets EventDelivered. Else the event is
// EventRelease, which ends a canceling job canceled and returns a running job to its
// dispatch.
func releaseEnd(j *Job, phase int, claim durable.Claim) phaseEnd {
	ev, why := j.afterRelease(AfterLostClaim(j.Spec.Steps, j.Phases[phase].Steps, EventRelease))

	if ev == EventPhaseFailed {
		return phaseEnd{
			event: ev, reason: why, delivery: nil, entries: nil, wait: WaitNone,
			operation: OperationEnd{
				Claim:    claim,
				Kind:     EndFail,
				Reported: false, LeaseLost: false, Refusal: "",
				Delay:         0,
				Avoid:         nil,
				Failure:       durable.Failure{Message: why, Final: true, RetryAfter: 0},
				UnstoredState: nil,
				NoPush:        "",
			},
		}
	}

	// The phase did its work, so its operation must not go back to a claimer, also when it
	// has no cancel request.
	kind := EndRelease
	if ev == EventDelivered {
		kind = EndComplete
	}

	return phaseEnd{
		event: ev, reason: why, delivery: nil, entries: nil, wait: WaitNone,
		operation: OperationEnd{
			Claim:         claim,
			Kind:          kind,
			Reported:      false,
			LeaseLost:     false,
			Refusal:       "",
			Delay:         0,
			Avoid:         nil,
			Failure:       noFailure(),
			UnstoredState: nil,
			NoPush:        "",
		},
	}
}

// succeededPhase returns the event of a phase that succeeded with the event ev. When a
// person canceled the job and nothing changed, the job ends canceled, also when its last
// phase still finished. The phase keeps its plan.
func (j *Job) succeededPhase(ev Event) Event {
	if ev == EventLastPhaseDone && j.State == StateCanceling && !j.ChangeBegan() {
		return EventPhaseDone
	}

	return ev
}

// Finish implements Claimer. It ends the claim with the context of
// endContext, so a canceled request does not stop it. It returns ErrInvalid
// for a successful end of a deliver phase while the job has no delivery: the
// write-back executor calls Recorder.Delivered first. It returns
// ErrUnprovenSuccess for a success that the step records or the stored plan do not
// support. The refusal is not a failure of the tool: the claim stays as it is, and its loss or
// its release ends the phase with the rule of AfterLostClaim.
//
// Defense in depth: the session layer checks these records too. The check
// here stays so that a new caller cannot report a success that did not happen.
//
// Defense in depth: the session layer in internal/api/runnerapi denies the
// apply start without an accepted claim too. This guard does not rely on it:
// it denies the end of the apply even when the session layer is removed.
func (c *DurableClaimer) Finish(ctx context.Context, pc PhaseClaim, o Outcome) error {
	ctx, cancel := endContext(ctx)
	defer cancel()

	j, err := c.jobs.Get(ctx, pc.Job)
	if err != nil {
		return fmt.Errorf("read job %s: %w", pc.Job, err)
	}

	kind, err := phaseKindOf(&j, pc)
	if err != nil {
		return err
	}

	if err := c.requireApplyClaim(ctx, pc, kind); err != nil {
		return err
	}

	return c.end(ctx, &pc, func(j *Job) (phaseEnd, error) {
		return c.finishEnd(ctx, j, pc, o)
	})
}

// Blocker moves a job to the state blocked after the server refused its
// claim. DurableClaimer implements it. The methods have the rules that its
// documentation tells.
type Blocker interface {
	Block(ctx context.Context, id ID, blockerClaimID, address string, fence namespace.Fence) error
	BlockForCase(ctx context.Context, id ID, blockerClaimID, strictCase string, fence namespace.Fence) error
}

var _ Blocker = (*DurableClaimer)(nil)

// blockAddressChars is the count of characters of the address that BlockReason
// keeps. The raw address is in the audit change of the refusal.
const blockAddressChars = 64

// blockFallbackReason is the Job.Reason that Block uses when BlockReason is not
// a valid audit reason.
const blockFallbackReason = "claim overlaps another claim"

// BlockReason returns the Job.Reason of a job that the claim blockerClaimID
// blocks at the address. It is display text only. No code parses it. The text
// holds a safe form of the address: printable ASCII only, with each other
// character shown as "?", and cut at blockAddressChars characters with the
// marker "...". The raw address is never in the reason.
func BlockReason(blockerClaimID, address string) string {
	return "claim " + blockerClaimID + " overlaps " + safeBlockText(address)
}

// BlockCaseReason returns the Job.Reason of a job that takes turns with the
// claim blockerClaimID for the strict case. It has the rules of BlockReason.
func BlockCaseReason(blockerClaimID, strictCase string) string {
	return "takes turns with claim " + blockerClaimID + ", case " + safeBlockText(strictCase)
}

// UnitHeldError is the refusal of the claim of an apply phase: another holder has
// the workspace. It matches ErrUnitHeld.
type UnitHeldError struct {
	// Claim is the live claim of the holder, or empty for the lock of the
	// workspace.
	Claim string
	// Job is the job of the claim, or empty for a person with the local wrapper.
	Job ID
	// Holder is the subject that has the claim or the lock.
	Holder string
}

// Error names the holder, in the safe form of BlockReason. It is the reason of the
// blocked job.
func (e *UnitHeldError) Error() string {
	switch {
	case e.Claim == "":
		return "the workspace is locked by " + safeBlockText(e.Holder)
	case e.Job != "":
		return "claim " + e.Claim + " of job " + safeBlockText(string(e.Job)) + " holds the workspace"
	default:
		return "claim " + e.Claim + " of " + safeBlockText(e.Holder) + " holds the workspace"
	}
}

// Is reports whether the target is ErrUnitHeld.
func (e *UnitHeldError) Is(target error) bool { return target == ErrUnitHeld }

// safeBlockText returns the safe form of a text for a block reason.
func safeBlockText(text string) string {
	var b strings.Builder

	n := 0

	for _, r := range text {
		// Defense in depth: this cut stays so that a long address never makes a long
		// reason. It does not rely on the checks of the address in the handler and
		// the registry, or on the bound of auditSafeBlockReason.
		if n == blockAddressChars {
			b.WriteString("...")

			break
		}

		if r < ' ' || r > '~' {
			r = '?'
		}

		b.WriteRune(r)

		n++
	}

	return b.String()
}

// auditSafeBlockReason returns a block reason bounded to audit.MaxReasonLen
// characters. A reason that the audit log still refuses becomes
// blockFallbackReason, so that Block does not fail for the content of an
// address or an ID.
func auditSafeBlockReason(reason string) string {
	// Defense in depth: this bound stays so that a long blocker claim ID keeps the
	// reason valid. It does not rely on the cut of the address in BlockReason or
	// on the fixed text below.
	if utf8.RuneCountInString(reason) > audit.MaxReasonLen {
		reason = string([]rune(reason)[:audit.MaxReasonLen])
	}

	// Defense in depth: this fallback stays so that a reason that the audit log
	// refuses never makes Block fail. It does not rely on the cut, on the bound,
	// or on the checks of the claim ID and the address in the registry.
	if audit.ValidateReason(reason) != nil {
		return blockFallbackReason
	}

	return reason
}

// Block moves the dispatched or running job id to the terminal state blocked,
// because the server refused its claim: the claim blockerClaimID holds the
// address. The event, its audit entry (outcome denied, actor the server) and
// the end of the durable operation of the current phase commit in one
// transaction of the job store. The operation ends as for a cancel, so no
// operation stays open, and no provider call follows. Job.Reason is
// BlockReason, bounded to audit.MaxReasonLen characters; a reason that the
// audit log refuses becomes a fixed text, so the content of an address never
// makes Block fail. fence is the current fence of the namespace of the job.
//
// A job that is blocked or in another terminal state is not changed, and Block
// returns nil: a retry of a refusal is safe. A job in a state that cannot be
// blocked (for example queued) gives ErrTransition. Block returns ErrInvalid
// for an empty blockerClaimID or address.
func (c *DurableClaimer) Block(
	ctx context.Context, id ID, blockerClaimID, address string, fence namespace.Fence,
) error {
	// Defense in depth: the registry stores a refused claim with a blocker and an
	// address, and the handler passes them. This check stays so that a new caller
	// cannot block a job with a reason that names nothing.
	if blockerClaimID == "" || address == "" {
		return fmt.Errorf("%w: a block needs the blocking claim and the address", ErrInvalid)
	}

	return c.storeBlock(ctx, id, BlockReason(blockerClaimID, address), fence)
}

// BlockForCase blocks the job id as Block does, when the refused claim shares
// no address with the claim blockerClaimID and takes turns with it for the
// strict case. Job.Reason is BlockCaseReason. It returns ErrInvalid for an
// empty blockerClaimID or strictCase.
func (c *DurableClaimer) BlockForCase(
	ctx context.Context, id ID, blockerClaimID, strictCase string, fence namespace.Fence,
) error {
	// Defense in depth: the registry stores a refused claim with a blocker and a
	// case, and the handler passes them. This check stays so that a new caller
	// cannot block a job with a reason that names nothing.
	if blockerClaimID == "" || strictCase == "" {
		return fmt.Errorf("%w: a block needs the blocking claim and the case", ErrInvalid)
	}

	return c.storeBlock(ctx, id, BlockCaseReason(blockerClaimID, strictCase), fence)
}

func (c *DurableClaimer) finishEnd(ctx context.Context, j *Job, pc PhaseClaim, o Outcome) (phaseEnd, error) {
	proven, err := c.provenOutcome(ctx, j, &pc, o)
	if err != nil {
		return phaseEnd{}, err
	}

	ev := FinishEvent(j.Phases[pc.Phase].Kind, pc.Phase == len(j.Phases)-1, proven)

	var delivery *DeliveryResult

	if ev == EventDelivered {
		if j.Delivery == nil {
			return phaseEnd{}, fmt.Errorf("%w: job %s ended its deliver phase before it recorded the delivery",
				ErrInvalid, j.ID)
		}

		d := *j.Delivery
		delivery = &d
	}

	if proven.Succeeded {
		return phaseEnd{
			event: j.succeededPhase(ev), reason: proven.Message, delivery: delivery, entries: nil, wait: WaitNone,
			operation: OperationEnd{
				Claim:   pc.Claim,
				Kind:    EndComplete,
				Refusal: "", Reported: true, LeaseLost: o.LeaseLost, NoPush: "",
				Delay:   0,
				Avoid:   nil,
				Failure: noFailure(), UnstoredState: o.UnstoredState,
			},
		}, nil
	}

	reason := proven.Message
	if reason == "" {
		reason = "the executor reported that the phase failed"
	}

	ev, why := j.failedPhase(reason)

	return phaseEnd{
		event: ev, reason: why, delivery: nil, entries: nil, wait: WaitNone,
		operation: OperationEnd{
			Claim:   pc.Claim,
			Kind:    EndFail,
			Refusal: "", Reported: true, LeaseLost: o.LeaseLost, NoPush: "",
			Delay:         0,
			Avoid:         nil,
			Failure:       durable.Failure{Message: reason, Final: true, RetryAfter: 0},
			UnstoredState: o.UnstoredState,
		},
	}, nil
}

// storeBlock moves the job id to the state blocked with the safe form of the reason.
func (c *DurableClaimer) storeBlock(ctx context.Context, id ID, text string, fence namespace.Fence) error {
	reason := auditSafeBlockReason(text)

	ctx, cancel := endContext(ctx)
	defer cancel()

	var lastErr error

	for range claimAttempts {
		j, err := c.jobs.Get(ctx, id)
		if err != nil {
			return fmt.Errorf("read job %s: %w", id, err)
		}

		// Defense in depth: the job store checks the fence in the transaction of
		// the event. This check of the fence and of the namespace ID of the job
		// stays so that a stale fence stops here too.
		current, err := c.fence(ctx, &j)
		if err != nil {
			return err
		}

		if current != fence {
			return fmt.Errorf("block job %s: %w", id, namespace.ErrFenced)
		}

		if j.State.Terminal() {
			return nil
		}

		_, err = c.jobs.Apply(ctx, Change{
			Job: id, Version: j.Version, Event: EventBlocked, Wait: WaitNone, Reason: reason, Dispatch: nil,
			PlanNotBefore: time.Time{}, Executor: "", Claim: nil, Delivery: nil, MergedAt: time.Time{},
			Approval: nil, End: nil,
		}, fence, []audit.Entry{c.blockEntry(&j, reason)})
		if errors.Is(err, ErrConflict) {
			lastErr = err

			continue
		}

		if err != nil {
			return fmt.Errorf("block job %s: %w", id, err)
		}

		return nil
	}

	return fmt.Errorf("block job %s: %w", id, lastErr)
}

// othersFirst returns the runners that refused the phase of pc, with the runner
// of pc, when another runner can take it. It returns no runner when none can, and
// when it cannot read the runners: a phase never waits because of that read.
func (c *DurableClaimer) othersFirst(ctx context.Context, pc *PhaseClaim, j *Job) *durable.Avoidance {
	nobody := &durable.Avoidance{Owners: nil, For: 0}

	if c.others == nil {
		return nobody
	}

	refused := []string{pc.Claim.Owner}

	for _, r := range j.Phases[pc.Phase].Refusals {
		if !slices.Contains(refused, r.Runner) {
			refused = append(refused, r.Runner)
		}
	}

	found, err := c.others.OtherRunner(ctx, pc.Claim.Owner, refused, &j.Spec)
	if err != nil {
		c.log.WarnContext(ctx, "cannot read the other runners for a refused phase, so each runner can take it",
			slog.String("job", string(pc.Job)), slog.String("runner", pc.Claim.Owner), slog.Any("error", err))

		return nobody
	}

	if !found {
		return nobody
	}

	return &durable.Avoidance{Owners: refused, For: OthersFirst}
}

// claimNext claims one operation that can run. It gives back the operations that
// it could not run only at the end: the store orders the queue by age, so an
// operation that is given back at once is the next one again, and one job that
// no poll can read would stop every job behind it. The limit is one poll: with
// maxSkippedClaims such jobs at the head of the queue, no poll gets behind them.
//
// queued is the number of operations before the poll, or 0 to count no poll. A
// poll that finds no other work returns the cause of the first operation that
// it could not run, so a store that fails is not reported as an empty queue.
func (c *DurableClaimer) claimNext(ctx context.Context, dreq durable.ClaimRequest, queued int64) (Assignment, error) {
	var held []*heldError

	a, err := c.claimRunnable(ctx, dreq, &held)
	if queued > maxSkippedClaims && (err == nil || errors.Is(err, durable.ErrNoWork)) {
		c.pollSkipped(queued - maxSkippedClaims)
	}

	given := c.giveBackAll(ctx, held)
	if given != nil && errors.Is(err, durable.ErrNoWork) {
		return Assignment{}, given
	}

	return a, err
}

// claimRunnable tries up to maxSkippedClaims operations for one poll. It adds
// each one that it cannot run now to held.
func (c *DurableClaimer) claimRunnable(
	ctx context.Context, dreq durable.ClaimRequest, held *[]*heldError,
) (Assignment, error) {
	last := ""
	start := c.now()

	for range maxSkippedClaims {
		if held := len(*held); held >= minHeld && c.now().Sub(start) >= holdLimit {
			c.log.WarnContext(
				ctx,
				"the claim stopped: the stores are slow, and the poll holds operations that it cannot run",
				slog.Int("held", held),
				slog.Duration("limit", holdLimit),
			)

			return Assignment{}, claimError(fmt.Errorf("claim: %d operations held: %w", held, durable.ErrNoWork))
		}

		if err := ctx.Err(); err != nil {
			return Assignment{}, fmt.Errorf("claim: %w", err)
		}

		op, err := c.operations.Claim(ctx, dreq)
		if err != nil {
			return Assignment{}, claimError(err)
		}

		a, ok, err := c.assign(ctx, &op)

		if h, unrunnable := errors.AsType[*heldError](err); unrunnable {
			*held = append(*held, h)
		} else if err != nil {
			return Assignment{}, err
		}

		if ok {
			return a, nil
		}

		last = string(op.ID)
		c.logSkipped(ctx, &op)
	}

	// The bound is the only reason to count: a poll that ends on a claim, a
	// context or a store error did not reach it.
	c.recordSkipped(ctx, maxSkippedClaims, last)

	return Assignment{}, claimError(fmt.Errorf("claim: %d operations skipped: %w", maxSkippedClaims, durable.ErrNoWork))
}

// checkOutcome refuses a success that the step records or the stored plan of j do
// not support. It
// returns ErrClaimLost when another claim replaced pc: the holder of a replaced
// claim has no end records under the current claim, and it must learn that it
// lost the phase.
func (c *DurableClaimer) checkOutcome(ctx context.Context, j *Job, pc *PhaseClaim, o Outcome) error {
	if err := o.UnstoredState.Validate(); err != nil {
		return err
	}

	if !o.Succeeded {
		return nil
	}

	refusal := CheckSuccess(j, pc.Phase, pc.Claim.Token)
	if refusal == nil {
		return nil
	}

	op, err := c.operations.Get(ctx, pc.Claim.Operation)
	if err != nil {
		return fmt.Errorf("read the operation of job %s: %w", pc.Job, claimError(err))
	}

	if op.State != durable.StateRunning || op.Claim.Token != pc.Claim.Token || op.Claim.Owner != pc.Claim.Owner {
		return fmt.Errorf("%w: %w: job %s", ErrClaimLost, durable.ErrClaimLost, pc.Job)
	}

	// The unproven success cannot end the phase, but the verified
	// holder's loss report must still fence an already started change.
	if store, ok := c.jobs.(leaseLossReporter); ok && o.LeaseLost && errors.Is(refusal, ErrUnprovenSuccess) {
		if lossErr := store.ReportLeaseLoss(ctx, *pc); lossErr != nil {
			return fmt.Errorf("record the reported lease loss: %w", lossErr)
		}
	}

	return refusal
}

type leaseLossReporter interface {
	ReportLeaseLoss(ctx context.Context, pc PhaseClaim) error
}

// requireApplyClaim denies the end of an apply phase without an accepted
// claim. See checkApplyClaim.
func (c *DurableClaimer) requireApplyClaim(ctx context.Context, pc PhaseClaim, kind PhaseKind) error {
	return checkApplyClaim(ctx, &applyGuard{
		gate: c.applyGate, jobs: c.jobs, audit: c.denialAudit, now: c.now, log: c.log,
	}, pc, kind)
}

// blockEntry returns the audit entry of the refusal that blocks j. The server
// is the actor, and the reason names the blocking claim and the address.
func (c *DurableClaimer) blockEntry(j *Job, reason string) audit.Entry {
	unit := j.Spec.Unit

	return audit.Entry{
		At: c.now().UTC(), Namespace: unit.Namespace(), Subject: history.ServerSubject, IDPSubject: "", TokenID: "",
		Action: string(ActionRunnerClaim), Object: unit.String(), Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeDenied, RequestID: "", ObjectID: unit.UnitID(), PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: audit.PrincipalKindService, JobID: string(j.ID), Reason: reason,
		Origin: nil,
	}
}

// endContext returns a context that outlives the request of ctx and has the
// time of endTimeout.
func endContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), endTimeout)
}

// noFailure is the failure of an end that is not a failure.
func noFailure() durable.Failure {
	return durable.Failure{Message: "", Final: false, RetryAfter: 0}
}

// phaseEnd is how a phase ends: the event of the job, its reason and delivery,
// and the end of the durable operation that commits with it.
type phaseEnd struct {
	event  Event
	reason string
	// wait is the reason of a phase that waits before its next claim.
	wait      WaitReason
	delivery  *DeliveryResult
	operation OperationEnd
	// entries are the audit entries that commit with the end, or nil.
	entries []audit.Entry
}

// end ends the claim pc in one write. plan returns the end for the job as it
// reads it. The store ends the durable operation and applies the event in
// one transaction, bound to the claim of pc. A concurrent change of the job,
// for example a cancel or a step record of the holder, makes the claimer read
// the job again and plan again.
func (c *DurableClaimer) end(ctx context.Context, pc *PhaseClaim, plan func(j *Job) (phaseEnd, error)) error {
	var lastErr error

	for range claimAttempts {
		j, err := c.running(ctx, pc)
		if err != nil {
			return err
		}

		pe, err := plan(&j)
		if err != nil {
			return err
		}

		_, err = c.jobs.Apply(ctx, Change{
			Job:           pc.Job,
			Version:       j.Version,
			Event:         pe.event,
			Wait:          pe.wait,
			Reason:        pe.reason,
			Dispatch:      nil,
			PlanNotBefore: time.Time{},
			Executor:      "",
			Claim:         nil,
			Delivery:      pe.delivery,
			MergedAt:      time.Time{},
			Approval:      nil,
			End:           &pe.operation,
		}, pc.Fence, nil)
		if errors.Is(err, ErrConflict) {
			lastErr = err

			continue
		}

		if err != nil {
			return fmt.Errorf("end phase %d of job %s with %s: %w", pc.Phase, pc.Job, pe.event, claimError(err))
		}

		return nil
	}

	return fmt.Errorf("end phase %d of job %s: %w", pc.Phase, pc.Job, lastErr)
}

// errRetryClaim marks a claim attempt that read a job which changed before
// the event: the claimer reads the job again.
var errRetryClaim = errors.New("job changed while it was claimed")

// logSkipped logs one operation that the poll skipped, with the job that the
// operation belongs to. A reader can then find each job that the poll could not
// start. The job is empty for an operation that names no job.
func (c *DurableClaimer) logSkipped(ctx context.Context, op *durable.Operation) {
	jobRef := ""

	if id, _, ok := parsePhaseKey(op.Key); ok {
		jobRef = string(id)
	}

	c.log.WarnContext(ctx, "the claim skipped an operation",
		slog.String("operation", string(op.ID)), slog.String("job", jobRef))
}

// recordSkipped tells the observer and the log that one Claim skipped n
// operations past the bound. The operation is the last one that the poll
// skipped, so a reader can find the job that the poll could not start.
func (c *DurableClaimer) recordSkipped(ctx context.Context, n int, operation string) {
	c.observer.SkippedClaims(n)
	c.log.WarnContext(ctx, "the claim gave up after the bound of skipped operations",
		slog.Int("skipped", n), slog.Int("bound", maxSkippedClaims), slog.String("operation", operation))
}

// assign moves the job of the claimed operation op to running. It reports
// false when the claim does not run a phase: the operation belongs to no
// phase, the job moved on, or the takeover rule failed the phase. Claim then
// looks for another operation.
func (c *DurableClaimer) assign(ctx context.Context, op *durable.Operation) (Assignment, bool, error) {
	id, phase, ok := parsePhaseKey(op.Key)
	if !ok {
		return Assignment{}, false, c.endOperation(ctx, op.Claim, id, reasonNoPhase)
	}

	var lastErr error

	for range claimAttempts {
		a, ok, err := c.claimOnce(ctx, op, id, phase)
		if errors.Is(err, errRetryClaim) {
			lastErr = err

			continue
		}

		return a, ok, err
	}

	return Assignment{}, false, hold(op.Claim, id, GiveBackJobUnwritten, lastErr)
}

// claimOnce reads the job id and applies the event of the claim of op to it.
// It returns errRetryClaim when the job or its fence changed since the read.
func (c *DurableClaimer) claimOnce(
	ctx context.Context, op *durable.Operation, id ID, phase int,
) (Assignment, bool, error) {
	var none Assignment

	j, err := c.jobs.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return none, false, c.endOperation(ctx, op.Claim, id, reasonNoPhase)
	}

	if err != nil {
		return none, false, hold(op.Claim, id, GiveBackJobUnread, err)
	}

	if j.Current != phase || phase >= len(j.Phases) || j.Phases[phase].Operation != string(op.ID) {
		return none, false, c.endOperation(ctx, op.Claim, id, reasonNoPhase)
	}

	ev, why, ok := claimEvent(&j)
	if !ok {
		return c.endUnrunnable(ctx, op, &j)
	}

	fence, err := c.fence(ctx, &j)
	if err != nil {
		return none, false, c.giveBackOrEnd(ctx, &j, op.Claim, err)
	}

	if ev == EventPhaseFailed {
		pe := phaseEnd{
			event: ev, reason: why, delivery: nil,
			// The claim is refused, because its run would repeat a change. The
			// entry commits with the end of the phase.
			entries: []audit.Entry{c.claimEntry(op, &j, audit.OutcomeDenied, why)}, wait: WaitNone,
			operation: OperationEnd{
				Claim:    op.Claim,
				Kind:     EndFail,
				Reported: false, LeaseLost: false, Refusal: "",
				Delay:         0,
				Avoid:         nil,
				Failure:       durable.Failure{Message: why, Final: true, RetryAfter: 0},
				UnstoredState: nil,
				NoPush:        "",
			},
		}

		return none, false, c.endPhase(ctx, op.Claim, &j, fence, pe)
	}

	pe, refused, err := c.claimRefusal(ctx, op, &j)
	if err != nil {
		// The server could not read the gates or the profile revision. No claim
		// runs without a read, and the phase stays unclaimed, so that a later
		// poll reads them again.
		if errors.Is(err, errGatesUnread) {
			return none, false, holdUnread(op, &j, fence, err)
		}

		return none, false, hold(op.Claim, j.ID, unreadCode(err), err)
	}

	if refused {
		return none, false, c.endPhase(ctx, op.Claim, &j, fence, pe)
	}

	return c.applyClaim(ctx, op, &j, fence)
}

const (
	// reasonStarterClassified is the reason of a claim that is refused because
	// the starter of the job has a classification.
	reasonStarterClassified = "the claim is refused: the principal that started the job has a classification " +
		"as a service principal"
	// reasonNoStarterClasses is the reason of a claim on a claimer with no
	// reader of the classifications.
	reasonNoStarterClasses = "the claim is refused: the server cannot check the classification of the principal " +
		"that started the job"
	// reasonStarterUnread is the text of the log and of the error of a claim
	// whose starter cannot be read.
	reasonStarterUnread = "the claim is refused: the classification of the principal that started the job " +
		"cannot be read"
)

// errStarterUnread is the error of a claim whose starter cannot be read. It
// holds no text of the cause, which only the log shows.
var errStarterUnread = errors.New(reasonStarterUnread)

// starterRefusal checks the starter of j before the claim op runs a dispatched
// phase. It returns true and the end of the phase, with the audit entry of the
// refused claim, when the starter has a classification. A job that waited for a
// runner, an approval or a state meets this check when its next phase is
// claimed. The takeover of a running phase does not meet it: a phase that runs
// goes on to its end. A job with no starter record has nothing to check.
//
// Defense in depth: a classification ends the sessions and the tokens of the
// principal, and a trigger refuses a saver that has one. This check stays so
// that a job that the principal started before starts no more phases, and it
// does not rely on either of them.
func (c *DurableClaimer) starterRefusal(ctx context.Context, op *durable.Operation, j *Job) (phaseEnd, bool, error) {
	if j.State != StateDispatched || j.StartedByID == "" {
		return noPhaseEnd(op), false, nil
	}

	if c.classes == nil {
		return c.refuseClaim(op, j, reasonNoStarterClasses), true, nil
	}

	classified, err := c.classes.IsClassified(ctx, j.StartedByID)
	if err != nil {
		// The log is the only place that holds the cause, as for the gates.
		c.log.ErrorContext(ctx, reasonStarterUnread,
			slog.String("job", logText(string(j.ID))), slog.String("unit", logText(j.Spec.Unit.String())),
			slog.String("error", logText(err.Error())))

		return noPhaseEnd(op), false, errStarterUnread
	}

	if classified {
		return c.refuseClaim(op, j, reasonStarterClassified), true, nil
	}

	return noPhaseEnd(op), false, nil
}

// refuseClaim returns the end of the phase of j that the claim op does not run,
// with the audit entry of the refused claim.
func (c *DurableClaimer) refuseClaim(op *durable.Operation, j *Job, reason string) phaseEnd {
	return phaseEnd{
		event: EventPhaseFailed, reason: reason, delivery: nil,
		operation: OperationEnd{
			Claim:   op.Claim,
			Kind:    EndFail,
			Refusal: "", Avoid: nil,
			Reported: false, LeaseLost: false, UnstoredState: nil,
			Failure: durable.Failure{Message: reason, Final: true, RetryAfter: 0}, Delay: 0, NoPush: "",
		},
		entries: []audit.Entry{c.claimEntry(op, j, audit.OutcomeDenied, reason)}, wait: "",
	}
}

// The reasons of a claim that the gates refuse. Each is the reason of the
// failed phase and of the audit entry of the refused claim.
const (
	// reasonNoGateGuard is the reason of a claim on a claimer with no guard.
	reasonNoGateGuard = "the claim is refused: the server has no gate guard, so it cannot check the gates of the unit"
	// reasonGatesUnread is the text of the log and of the error of a claim
	// whose gates the guard cannot read.
	reasonGatesUnread = "the claim is refused: the gates of the unit cannot be read"
	// reasonGateCovers starts the reason of a claim that an enforced gate
	// covers, and of a job that needs a part that the server does not have. The
	// text of the error follows it.
	reasonGateCovers = "the claim is refused: "
	// maxNamedGates is the most gates that the reason of a refused claim names.
	maxNamedGates = 10
)

// errGatesUnread is the error of a claim whose gates the guard cannot read. It
// holds no text of the cause, which only the log shows.
var errGatesUnread = errors.New(reasonGatesUnread)

// errRevisionUnread is the error of a claim whose profile revision the server
// cannot read. The log has the cause.
var errRevisionUnread = errors.New("the server cannot read the profile revision of the job")

// unreadCode returns the code of the give-back for err, an error of claimRefusal.
func unreadCode(err error) string {
	if errors.Is(err, errStarterUnread) {
		return GiveBackStarterUnread
	}

	if errors.Is(err, errRevisionUnread) {
		return GiveBackRevisionUnread
	}

	return GiveBackGatesUnread
}

// claimRefusal checks what can refuse the claim op of the current phase of j: the
// gates of its unit, then the profile revision of its execution settings. It returns
// true and the end of the phase for a refusal.
func (c *DurableClaimer) claimRefusal(ctx context.Context, op *durable.Operation, j *Job) (phaseEnd, bool, error) {
	pe, refused, err := c.gateRefusal(ctx, op, j)
	if err != nil || refused {
		return pe, refused, err
	}

	pe, refused, err = c.revisionRefusal(ctx, op, j)
	if err != nil || refused {
		return pe, refused, err
	}

	return c.starterRefusal(ctx, op, j)
}

// noPhaseEnd is the answer of a check that does not refuse the claim op.
func noPhaseEnd(op *durable.Operation) phaseEnd {
	return phaseEnd{
		event:    "",
		reason:   "",
		delivery: nil,
		wait:     WaitNone,
		entries:  nil,
		operation: OperationEnd{
			Claim:         op.Claim,
			Kind:          "",
			Reported:      false,
			LeaseLost:     false,
			Refusal:       "",
			Delay:         0,
			Avoid:         nil,
			Failure:       noFailure(),
			UnstoredState: nil,
			NoPush:        "",
		},
	}
}

// refusedPhase is the end of the phase of a refused claim op. The entry commits with it.
func refusedPhase(op *durable.Operation, reason string, e audit.Entry) phaseEnd {
	return phaseEnd{
		event: EventPhaseFailed, reason: reason, delivery: nil, wait: WaitNone,
		operation: OperationEnd{
			Claim:    op.Claim,
			Kind:     EndFail,
			Reported: false, LeaseLost: false, Refusal: "", Delay: 0, Avoid: nil,
			Failure:       durable.Failure{Message: reason, Final: true, RetryAfter: 0},
			UnstoredState: nil,
			NoPush:        "",
		},
		entries: []audit.Entry{e},
	}
}

// gateRefusal checks the gates of the unit of j before the claim op runs its
// phase. It returns true and the end of the phase, with the audit entry of
// the refused claim, when an enforced gate covers the job or when the claimer has no
// guard. It returns an error when the guard cannot answer, and the caller then runs no phase.
// The job token of the phase passes state.write with no evaluation, so this
// check is the only one between a gate saved after the start and the run of
// the phase. It fails closed: any answer but an empty list refuses.
//
// Defense in depth: the start of the job checks the same gates. This check
// stays so that a gate saved after the start, or a job that some other path
// stored, still stops at the claim, and it does not rely on the start check.
func (c *DurableClaimer) gateRefusal(ctx context.Context, op *durable.Operation, j *Job) (phaseEnd, bool, error) {
	reason, refused, err := c.gateReason(ctx, op, j)
	if err != nil || !refused {
		return noPhaseEnd(op), false, err
	}

	return refusedPhase(op, reason, c.claimEntry(op, j, audit.OutcomeDenied, reason)), true, nil
}

// urlUserinfo matches the user information of a URL in a text: the part
// from "://" to the "@" of the host.
var urlUserinfo = regexp.MustCompile(`://[^/@\s]*@`)

// logText returns s as one line for a log value, with the user information of
// each URL in it replaced. The text of a guard error can hold the connection
// string of a driver with its password, and any value can hold CR or LF that
// would start a false line in a log handler that does not quote.
//
// Defense in depth: the slog handlers of the server quote a value with a
// control character, and the stores do not put a password in an error. This
// function stays so that a handler that writes raw text, or a driver error
// that names a connection string, does not rely on either.
func logText(s string) string {
	s = urlUserinfo.ReplaceAllString(s, "://redacted@")

	return strings.Map(func(r rune) rune {
		if ident.IsHiddenRune(r) {
			return '?'
		}

		return r
	}, s)
}

// claimChanges reports whether the claim op of a phase of j can change real resources
// or state. A deliver phase belongs to the server, which claims it with the kind of a
// write-back. A runner that claims one could run any step in it, so that claim counts
// as a change.
func claimChanges(op *durable.Operation, j *Job) bool {
	deliver := slices.ContainsFunc(j.Phases, func(p Phase) bool { return p.Kind == PhaseDeliver })

	return j.ChangesResources() || (deliver && op.Kind != KindWriteBack)
}

// missingReason returns the reason of the refusal of a claim that can change
// resources while the server has a part missing, and an empty string when it has
// each part.
func (c *DurableClaimer) missingReason() string {
	if err := c.gates.MissingParts(); err != nil {
		return reasonGateCovers + err.Error()
	}

	return ""
}

// undecidedReason returns the reason of the refusal of an apply phase whose plan
// has no allowing decision, and an empty string for each other phase. Only a
// valid decision names its record, whose ID is checked. A decision that is not
// valid can hold any text, which only the log shows: an audit reason that is too
// long would keep the phase from its end.
func (c *DurableClaimer) undecidedReason(ctx context.Context, j *Job) string {
	err := CheckPlanDecision(j)

	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrPlanDenied), errors.Is(err, ErrPlanHeld):
		return reasonGateCovers + err.Error()
	default:
		c.log.WarnContext(ctx, "the claim is refused: the plan has no decision",
			slog.String("job", logText(string(j.ID))), slog.String("error", logText(err.Error())))

		return reasonGateCovers + ErrPlanUndecided.Error()
	}
}

// gateReason asks the guard for the enforced gates of the unit of j. It
// returns the reason of the refusal and true when the claim must not run, also
// for an apply phase whose plan has no allowing decision.
// When the guard cannot read the gates, it logs the cause at error level and
// returns an error: the claim must not run, and the job does not fail for an
// error that a later poll may not meet.
func (c *DurableClaimer) gateReason(ctx context.Context, op *durable.Operation, j *Job) (string, bool, error) {
	if c.gates == nil {
		return j.withPush(reasonNoGateGuard), true, nil
	}

	// Defense in depth: the start of the job refuses the same job. This check
	// stays so that a job that some other path stored, for example a restore or
	// a server of another version, never runs without the missing part. It does
	// not rely on the start.
	changes := claimChanges(op, j)

	if missing := c.missingReason(); changes && missing != "" {
		return missing, true, nil
	}

	// Defense in depth: the store refuses the claim too, but then the job keeps
	// its unit and each poll meets it again. This check ends the phase with a
	// denied entry. It does not rely on the store or on the dispatch.
	if reason := c.undecidedReason(ctx, j); reason != "" {
		return reason, true, nil
	}

	enforced, err := c.gates.Enforced(ctx, j.Spec.Unit)
	if err != nil {
		// The log is the only place that holds the cause: it may hold detail
		// of a driver, so neither the job nor the audit entry shows it.
		c.log.ErrorContext(ctx, reasonGatesUnread,
			slog.String("job", logText(string(j.ID))), slog.String("unit", logText(j.Spec.Unit.String())),
			slog.String("error", logText(err.Error())))

		return "", false, errGatesUnread
	}

	if !changes {
		enforced = gatesOfPlan(enforced)
	}

	if len(enforced) > 0 {
		return gatesReason(enforced, j), true, nil
	}

	return "", false, nil
}

// gatesReason returns the reason of a claim of j that the gates refuse. It names
// as many of them as fit in audit.MaxReasonLen characters, and counts the rest.
// The end of the job commits together with its audit entry. So a reason that the
// audit log refuses would keep the job in front of the queue. An earlier claim can
// have made a push before it gave the phase back, and that text always stays.
func gatesReason(gates []EnforcedGate, j *Job) string {
	for n := min(len(gates), maxNamedGates); n > 0; n-- {
		reason := reasonGateCovers + (&GateError{Gates: gates[:n]}).Error()
		if n < len(gates) {
			reason += fmt.Sprintf("; more gates that cover the unit: %d", len(gates)-n)
		}

		// Defense in depth: the gate service checks the ID and the scope of a gate.
		// This check stays so that a stored gate with a different text cannot make
		// the refusal fail.
		if reason = j.withPush(reason); audit.ValidateReason(reason) == nil {
			return reason
		}
	}

	return j.withPush(fmt.Sprintf("%s%s: %d", reasonGateCovers, ErrGateEnforced, len(gates)))
}

// revisionRefusal returns the end of the phase and true when the profile revision
// that the execution settings of j fixed cannot be used any more. Each phase passes
// here before its first step, so a revision that was retracted after the start never
// runs. The job ends, because another claim would find the same revision. The audit
// entry names the server as the subject, the source and the revision: no request of
// a person asked for this end, and the runner that polled did nothing wrong. A store
// that does not answer gives an error, and the job stays in the queue.
func (c *DurableClaimer) revisionRefusal(ctx context.Context, op *durable.Operation, j *Job) (phaseEnd, bool, error) {
	err := checkRevisions(ctx, c.revisions, j)
	if err == nil {
		return noPhaseEnd(op), false, nil
	}

	refused, ok := errors.AsType[*ExecutionRefusedError](err)
	if !ok {
		c.log.ErrorContext(ctx, "the server cannot read the profile revision of the job",
			slog.String("job", logText(string(j.ID))), slog.String("unit", logText(j.Spec.Unit.String())),
			slog.String("error", logText(err.Error())))

		return noPhaseEnd(op), false, errRevisionUnread
	}

	e := c.claimEntry(op, j, audit.OutcomeDenied, refused.AuditReason())
	e.Subject, e.Version = history.ServerSubject, refused.Version

	return refusedPhase(op, ReasonPlanRevision, e), true, nil
}

// endUnrunnable ends the claimed operation op of the job j, which cannot take
// a claim. A canceling job got its cancel while the phase had no holder, for
// example when the lease of the last holder expired after the cancel. The
// claim then ends the phase with the rule of Release, so the job ends
// canceled and releases its unit, or fails when a change began. For any other
// job, for example one that expired, giving the operation back would make the
// next Claim take it again without end, so the claimer ends the operation.
func (c *DurableClaimer) endUnrunnable(ctx context.Context, op *durable.Operation, j *Job) (Assignment, bool, error) {
	var none Assignment

	if j.State != StateCanceling {
		return none, false, c.endOperation(ctx, op.Claim, j.ID, reasonNotRunnable)
	}

	fence, err := c.fence(ctx, j)
	if err != nil {
		return none, false, c.giveBackOrEnd(ctx, j, op.Claim, err)
	}

	pe := releaseEnd(j, j.Current, op.Claim)
	if pe.event == EventPhaseFailed {
		// A change began, so the claim is refused as in claimOnce. A release by
		// the holder uses releaseEnd too, and it refuses no claim.
		pe.entries = []audit.Entry{c.claimEntry(op, j, audit.OutcomeDenied, pe.reason)}
	}

	return none, false, c.endPhase(ctx, op.Claim, j, fence, pe)
}

// applyClaim applies the event of the claim of op to j, bound to that claim.
func (c *DurableClaimer) applyClaim(
	ctx context.Context, op *durable.Operation, j *Job, fence namespace.Fence,
) (Assignment, bool, error) {
	var none Assignment

	claim := op.Claim

	change := Change{
		Job: j.ID, Version: j.Version, Event: EventClaim, Wait: WaitNone, Reason: "", Dispatch: nil,
		PlanNotBefore: time.Time{}, Executor: op.Claim.Owner, Claim: &claim, Delivery: nil, MergedAt: time.Time{},
		Approval: nil, End: nil,
	}

	claimed, err := c.jobs.Apply(ctx, change, fence, c.claimEntries(op, j))
	if errors.Is(err, ErrStateEncryptionUnknown) && c.findEncryption != nil {
		if err = c.fillEncryption(ctx, op, j, fence); err == nil {
			// The refused write changed nothing. The second write reads the record again
			// in its own transaction, so it never relies on the answer of the read.
			claimed, err = c.jobs.Apply(ctx, change, fence, c.claimEntries(op, j))
		}
	}

	switch {
	case errors.Is(err, durable.ErrClaimLost):
		// The lease of this claim expired before its event, and a later claim
		// holds the operation. That claim applies its own event.
		return none, false, nil
	case errors.Is(err, ErrStarterClassified):
		// The classification committed after starterRefusal read none.
		return none, false, c.endPhase(ctx, claim, j, fence, c.refuseClaim(op, j, reasonStarterClassified))
	case errors.Is(err, ErrConflict) || errors.Is(err, namespace.ErrFenced):
		return none, false, fmt.Errorf("%w: %w", errRetryClaim, err)
	case errors.Is(err, ErrChangeHold):
		return none, false, c.endPhase(ctx, op.Claim, j, fence, c.holdRefusal(op, j, err))
	case stopsClaim(err):
		return none, false, c.endPhase(ctx, op.Claim, j, fence, c.stoppedClaim(op, j, err))
	case err != nil:
		return none, false, hold(op.Claim, j.ID, GiveBackJobUnwritten, err)
	default:
		return assignmentOf(op, fence, &claimed), true, nil
	}
}

// unreadError is the refusal of a claim whose stored state the server cannot read now.
// It holds no text of the cause, which only the log shows. Tries counts the reads of
// this dispatch that failed, with this one.
type unreadError struct{ tries int }

// Error implements error.
func (e *unreadError) Error() string {
	if e.last() {
		return fmt.Sprintf("the claim is refused: %s after %d tries: check the storage, the database and the key "+
			"service, then start a new job", reasonUnreadBit, e.tries)
	}

	return fmt.Sprintf("the claim waits: %s: check the storage, the database and the key service: "+
		"try %d of %d failed, and the next one is in %s or later", reasonUnreadBit, e.tries, maxUnreadTries, e.pause())
}

// last reports whether the job ends, because no try is left.
func (e *unreadError) last() bool { return e.tries >= maxUnreadTries }

// pause returns the time to the next try. It doubles with each try.
func (e *unreadError) pause() time.Duration { return firstUnreadPause << (e.tries - 1) }

// The tries of a claim whose stored state the server cannot read. The pauses are 30
// seconds, then 1, 2, 4 and 8 minutes, so the job passes an outage of the storage of
// about 15 minutes.
const (
	maxUnreadTries   = 6
	firstUnreadPause = 30 * time.Second
)

// fillEncryption fills the missing encryption record of the unit of j. It returns
// ErrStateEncryptionUnknown, which ends the job, when the stored state cannot give the
// answer, and namespace.ErrFenced for a fence that is out of date. It returns the error of
// a canceled request, which gives the operation back. Each other cause, for example a
// storage that does not answer, gives an unreadError: the phase waits for a pause, so that
// the other jobs of the pool run, and the job fails after the last try. The record stays
// unknown after each error.
func (c *DurableClaimer) fillEncryption(
	ctx context.Context, op *durable.Operation, j *Job, fence namespace.Fence,
) error {
	if err := c.findEncryption(ctx, j.Spec.Unit, fence); err != nil {
		c.log.LogAttrs(ctx, slog.LevelWarn, "the server cannot find out whether the client encrypted the state",
			slog.String("job", logText(string(j.ID))), slog.String("error", logText(err.Error())))

		switch {
		case errors.Is(err, ErrStateEncryptionUnknown):
			return ErrStateEncryptionUnknown
		case errors.Is(err, namespace.ErrFenced):
			return namespace.ErrFenced
		case ctx.Err() != nil:
			return fmt.Errorf("find out whether the client encrypted the state: %w", ctx.Err())
		default:
			return &unreadError{tries: op.Failures + 1}
		}
	}

	c.log.LogAttrs(ctx, slog.LevelInfo, "the server read the stored state to find out whether the client encrypted it",
		slog.String("job", logText(string(j.ID))))

	return nil
}

// holdRefusal returns the end of the phase of j whose claim a change hold
// refused with err. The dispatch of j is older than the hold. The phase changed
// nothing, and the reason names the hold.
func (c *DurableClaimer) holdRefusal(op *durable.Operation, j *Job, err error) phaseEnd {
	reason := ErrChangeHold.Error()
	if held, ok := errors.AsType[*changehold.HeldError](err); ok {
		reason = holdReason(*held)
	}

	return refusedPhase(op, reason, c.claimEntry(op, j, audit.OutcomeDenied, reason))
}

// holdReason keeps the job and release command when the display name would
// push a refusal over the audit limit. Use the unit ID on a copy in that case.
func holdReason(held changehold.HeldError) string {
	if reason := held.Error(); audit.ValidateReason(reason) == nil {
		return reason
	}

	held.Name = held.UnitID

	if reason := held.Error(); audit.ValidateReason(reason) == nil {
		return reason
	}

	return ErrChangeHold.Error()
}

// stopsClaim reports whether err is a refusal of the store that ends the claim of
// a phase and says what happens to the job.
func stopsClaim(err error) bool {
	for _, stop := range []error{
		ErrFrozen, ErrLocked, ErrUnitGone, ErrUnitHeld, ErrPlanStale, ErrPlanChanged, ErrStateEncryptionUnknown,
	} {
		if errors.Is(err, stop) {
			return true
		}
	}

	_, unread := errors.AsType[*unreadError](err)

	return unread
}

// The reasons of the audit entry of a claim that the store refused for a freeze,
// a manual lock, a plan that is out of date, a unit that left, an approval of another
// plan or a stored state that the server cannot read. A reason that fails the job is
// also the reason of the job.
const (
	reasonHeldFrozen = "the claim waits: a change freeze is active"
	reasonHeldLocked = "the claim waits: a manual lock covers the unit"
	reasonHeldStale  = "the claim waits for a new plan: the state changed after the dispatch"
	reasonUnreadBit  = "the server cannot read the stored state to find out whether the client encrypted it"
	reasonUnitGone   = "the claim is refused: the unit is not in the inventory"
	reasonOtherPlan  = "the claim is refused: an approval names another plan than the plan of the job"
	reasonUnknownBit = "the claim is refused: the server does not know whether the client encrypted the state, " +
		"and the stored state is lost, damaged or sealed with another key: restore it or its key and start a new job, " +
		"or store a changed state with the tool first"
)

// stoppedClaim returns the end of the phase of j after the store refused its
// claim op with refusal. A freeze or a manual lock that started after the
// dispatch sends the job back to queued, and so does a plan that is out of date: the
// next dispatch plans again. A workspace that another holder has blocks the job, and
// the reason names the holder. A unit that left the inventory fails
// the job, because nothing says that it comes back, and so does an approval of
// another plan, because no new plan can make that approval right. A state that the
// server cannot read now leaves the phase dispatched with a pause, and fails the job
// after the last try. The runner gets no phase in each case. The write ends the
// operation or gives it the pause, so that no runner claims it while the job waits, and
// it holds an audit entry of the refused claim.
func (c *DurableClaimer) stoppedClaim(op *durable.Operation, j *Job, refusal error) phaseEnd {
	pe := phaseEnd{
		event:    EventHold,
		reason:   "",
		wait:     WaitFrozen,
		delivery: nil,
		entries:  nil,
		operation: OperationEnd{
			Claim:    op.Claim,
			Kind:     EndComplete,
			Reported: false, LeaseLost: false, Refusal: "",
			Delay:         0,
			Avoid:         nil,
			Failure:       noFailure(),
			UnstoredState: nil,
			NoPush:        "",
		},
	}
	reason := reasonHeldFrozen

	switch {
	case errors.Is(refusal, ErrFrozen):
	case errors.Is(refusal, ErrLocked):
		pe.wait, reason = WaitLocked, reasonHeldLocked
	case errors.Is(refusal, ErrPlanStale):
		pe.wait, reason = WaitNone, reasonHeldStale
	case errors.Is(refusal, ErrUnitHeld):
		return c.blockedClaim(op, j, refusal)
	case waitsForRead(refusal):
		return c.deferredClaim(op, j, refusal)
	default:
		reason = finalReason(refusal)

		pe.event, pe.reason, pe.wait = EventPhaseFailed, reason, WaitNone
		pe.operation.Kind = EndFail
		pe.operation.Failure = durable.Failure{Message: reason, Final: true, RetryAfter: 0}
	}

	pe.entries = []audit.Entry{c.claimEntry(op, j, audit.OutcomeDenied, reason)}

	return pe
}

// waitsForRead reports whether refusal is a state that the server cannot read now, with a
// try left.
func waitsForRead(refusal error) bool {
	unread, ok := errors.AsType[*unreadError](refusal)

	return ok && !unread.last()
}

// deferredClaim returns the end of the claim op of a phase that waits for its next try.
// The operation keeps the count of its failures, and no poll takes it before the pause ends.
func (c *DurableClaimer) deferredClaim(op *durable.Operation, j *Job, refusal error) phaseEnd {
	reason, pause := reasonUnreadBit, firstUnreadPause
	if unread, ok := errors.AsType[*unreadError](refusal); ok {
		reason, pause = unread.Error(), unread.pause()
	}

	return phaseEnd{
		event: EventDefer, reason: reason, wait: WaitNone, delivery: nil,
		operation: OperationEnd{
			Claim: op.Claim, Kind: EndFail, Refusal: "", Delay: 0, Avoid: nil, NoPush: "",
			Reported: false, LeaseLost: false, UnstoredState: nil,
			Failure: durable.Failure{Message: reason, Final: false, RetryAfter: pause},
		},
		entries: []audit.Entry{c.claimEntry(op, j, audit.OutcomeDenied, reason)},
	}
}

// finalReason returns the reason of a job that a refused claim fails.
func finalReason(refusal error) string {
	if unread, ok := errors.AsType[*unreadError](refusal); ok {
		return unread.Error()
	}

	switch {
	case errors.Is(refusal, ErrPlanChanged):
		return reasonOtherPlan
	case errors.Is(refusal, ErrStateEncryptionUnknown):
		return reasonUnknownBit
	default:
		return reasonUnitGone
	}
}

// blockedClaim returns the end of the phase of j after the store refused its claim
// op, because another holder has the workspace. The job ends blocked, the
// operation ends with it, and the audit entry of the server names the holder.
func (c *DurableClaimer) blockedClaim(op *durable.Operation, j *Job, refusal error) phaseEnd {
	text := ErrUnitHeld.Error()
	if held, ok := errors.AsType[*UnitHeldError](refusal); ok {
		text = held.Error()
	}

	reason := auditSafeBlockReason(text)

	return phaseEnd{
		event: EventBlocked, reason: reason, wait: WaitNone, delivery: nil,
		operation: OperationEnd{
			Claim: op.Claim, Kind: EndFail, Reported: false, LeaseLost: false, Refusal: "", Delay: 0, Avoid: nil,
			Failure:       durable.Failure{Message: reason, Final: true, RetryAfter: 0},
			UnstoredState: nil,
			NoPush:        "",
		},
		entries: []audit.Entry{c.blockEntry(j, reason)},
	}
}

// claimEvent returns the event of a new claim on the current phase of j and,
// for EventPhaseFailed, the reason. It reports false for a job in a state
// that holds no phase for a claim. A dispatched job takes its first claim. A
// running job takes a takeover, which AfterLostClaim can turn into a failure.
func claimEvent(j *Job) (Event, string, bool) {
	switch j.State { //nolint:exhaustive // Every other state holds no phase that a claim can take.
	case StateDispatched:
		return EventClaim, "", true
	case StateRunning:
		ev, why := AfterLostClaim(j.Spec.Steps, j.Phases[j.Current].Steps, EventClaim)

		return ev, why, true
	default:
		return "", "", false
	}
}

// assignmentOf returns the assignment of the claim of the operation op on
// the current phase of j.
func assignmentOf(op *durable.Operation, fence namespace.Fence, j *Job) Assignment {
	if j == nil {
		var none Assignment

		return none
	}

	a := Assignment{
		Claim: PhaseClaim{Job: j.ID, Phase: j.Current, Claim: op.Claim, Fence: fence},
		Job:   *j,
		Plan:  nil,
	}

	if j.Current > 0 && j.Phases[j.Current].Kind == PhaseApply && j.Phases[j.Current-1].Kind == PhasePlan {
		a.Plan = j.Phases[j.Current-1].Plan
	}

	return a
}

// endPhase ends the claimed operation and the current phase of j with pe, as
// the rule of AfterLostClaim says, in one write bound to the claim. The claim
// runs nothing. It returns errRetryClaim when the job or its fence changed
// since the read.
func (c *DurableClaimer) endPhase(
	ctx context.Context, claim durable.Claim, j *Job, fence namespace.Fence, pe phaseEnd,
) error {
	_, err := c.jobs.Apply(ctx, Change{
		Job: j.ID, Version: j.Version, Event: pe.event, Wait: pe.wait, Reason: pe.reason, Dispatch: nil,
		PlanNotBefore: time.Time{}, Executor: "", Claim: nil, Delivery: nil, MergedAt: time.Time{}, Approval: nil,
		End: &pe.operation,
	}, fence, pe.entries)

	switch {
	case errors.Is(err, durable.ErrClaimLost):
		// Another claimer holds the operation now, and ends the phase.
		return nil
	case errors.Is(err, ErrConflict) || errors.Is(err, namespace.ErrFenced):
		return fmt.Errorf("%w: %w", errRetryClaim, err)
	case err != nil:
		return hold(claim, j.ID, GiveBackJobUnwritten, claimError(err))
	default:
		return nil
	}
}

// endOperation ends the claimed operation failed, because it has no phase
// to run. When the write fails, it holds the claim for the give-back. id is the
// job of the operation, or empty for an operation that names none.
func (c *DurableClaimer) endOperation(ctx context.Context, claim durable.Claim, id ID, reason string) error {
	err := c.operations.Fail(ctx, claim, durable.Failure{Message: reason, Final: true, RetryAfter: 0})
	if err != nil && !errors.Is(err, durable.ErrClaimLost) {
		return hold(claim, id, GiveBackJobUnwritten, claimError(err))
	}

	return nil
}

// giveBackOrEnd holds for the give-back the claim of an operation whose namespace read
// failed, and ends it failed when the namespace does not exist. A namespace
// ID is random and is never given again, so the namespace of the job does
// not come back. Its name can come back, but a namespace that is created
// again under that name is another namespace, and the job must not run in
// it. Giving the operation back would make every poll claim it again and
// hold the kind of the operation.
//
// The end of the job record cannot carry this reason: every write of a job
// carries the fence of its namespace, and a missing namespace fails that
// check. So the failed operation is the record of the end, and the log line
// names it.
func (c *DurableClaimer) giveBackOrEnd(ctx context.Context, j *Job, claim durable.Claim, cause error) error {
	if !errors.Is(cause, namespace.ErrNotFound) {
		return hold(claim, j.ID, GiveBackFenceUnread, cause)
	}

	c.log.WarnContext(ctx, "the phase ends failed: the namespace of the job does not exist",
		slog.String("job", string(j.ID)), slog.String("namespace", j.Spec.Unit.Namespace().String()),
		slog.String("operation", string(claim.Operation)), slog.String("reason", ReasonNamespaceMissing))

	return c.endOperation(ctx, claim, j.ID, ReasonNamespaceMissing)
}

// auditGiveBack writes, through the denial limiter, the denied audit entry of
// a give-back on the error with code. It does nothing for a claimer that
// has no give-back auditor, and it never changes the give-back.
func (c *DurableClaimer) auditGiveBack(ctx context.Context, id ID, code string) {
	if c.giveBacks == nil {
		return
	}

	c.giveBacks.record(ctx, c.now(), id, code)
}

// heldError is an operation that the claimer cannot run now, with the claim that
// the poll gives back at its end.
type heldError struct {
	claim durable.Claim
	job   ID
	// code is the code of the audit entry of the give-back.
	code  string
	cause error
	// unread is set when the gates of the unit cannot be read.
	unread *unreadGates
}

// Error implements error.
func (e *heldError) Error() string { return e.cause.Error() }

// Unwrap returns the reason why the operation cannot run now.
func (e *heldError) Unwrap() error { return e.cause }

func hold(claim durable.Claim, id ID, code string, cause error) error {
	return &heldError{claim: claim, job: id, code: code, cause: cause, unread: nil}
}

// giveBackAll gives back the claims of held, and returns the cause of the first
// one, or nil when held is empty. A canceled request does not stop it, so it
// leaves no lease on the operations. The leases that it could not give back
// expire.
//
// The poll can hold the new claim of the runner at this time. So all the
// give-backs share giveBackTimeout, and all the entries giveBackAuditTimeout: a
// store that hangs must not use up the lease before the runner gets the answer.
//
// It does not give back an operation with a requested cancel: a release
// would end the operation canceled and leave the job canceling with no
// operation. The store checks the cancel and writes in one transaction, so
// a cancel that arrives during the give-back cannot do that either. The claim
// then expires, and the next Claim takes the operation again.
func (c *DurableClaimer) giveBackAll(ctx context.Context, held []*heldError) error {
	if len(held) == 0 {
		return nil
	}

	first := held[0].cause

	giveCtx, cancelGive := context.WithTimeout(context.WithoutCancel(ctx), giveBackTimeout)
	defer cancelGive()

	for i, h := range held {
		err := c.giveBack(giveCtx, h)
		if i == 0 && err != nil {
			first = errors.Join(first, err)
		}
	}

	auditCtx, cancelAudit := context.WithTimeout(context.WithoutCancel(ctx), giveBackAuditTimeout)
	defer cancelAudit()

	// The entries come after all give-backs, so a slow audit store never holds
	// the lease of an operation that is given back.
	for _, h := range held {
		// An entry names its job. The log has the give-back of an operation that
		// names none.
		if h.job != "" {
			c.auditGiveBack(auditCtx, h.job, h.code)
		}
	}

	return first
}

// giveBack gives back the claim of h and logs the result. It returns no error
// for a claim that is lost or has a requested cancel.
func (c *DurableClaimer) giveBack(ctx context.Context, h *heldError) error {
	if c.waitUnread(ctx, h) {
		return nil
	}

	log := c.log.With(slog.String("operation", string(h.claim.Operation)), slog.String("job", logText(string(h.job))),
		slog.String("cause", logText(h.cause.Error())))

	err := c.operations.GiveBack(ctx, h.claim)
	if err == nil {
		log.WarnContext(ctx, "the claim gave back an operation that cannot run now")

		return nil
	}

	log.WarnContext(ctx, "the claim could not give back an operation: its lease must expire",
		slog.String("error", logText(err.Error())))

	if errors.Is(err, durable.ErrClaimLost) || errors.Is(err, durable.ErrCanceled) {
		return nil
	}

	return claimError(err)
}

// fence returns the current fence of the namespace of the unit of j. It
// returns an error that wraps namespace.ErrNotFound when the namespace that
// holds the name of the namespace of j is not the namespace that held the
// unit of j when the job started: a namespace that is created again under
// that name is another namespace, and the job must not run in it. A job with
// no namespace ID is refused the same way.
func (c *DurableClaimer) fence(ctx context.Context, j *Job) (namespace.Fence, error) {
	ns, err := c.namespaces.GetNamespace(ctx, j.Spec.Unit.Namespace())
	if err != nil {
		return namespace.Fence{}, fmt.Errorf("read namespace %s: %w", j.Spec.Unit.Namespace(), err)
	}

	if j.NamespaceID == "" || ns.ID != j.NamespaceID {
		return namespace.Fence{}, fmt.Errorf("job %s: namespace %s has ID %s, not %s: %w",
			j.ID, ns.Name, ns.ID, j.NamespaceID, namespace.ErrNotFound)
	}

	return ns.Fence(), nil
}

// running checks the fence of pc, and returns the job of pc while it runs the
// phase of pc. It returns ErrClaimLost for a job that moved on.
func (c *DurableClaimer) running(ctx context.Context, pc *PhaseClaim) (Job, error) {
	j, err := c.jobs.Get(ctx, pc.Job)
	if err != nil {
		return Job{}, fmt.Errorf("read job %s: %w", pc.Job, err)
	}

	if err := c.checkFence(ctx, pc, &j); err != nil {
		return Job{}, err
	}

	// Defense in depth: the token check of the durable store decides who holds
	// the phase. This check stays so that a claim for another phase or
	// another namespace than the job has cannot end the phase of that job.
	if j.Current != pc.Phase || pc.Phase >= len(j.Phases) ||
		j.Phases[pc.Phase].Operation != string(pc.Claim.Operation) ||
		j.Spec.Unit.Namespace() != pc.Fence.Namespace ||
		(j.State != StateRunning && j.State != StateCanceling) {
		return Job{}, LostClaim(&j)
	}

	return j, nil
}

// checkFence reads the namespace of pc and checks it against the fence of pc
// and the namespace ID of j. It returns namespace.ErrFenced when the fence of
// pc is not the current fence of its namespace, and ErrClaimLost when the job
// does not name the namespace that holds that name. The job store checks the
// fence again in the transaction of each event.
func (c *DurableClaimer) checkFence(ctx context.Context, pc *PhaseClaim, j *Job) error {
	ns, err := c.namespaces.GetNamespace(ctx, pc.Fence.Namespace)
	if err != nil {
		return fmt.Errorf("read namespace %s: %w", pc.Fence.Namespace, err)
	}

	if ns.FailoverVersion != pc.Fence.FailoverVersion {
		return fmt.Errorf("claim of job %s: %w", pc.Job, namespace.ErrFenced)
	}

	// Defense in depth: the claim-time check of fence compares the namespace
	// ID, and the store checks the fence of the namespace in the transaction
	// of each event. This check stays so that a renewal or an event cannot
	// use the claim of a job whose namespace a restore replaced under the
	// same name. It does not rely on the claim-time check or on the fence
	// check of the store.
	if j.NamespaceID == "" || ns.ID != j.NamespaceID {
		return fmt.Errorf("%w: %w: job %s: namespace %s has ID %s, not %s", ErrClaimLost,
			durable.ErrClaimLost, j.ID, ns.Name, ns.ID, j.NamespaceID)
	}

	return nil
}

// claimEntries returns the audit entries of the claim op of the current
// phase of j: the entry of runner:claim for a phase that changes resources and
// for a claim that drops the plan of an earlier claim, and none for another phase
// that changes nothing. A takeover is a claim too. The entry commits with the event of the claim. The end of a phase, a
// release and
// a renewal write none.
func (c *DurableClaimer) claimEntries(op *durable.Operation, j *Job) []audit.Entry {
	if j.Current >= len(j.Phases) {
		return nil
	}

	p := &j.Phases[j.Current]
	if p.Kind == PhasePlan && p.Plan != nil {
		reason := "the job drops the plan " + p.Plan.ID + " of an earlier claim, because the phase plans again"

		return []audit.Entry{c.claimEntry(op, j, audit.OutcomeSuccess, reason)}
	}

	if !p.Kind.Changes() {
		return nil
	}

	return []audit.Entry{c.claimEntry(op, j, audit.OutcomeSuccess, "")}
}

// claimEntry returns the runner:claim entry of the claim op of the current
// phase of j, with its outcome and reason. A refused claim is an entry of
// every phase, also one that changes nothing.
func (c *DurableClaimer) claimEntry(op *durable.Operation, j *Job, outcome audit.Outcome, reason string) audit.Entry {
	unit := j.Spec.Unit

	return audit.Entry{
		At: c.now().UTC(), Namespace: unit.Namespace(), Subject: op.Claim.Owner, IDPSubject: "", TokenID: "",
		Action: string(ActionRunnerClaim), Object: unit.String(), Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: outcome, RequestID: "", ObjectID: unit.UnitID(), PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: audit.PrincipalKindService, JobID: string(j.ID), Reason: reason,
		Origin: nil,
	}
}

// claimError wraps the error of the durable store in the error of this
// port: the claim is lost or canceled, or the request is not valid.
func claimError(err error) error {
	switch {
	case errors.Is(err, ErrClaimLost) || errors.Is(err, ErrCanceled):
		return err
	case errors.Is(err, durable.ErrClaimLost):
		return fmt.Errorf("%w: %w", ErrClaimLost, err)
	case errors.Is(err, durable.ErrCanceled):
		return fmt.Errorf("%w: %w", ErrCanceled, err)
	case errors.Is(err, durable.ErrInvalid):
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	default:
		return err
	}
}

// parsePhaseKey returns the job ID and the phase index of a start key made
// by PhaseKey, and false for any other key.
func parsePhaseKey(key string) (ID, int, bool) {
	i := strings.LastIndexByte(key, '/')
	if i <= 0 {
		return "", 0, false
	}

	phase, err := strconv.Atoi(key[i+1:])
	if err != nil || phase < 0 {
		return "", 0, false
	}

	id := ID(key[:i])
	if !strings.HasPrefix(string(id), IDPrefix) {
		return "", 0, false
	}

	return id, phase, true
}
