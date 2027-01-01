// Package stategate is the admission of a write of state at the decision
// point state.write. Each HTTP adapter that writes state (the OpenTofu HTTP
// backend, the TFE-compatible API, the Pulumi Cloud-compatible API and the
// tool-neutral inventory API) asks
// one Admitter before the write, and keeps only the wire encoding of the
// answer.
//
// The package writes no HTTP answer and imports no net/http, so it does not
// depend on an adapter. It lives under internal/api because its callers are
// the HTTP adapters only, and because it reads the errors of the store
// (internal/store/schema), which a domain package must not import.
package stategate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/store/schema"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Guard checks a write of state against the access limits of its action and
// the gates of the decision point state.write. *gate.Service implements it.
// A nil error with the result allow or warn lets the write go on. Any other
// answer refuses it.
type Guard interface {
	GuardStateWrite(ctx context.Context, w gate.StateWrite) (gate.Decision, error)
	// GuardStateStart checks the start of a write that GuardStateWrite allowed
	// before. basis is the Basis of that decision, or empty.
	// The gates run again only when the basis of this moment is another one.
	GuardStateStart(ctx context.Context, w gate.StateWrite, basis string) (gate.Decision, error)
	// GuardJobWrite checks a write under a lock that the caller holds against
	// the job model only. A nil error lets the write go on. It returns nil for
	// a principal with no job token.
	GuardJobWrite(ctx context.Context, w gate.StateWrite) error
}

// ErrNoGuard means that an adapter got no guard. A server whose store keeps
// gates must give the gate service. A server whose store keeps no gates must
// give the guard of Off, which names the reason.
var ErrNoGuard = errors.New("no state.write guard: give the gate service, or stategate.Off with the reason")

// errNoRecorder is the cause of the refusal of a write with no recorder.
var errNoRecorder = errors.New("no audit recorder")

// errUnknownResult is the cause of the refusal of a result that is not allow
// or warn.
var errUnknownResult = errors.New("the guard gave an unknown result")

// errNilRefusal is the cause of the refusal of a guard that gave a nil
// *gate.RefusalError.
var errNilRefusal = errors.New("the guard gave a nil refusal")

// BreakGlassHeader is the request header that carries the ID of a break-glass
// pass on a write of state. An adapter gives its values to PassOf.
const BreakGlassHeader = "X-Dustpan-Break-Glass-Pass"

// PassOf returns the pass that a request presents: the one value of the header
// BreakGlassHeader, or "" for a request without it. It does not check the
// text: the gate service refuses a text that is not a pass ID. A request with
// the header two times gets both values as one text, which is never a pass
// ID, so the write is refused and no value is chosen.
func PassOf(values []string) string {
	return strings.Join(values, ",")
}

// Mode is the effective state of the state.write gates of a server.
type Mode string

// The modes of the state.write gates.
const (
	// ModeOn means that the store keeps gates, and the server checks the
	// write paths of CheckedPaths at state.write.
	ModeOn Mode = "on"
	// ModeOff means that the store keeps no gates, so no write is checked.
	ModeOff Mode = "off"
)

// WritePath names one write of state of a tool: the tool, the API and the
// operation, for example "opentofu.tfe.lock".
type WritePath string

// The write paths that the adapters check at state.write.
const (
	PathTFELock          WritePath = "opentofu.tfe.lock"
	PathTFEForceUnlock   WritePath = "opentofu.tfe.force-unlock"
	PathTFERollback      WritePath = "opentofu.tfe.rollback"
	PathTFEDelete        WritePath = "opentofu.tfe.delete"
	PathTFEUnlockedWrite WritePath = "opentofu.tfe.state-version-without-lock"
	PathHTTPLock         WritePath = "opentofu.http.lock"
	PathHTTPForceUnlock  WritePath = "opentofu.http.force-unlock"
	PathHTTPUnlocked     WritePath = "opentofu.http.unlocked-write"
	PathInventoryRestore WritePath = "inventory.restore"
	PathInventoryPurge   WritePath = "inventory.purge"
	PathPulumiImport     WritePath = "pulumi.import"
	PathPulumiRestore    WritePath = "pulumi.restore"
	PathPulumiRename     WritePath = "pulumi.rename"
	PathPulumiDelete     WritePath = "pulumi.delete"
	PathPulumiCancel     WritePath = "pulumi.cancel"
	PathPulumiUpdate     WritePath = "pulumi.update"
)

// CheckedPaths returns the write paths that the adapters check at
// state.write when the gates are on. The route test of each adapter checks
// that each of its paths meets the gates.
func CheckedPaths() []WritePath {
	return []WritePath{
		PathTFELock, PathTFEForceUnlock, PathTFERollback, PathTFEDelete, PathTFEUnlockedWrite,
		PathHTTPLock, PathHTTPForceUnlock, PathHTTPUnlocked,
		PathInventoryRestore, PathInventoryPurge,
		PathPulumiImport, PathPulumiRestore, PathPulumiRename, PathPulumiDelete, PathPulumiCancel,
		PathPulumiUpdate,
	}
}

// UncheckedPaths returns the write paths that no adapter checks at
// state.write yet. The list is empty now. A change that adds a write path with
// no check adds it here, and the effective value shows it.
func UncheckedPaths() []WritePath {
	return []WritePath{}
}

// Effective is the effective value of the state.write gates: the mode, the
// reason, the write paths that the gates check and the write paths that they
// do not check. The installation API shows it, and a server that runs with
// the gates off writes it to the start log and to the audit log.
type Effective struct {
	Mode      Mode
	Reason    string
	Checked   []WritePath
	Unchecked []WritePath
}

// ReasonOn is the reason of the effective value of a guard that is not Off.
const ReasonOn = "the store keeps gates: the server checks the write paths in checked, " +
	"and does not check the write paths in unchecked yet"

// OffGuard is the guard of a server whose store keeps no gates. It lets each
// write go on with no decision record. It is an explicit value with a reason,
// so that a missing guard is never read as gates off. Off returns a pointer,
// and only the pointer implements Guard, so there is one form to match. A
// nil pointer and a guard with no reason refuse each write.
type OffGuard struct {
	reason string
}

// errOffNoReason means that an OffGuard is nil or has no reason.
var errOffNoReason = errors.New("state.write gates off with no reason")

// errNoRevision means that a guard allowed a start with no revision of the
// gates that it read.
var errNoRevision = errors.New("state guard gave no revision of the gates")

// GuardStateWrite implements Guard. It allows the write, and refuses it when
// the guard is nil or has no reason.
func (o *OffGuard) GuardStateWrite(context.Context, gate.StateWrite) (gate.Decision, error) {
	// Defense in depth: New refuses a nil guard and an empty reason. This
	// check stays so that a nil or a zero OffGuard, which a caller can make
	// with no call of Off or New, never lets a write through. It does not
	// rely on New.
	if !o.valid() {
		return gate.Decision{
			Record:       "",
			Result:       "",
			Requirements: nil,
			Warnings:     nil,
			AutoApply:    false,
			Basis:        "",
			Revision:     "",
		}, errOffNoReason
	}

	return gate.Decision{
		Record:       "",
		Result:       gate.ResultAllow,
		Requirements: nil,
		Warnings:     nil,
		AutoApply:    false,
		Basis:        "",
		Revision:     "",
	}, nil
}

// GuardStateStart implements Guard. With the gates off, a start is allowed as
// a new write is.
func (o *OffGuard) GuardStateStart(ctx context.Context, w gate.StateWrite, _ string) (gate.Decision, error) {
	return o.GuardStateWrite(ctx, w)
}

// GuardJobWrite implements Guard. With the gates off, this layer checks no
// write. The workspace service still checks the job of a write by itself.
func (o *OffGuard) GuardJobWrite(context.Context, gate.StateWrite) error {
	if !o.valid() {
		return errOffNoReason
	}

	return nil
}

// Reason returns the reason why the gates are off.
func (o *OffGuard) Reason() string {
	if o == nil {
		return ""
	}

	return o.reason
}

// valid reports whether o is a guard of Off with a reason.
func (o *OffGuard) valid() bool {
	return o != nil && strings.TrimSpace(o.reason) != ""
}

// Off returns the guard of a server whose store keeps no gates. It lets each
// write go on. The reason says why the gates are off, and the effective
// value shows it. A guard with an empty reason lets no write through: New
// refuses it, and the guard refuses each write.
func Off(reason string) *OffGuard {
	return &OffGuard{reason: reason}
}

// EffectiveOf returns the effective value of the state.write gates of g. A
// nil guard and an OffGuard that is nil or has no reason read as on: the
// Admitter refuses each write with them, so they never let a write through.
// With the gates off, every write path is unchecked.
func EffectiveOf(g Guard) Effective {
	if off, ok := g.(*OffGuard); ok && off.valid() {
		return Effective{
			Mode: ModeOff, Reason: off.reason, Checked: []WritePath{},
			Unchecked: append(CheckedPaths(), UncheckedPaths()...),
		}
	}

	return Effective{Mode: ModeOn, Reason: ReasonOn, Checked: CheckedPaths(), Unchecked: UncheckedPaths()}
}

// StateReadTimeout is the longest time that an adapter reads the body of a
// state write that meets the gates. The read is part of the gate decision, so
// a client that sends slowly cannot hold the decision open.
const StateReadTimeout = 30 * time.Second

// Write is one write of state that an adapter asks about.
type Write struct {
	Principal identity.Principal
	Unit      identity.Object
	Operation gate.OperationKind
	Action    identity.Action
	Source    gate.SourceKind
	// State is what the write changes in the state of the unit, or nil when
	// the server holds no new state for the write. See gate.StateChange.
	State *gate.StateChange
	// StateErr is the error of the adapter when it could not read the state
	// that the write changes, and the write needs it. The Admitter refuses
	// the write and writes the audit entry. State must be nil then.
	StateErr error
	// BreakGlass is the break-glass pass of the request, from PassOf, or
	// empty.
	BreakGlass string
}

// Recorder writes the audit entry of a refused write. The adapter binds it to
// the request, so that the entry names the route, the principal and the
// client. The reason is a short sentence with no value of the request. The
// cause is the error code of the refusal, with the suffix CausePassRefused when
// the refusal also refused a break-glass pass, and with the suffix
// CauseUnrecorded when its decision record is lost. The adapter gives the cause to
// the limiter as its code, so that a refusal of one cause never hides a refusal
// of another cause in the same window. The code fixes the set of causes.
type Recorder func(ctx context.Context, reason, cause string)

// CausePassRefused is the suffix of the cause of a refusal whose break-glass
// pass was refused.
const CausePassRefused = "+pass-refused"

// CauseUnrecorded is the suffix of the cause of a refusal whose decision record is
// lost. So a refusal with a record never hides the entry that says that a record is
// lost.
const CauseUnrecorded = "+unrecorded"

// causeStore is the cause of a write that no gate decided, because the store
// cannot take the decision record. It is no error code: the client gets the 503
// of a store that is not available.
const causeStore = "store-unavailable"

// Outcome is the answer of Admit. Allowed is true when the write may go on.
// Otherwise exactly one of Unavailable and Refusal is set:
//   - Unavailable is the error of a store that is lost or that cannot take the
//     decision record. It is not a decision of a gate: the adapter answers the
//     503 of every other write path for it, and the client may retry. The
//     audit entry of a lost store has the reason StoreLostReason. When a gate
//     refused the write and only its decision record is lost, the entry names
//     the refusal and ends with UnrecordedText.
//   - Refusal is the refusal that the client must keep. Code is its code of
//     the catalog, and Detail is its text on one line.
//
// Record is the ID of the decision record of an allowed write, or empty when
// no gate wrote a record (for example, while the gates are off). The audit
// entry of the write can name it.
//
// Basis and Revision are the ones of the gate.Decision of an allowed write, or
// empty while the gates are off. A write in two steps keeps the basis for
// AdmitStart, and gives the revision to the store.
//
// The audit entry of each refusal is written before Admit returns.
type Outcome struct {
	Allowed     bool
	Unavailable error
	Refusal     *gate.RefusalError
	Code        string
	Detail      string
	Record      gate.RecordID
	Basis       string
	Revision    string
	// SubjectID is the stable ID of the principal record of the caller of the
	// decision or refusal, or empty when the principal has no record. The
	// Pulumi start uses it to know its creator before it ends the update.
	SubjectID string
}

// GatesRefused reports whether the gates of state.write made a definitive
// denial of the write, and their decision record names it. It is false for an
// evaluation that failed, for a refusal of an access limit or of the job model,
// and for a write that the gates could not decide. Only a definitive denial
// can end a pending Pulumi update.
func (o Outcome) GatesRefused() bool {
	return o.Refusal != nil && o.Refusal.Record != "" && errors.Is(o.Refusal, gate.ErrDenied)
}

// The messages of the refusals that the Admitter makes. Each one is the
// first sentence of the detail of its refusal.
const (
	// GuardFailedText is the message when the gates could not decide.
	GuardFailedText = "The gates could not decide this write, so the write is refused."
	// UnknownResultText is the message when the guard gave no error and a
	// result that is not allow or warn.
	UnknownResultText = "The gates gave a result that this server does not know, so the write is refused."
	// NoGuardText is the message when the adapter has no guard.
	NoGuardText = "The server has no state.write guard, so the write is refused."
	// StoreLostReason is the reason in the audit entry of a write that the
	// server could not decide, because the store was lost.
	StoreLostReason = refusal.ReasonStoreLost
	// UnrecordedText ends the reason in the audit entry of a write that the
	// gates refused, when the store did not take the decision record.
	UnrecordedText = "; the decision record was not stored"
	// NoRecorderText is the message when the adapter cannot write the audit
	// entry of a refusal.
	NoRecorderText = "The server cannot record a refusal of this write, so the write is refused."
	// StateUnreadableText is the message when the server could not read the
	// state that the write changes.
	StateUnreadableText = "The server could not read the state that this write changes, so the write is refused."
	// DeniedText is the message when the credential may not make the write.
	DeniedText = "The credential of the caller may not make this write."
)

// Admitter asks the guard about each write of state, writes the audit entry
// of each refusal and gives the adapter an Outcome to encode.
type Admitter struct {
	guard Guard
	log   *slog.Logger
}

// New returns the Admitter of guard. A nil guard is ErrNoGuard, so that a
// server cannot start with no guard. A nil logger is the default logger.
func New(guard Guard, log *slog.Logger) (*Admitter, error) {
	if guard == nil {
		return nil, ErrNoGuard
	}

	if off, ok := guard.(*OffGuard); ok && !off.valid() {
		return nil, errOffNoReason
	}

	if log == nil {
		log = slog.Default()
	}

	return &Admitter{guard: guard, log: log}, nil
}

// Effective returns the effective value of the state.write gates of a.
func (a *Admitter) Effective() Effective {
	if a == nil {
		return EffectiveOf(nil)
	}

	return EffectiveOf(a.guard)
}

// StateWrite returns the question that the guard gets for w. It is the one
// place that fills a gate.StateWrite for the adapters, so a fact that every
// write carries is added here.
func StateWrite(w Write) gate.StateWrite {
	return gate.StateWrite{
		Principal: w.Principal, Unit: w.Unit, Operation: w.Operation, Action: w.Action, Source: w.Source,
		// A job token takes the lock of its plan with the operation kind
		// lock. Every adapter computes the flag here, in the same way.
		PlanLock: w.Operation == gate.OperationLock && w.Principal.JobTokenID() != "",
		State:    w.State,
		// The gate service checks the text and the holder of the pass.
		BreakGlass: w.BreakGlass,
	}
}

// Admit asks the guard about w. It returns an Outcome with Allowed true when
// the write may go on. Every other Outcome refuses the write, and Admit has
// written its audit entry with record. Admit fails closed: a nil Admitter, a
// nil guard, a nil record, a guard error and a result that is not allow or
// warn all refuse the write.
func (a *Admitter) Admit(ctx context.Context, w Write, record Recorder) Outcome {
	return a.decide(ctx, w, record, func(ctx context.Context) (gate.Decision, error) {
		return a.guard.GuardStateWrite(ctx, StateWrite(w))
	})
}

// AdmitStart asks the guard about the start of w, which Admit allowed before
// with the given basis. It works as Admit, but the gates run again only when
// something that they read changed. The access limits hold for each start.
func (a *Admitter) AdmitStart(ctx context.Context, w Write, basis string, record Recorder) Outcome {
	return a.decide(ctx, w, record, func(ctx context.Context) (gate.Decision, error) {
		d, err := a.guard.GuardStateStart(ctx, StateWrite(w), basis)

		// Defense in depth: the store compares the revision in the transaction
		// of the start, and it compares nothing for an empty one. The gate
		// service always gives a revision. This check does not rely on that: it
		// stays so that a guard with no revision refuses the start, and never
		// turns the check of the store off. Only the guard of a server with no
		// gates gives none.
		if _, off := a.guard.(*OffGuard); err == nil && !off && d.Revision == "" {
			return d, errNoRevision
		}

		return d, err
	})
}

// AdmitUnderLock asks the guard about w, a write of state under a lock that
// the caller holds. The gates ran at that lock, so only the job model runs
// here: a phase of a job that may take the lock of its plan may not write
// state under it. A principal with no job token passes. The Outcome and the
// audit entry of a refusal are the ones of Admit, and it fails closed in the
// same way.
func (a *Admitter) AdmitUnderLock(ctx context.Context, w Write, record Recorder) Outcome {
	allowed := Outcome{
		Allowed: true, Unavailable: nil, Refusal: nil, Code: "", Detail: "", Record: "", Basis: "", Revision: "",
		SubjectID: "",
	}
	if w.Principal.JobID == "" && w.Principal.Credential != identity.CredentialJobToken {
		return allowed
	}

	log := slog.Default()
	if a != nil && a.log != nil {
		log = a.log
	}

	if out, refused := a.precheck(ctx, log, w, record); refused {
		return out
	}

	if err := a.guard.GuardJobWrite(ctx, StateWrite(w)); err != nil {
		return guardError(ctx, log, w, record, err)
	}

	return allowed
}

// decide runs the checks of Admit around the question ask.
func (a *Admitter) decide(
	ctx context.Context, w Write, record Recorder, ask func(context.Context) (gate.Decision, error),
) Outcome {
	log := slog.Default()
	if a != nil && a.log != nil {
		log = a.log
	}

	if out, refused := a.precheck(ctx, log, w, record); refused {
		return out
	}

	decision, err := ask(ctx)
	if err == nil {
		return a.admitDecision(ctx, log, w, record, decision)
	}

	return guardError(ctx, log, w, record, err)
}

// precheck refuses the write before the guard is asked when a has no guard
// or the adapter gives no recorder. It returns the refusal and true then.
func (a *Admitter) precheck(ctx context.Context, log *slog.Logger, w Write, record Recorder) (Outcome, bool) {
	// Defense in depth: New refuses a nil guard, and the server refuses to
	// start with no guard. This check stays so that a zero Admitter, or a
	// caller that skips New, cannot let a write through. It does not rely on
	// the start check.
	if a == nil || a.guard == nil {
		faultlog.LogFault(
			ctx,
			log,
			"state write refused: no state.write guard",
			faultlog.CauseUnclassified,
			"stategate.no_guard",
		)

		return refuse(ctx, log, w, record, unavailable(ErrNoGuard, "", NoGuardText)), true
	}

	// Defense in depth: each adapter gives a recorder. This check stays so
	// that a write is never allowed or refused with no audit entry: with no
	// recorder, the write is refused and the log has the refusal.
	if record == nil {
		faultlog.LogFault(
			ctx,
			log,
			"state write refused: no audit recorder",
			faultlog.CauseUnclassified,
			"stategate.no_recorder",
		)

		return refuse(ctx, log, w, nil, unavailable(errNoRecorder, "", NoRecorderText)), true
	}

	// The adapter could not read the state facts. A gate may read them, so the
	// write is refused and no gate sees an empty fact. The refusal and the
	// audit entry name the cause.
	if w.StateErr != nil {
		// A lost store is an outage and not a refusal: the client sends the
		// write again. The write still does not go on.
		if errors.Is(w.StateErr, namespace.ErrUnavailable) {
			return storeLost(ctx, log, w, record, w.StateErr), true
		}

		faultlog.LogFault(
			ctx,
			log,
			"state write refused: the state could not be read",
			faultlog.Cause(w.StateErr),
			"stategate.state_read",
		)

		return refuse(ctx, log, w, record, stateUnreadable(w.StateErr)), true
	}

	return Outcome{
		Allowed:     false,
		Unavailable: nil,
		Refusal:     nil,
		Code:        "",
		Detail:      "",
		Record:      "",
		Basis:       "",
		Revision:    "",
		SubjectID:   "",
	}, false
}

// storeLost returns the Outcome of a write while the store is lost. The write
// does not go on, so it writes an audit entry when the audit log can still take
// one. The reason names the outage, because the server knows of no gate and no
// rule that refused the write. See unrecordedRefusal for the other case.
func storeLost(ctx context.Context, log *slog.Logger, w Write, record Recorder, err error) Outcome {
	log.WarnContext(ctx, "state write not decided: the store is not available",
		slog.String("object", w.Unit.String()), slog.Any("error", err))
	recordLostStore(ctx, record, err, StoreLostReason)

	return Outcome{
		Allowed:     false,
		Unavailable: err,
		Refusal:     nil,
		Code:        "",
		Detail:      "",
		Record:      "",
		Basis:       "",
		Revision:    "",
		SubjectID:   "",
	}
}

// stateUnreadable returns the refusal of a write whose state the adapter could
// not read. A state above a limit gives gate.limit, because the cause is a
// limit and not a fault. Any other cause gives gate.unavailable.
func stateUnreadable(cause error) *gate.RefusalError {
	// Defense in depth: this branch keeps a limit apart from an outage. A limit
	// refusal does not wrap gate.ErrUnavailable, because a limit is a refusal
	// and not an outage. The record and the message are the same as those of
	// the unavailable refusal below, which gives the same record and message
	// for any other cause. gate.Code ranks gate.limit first, so the code would
	// also stay gate.limit without this branch. This branch does not rely on
	// that ranking.
	if errors.Is(cause, gate.ErrLimit) {
		return &gate.RefusalError{Err: cause, Record: "", Messages: unreadableMessages(cause), Job: nil}
	}

	refused := unavailable(cause, "", StateUnreadableText)
	refused.Messages = unreadableMessages(cause)

	return refused
}

// Reasoner is an error of an adapter that can say, for a person, why it did not
// read a state. The text holds no value of the state.
type Reasoner interface {
	error

	Reason() string
}

// unreadableMessages returns the messages of a write whose state the adapter
// could not read: the fixed text, and the reason when the adapter gives one.
func unreadableMessages(cause error) []string {
	if why, ok := errors.AsType[Reasoner](cause); ok {
		return []string{StateUnreadableText, "Reason: " + why.Reason() + "."}
	}

	return []string{StateUnreadableText}
}

// storeCannotRecord returns the Outcome of a write that the binary cannot
// decide because the database schema is newer than the binary.
func storeCannotRecord(ctx context.Context, log *slog.Logger, w Write, record Recorder, err error) Outcome {
	log.WarnContext(ctx, "state write not decided: the store cannot take the decision record",
		slog.String("object", w.Unit.String()), slog.Any("error", err))
	recordLostStore(ctx, record, err, "the store cannot take the decision record")

	return Outcome{
		Allowed:     false,
		Unavailable: err,
		Refusal:     nil,
		Code:        "",
		Detail:      "",
		Record:      "",
		Basis:       "",
		Revision:    "",
		SubjectID:   "",
	}
}

// subjectIDOf returns the stable ID of the principal record of the subject
// of err, when err carries one.
func subjectIDOf(err error) string {
	if err == nil {
		return ""
	}

	var withID interface{ SubjectID() string }
	if errors.As(err, &withID) {
		return withID.SubjectID()
	}

	return ""
}

// guardError returns the Outcome of a guard error. Every guard error refuses
// the write.
func guardError(ctx context.Context, log *slog.Logger, w Write, record Recorder, err error) Outcome {
	// A nil *gate.RefusalError is an error that panics when the chain is
	// read. The guard gave no decision, so the write is refused before any
	// read of the chain.
	if refused, ok := errors.AsType[*gate.RefusalError](err); ok && refused == nil {
		faultlog.LogFault(
			ctx,
			log,
			"state guard gave a nil refusal",
			faultlog.CauseUnclassified,
			"stategate.nil_refusal",
		)

		return refuse(ctx, log, w, record, unavailable(errNilRefusal, "", GuardFailedText))
	}

	// The store is lost, or this binary is below the minimum binary version of
	// the schema. Neither is a decision of a gate, and neither is a refusal
	// that the client must keep: the write did not happen, and it may go to
	// another instance or run later. The check reads the chain of the error,
	// so it also finds the cause inside a refusal that says the decision
	// record could not be written.
	lost, belowMinimum := errors.Is(err, namespace.ErrUnavailable), errors.Is(err, schema.ErrBinaryBelowMinimum)

	// The gates did refuse this write, and only the record of it is lost. The
	// client may still send the write again, so the answer is the same. The
	// audit entry names the refusal.
	if entry, ok := unrecordedRefusal(err); ok {
		log.WarnContext(ctx, "state write refused, but the store did not take the decision record",
			slog.String("object", w.Unit.String()), slog.String("code", entry.code), slog.Any("error", err))
		record(ctx, entry.reason+UnrecordedText, entry.cause+CauseUnrecorded)

		if lost || belowMinimum {
			return Outcome{
				Allowed:     false,
				Unavailable: err,
				Refusal:     nil,
				Code:        "",
				Detail:      "",
				Record:      "",
				Basis:       "",
				Revision:    "",
				SubjectID:   "",
			}
		}

		// Any other error of the store is no reason to send the write again.
		// The entry is written, so refuse gets no recorder.
		return refuse(ctx, log, w, nil, notDecided(ctx, log, err))
	}

	if lost {
		return storeLost(ctx, log, w, record, err)
	}

	if belowMinimum {
		return storeCannotRecord(ctx, log, w, record, err)
	}

	subjectID := subjectIDOf(err)
	refused, ok := errors.AsType[*gate.RefusalError](err)
	if !ok || refused.Err == nil || jobModelDenial(refused) {
		var job *gate.JobClaim
		if ok {
			job = refused.Job
		}

		refused = notDecided(ctx, log, err)
		refused.Job = job
	}

	out := refuse(ctx, log, w, record, refused)
	out.SubjectID = subjectID

	return out
}

// recordLostStore writes the audit entry of a write that a lost store stopped. A
// store that fails at the check of a break-glass pass can have taken the
// decision record and the use of the pass, because an error at the commit does
// not say whether the store committed. So the entry names the pass and does not
// say whether it is used. Its cause is its own, so that the limiter never hides
// it behind another failure of the store.
func recordLostStore(ctx context.Context, record Recorder, err error, reason string) {
	if errors.Is(err, gate.ErrPassRefused) {
		record(
			ctx,
			"the store is unavailable, so the write is refused; it is not known whether the break-glass pass is used",
			causeStore+CausePassRefused,
		)

		return
	}

	record(ctx, reason, causeStore)
}

// refusalEntry is what the audit entry of a refused write says: the code of the
// refusal, the reason and the cause for the limiter.
type refusalEntry struct{ code, reason, cause string }

// newRefusalEntry returns the entry of the refusal refused with code.
func newRefusalEntry(refused error, code string) refusalEntry {
	e := refusalEntry{code: code, reason: "state.write refused with " + code, cause: code}
	if why, ok := errors.AsType[Reasoner](refused); ok {
		e.reason += ": " + errcode.OneLine(why.Reason())
	}
	if errors.Is(refused, gate.ErrPassRefused) {
		// A pass that someone else sends, or sends again, must differ from
		// a plain refusal in the audit log.
		e.reason += ", and the break-glass pass of the request was refused"
		e.cause += CausePassRefused
	}

	return e
}

// unrecordedRefusal returns the entry of the refusal of the gates whose decision
// record is lost, and true. It returns false when the gates did not refuse the
// write, and when they could not decide because the store was lost.
func unrecordedRefusal(err error) (refusalEntry, bool) {
	var none refusalEntry

	unrecorded, ok := errors.AsType[*gate.UnrecordedRefusalError](err)
	if !ok || unrecorded == nil || unrecorded.Refusal == nil ||
		errors.Is(unrecorded.Refusal, namespace.ErrUnavailable) {
		return none, false
	}

	code, known := gate.Code(unrecorded.Refusal)
	if !known {
		return none, false
	}

	return newRefusalEntry(unrecorded.Refusal, code), true
}

// jobModelDenial reports whether refused is a refusal of the job model: it
// wraps identity.ErrDenied and no gate sentinel. The guard puts the job claim
// on it, and the write is refused as each other denial of the credential.
func jobModelDenial(refused *gate.RefusalError) bool {
	_, known := gate.Code(refused)

	return !known && errors.Is(refused.Err, identity.ErrDenied)
}

// admitDecision allows a decision with the result allow or warn. Any other
// result refuses the write, because a guard that gives no error must still
// give a result that this server knows.
func (a *Admitter) admitDecision(
	ctx context.Context, log *slog.Logger, w Write, record Recorder, d gate.Decision,
) Outcome {
	// Defense in depth: the gate service gives an error for each result other
	// than allow and warn. This check stays so that a new result, or another
	// guard, cannot let a write through with no error. It does not rely on
	// the gate service.
	if d.Result == gate.ResultAllow || d.Result == gate.ResultWarn {
		return Outcome{
			Allowed:     true,
			Unavailable: nil,
			Refusal:     nil,
			Code:        "",
			Detail:      "",
			Record:      d.Record,
			Basis:       d.Basis,
			Revision:    d.Revision,
			SubjectID:   d.SubjectID(),
		}
	}

	faultlog.LogFault(
		ctx,
		log,
		"state guard gave an unknown result",
		faultlog.CauseUnclassified,
		"stategate.unknown_result",
	)

	return refuse(ctx, log, w, record,
		unavailable(fmt.Errorf("%w: %q", errUnknownResult, d.Result), d.Record, UnknownResultText))
}

// notDecided returns the refusal of an error that is not a decision: the guard
// could not decide (the store, the fence or the decision record failed), or a
// job token may not make the write.
func notDecided(ctx context.Context, log *slog.Logger, err error) *gate.RefusalError {
	if errors.Is(err, identity.ErrDenied) {
		return &gate.RefusalError{
			Err:      fmt.Errorf("%w: %w", gate.ErrDenied, err),
			Record:   "",
			Messages: []string{DeniedText},
			Job:      nil,
		}
	}

	faultlog.LogFault(ctx, log, "state guard failed", faultlog.Cause(err), "stategate.guard")

	return unavailable(err, "", GuardFailedText)
}

// unavailable returns the refusal of a guard that could not decide.
func unavailable(cause error, rec gate.RecordID, message string) *gate.RefusalError {
	return &gate.RefusalError{
		Err: fmt.Errorf("%w: %w", gate.ErrUnavailable, cause), Record: rec, Messages: []string{message}, Job: nil,
	}
}

// refuse writes the log line and the audit entry of a refusal and returns its
// Outcome. A nil record writes the log line only.
func refuse(ctx context.Context, log *slog.Logger, w Write, record Recorder, refused *gate.RefusalError) Outcome {
	code, ok := gate.Code(refused)
	if !ok {
		// Fail closed: a refusal with no known sentinel is still a refusal. It
		// takes the code of a guard that could not decide.
		code = errcode.GateUnavailable
	}

	// The job ID and the phase name come from the job record of the server. A
	// write by a person, and a refusal with no claim, log both fields empty.
	var jobID, phase string
	if refused.Job != nil {
		jobID, phase = refused.Job.Job, refused.Job.Phase
	}

	log.InfoContext(ctx, "state write refused", slog.String("object", w.Unit.String()),
		slog.String("code", code), slog.String("record", errcode.OneLine(string(refused.Record))),
		slog.String("job", errcode.OneLine(jobID)), slog.String("phase", errcode.OneLine(phase)),
		slog.Any("messages", logMessages(refused.Messages)))

	if record != nil {
		entry := newRefusalEntry(refused, code)
		record(ctx, entry.reason, entry.cause)
	}

	return Outcome{
		Allowed: false, Unavailable: nil, Refusal: refused, Code: code,
		Detail: Detail(refused, code, w.Unit.Namespace().String()), Record: "", Basis: "", Revision: "",
		SubjectID: "",
	}
}

// Detail returns the text of a refusal on one line: the gate messages, the
// error code, the ID of the decision record and the read route of the
// record, when the write names a namespace. Each CR and LF becomes a space,
// so that a message cannot add a line to a plain-text body or a log.
func Detail(refused *gate.RefusalError, code, ns string) string {
	return errcode.RefusalText(refused, code, ns)
}

// maxLogMessage is the maximum number of runes of one gate message in the
// "state write refused" log line. A longer message is cut and ends with "...".
const maxLogMessage = 256

// logMessages returns the gate messages of a refusal for the log: each hidden
// character (CR, LF, ESC, the other control and format characters) is
// removed, and each message
// is cut to maxLogMessage runes. A gate message is text that a user wrote.
// Defense in depth: the log handler quotes or escapes a field value too; this
// check stays so that a message cannot add a line or a terminal escape to a
// log handler that does not.
func logMessages(messages []string) []string {
	out := make([]string, 0, len(messages))

	for _, m := range messages {
		clean := strings.Map(func(r rune) rune {
			if ident.IsHiddenRune(r) {
				return -1
			}

			return r
		}, m)

		if runes := []rune(clean); len(runes) > maxLogMessage {
			clean = string(runes[:maxLogMessage]) + "..."
		}

		out = append(out, clean)
	}

	return out
}
