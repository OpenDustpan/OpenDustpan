// Package changehold models change holds. A change hold stops each new change
// of a stack or workspace after an apply or a destroy whose end is not
// confirmed.
//
// The server stores the hold when a step that changes resources starts. Only a
// signed result of the phase, in time, or a person ends it. So no code path at
// the end of a job must remember to set a hold: a path that nobody thought of
// leaves the hold in place.
//
// A hold names its unit by the stable ID, so a rename does not lose it. It
// survives the job, the apply claims of the job and a lock that the tool
// released.
package changehold

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Sentinel errors of this package and of the stores.
var (
	// ErrHeld reports a write on a unit with a change hold. The error that
	// carries it is a *HeldError, which names the job and the command that helps.
	ErrHeld = errors.New("unit has a change hold")
	// ErrNone reports a release on a unit with no hold that did not end.
	ErrNone = errors.New("the stack or workspace has no change hold")
	// ErrChanged reports a release whose jobs are not the jobs of the open
	// holds. Nothing changed.
	ErrChanged = errors.New("the change holds are not the ones of the request: read them again")
	// ErrInUse reports a release that would stop another holder from uploading state.
	ErrInUse = errors.New("another holder uses the workspace")
	// ErrJobRuns reports a release while the job of a hold still runs.
	ErrJobRuns = errors.New("the job of the change hold still runs: cancel the job first")
	// ErrInvalid reports a hold with a value that no write stores.
	ErrInvalid = errors.New("invalid change hold")
)

// Cause tells why a hold exists.
type Cause string

// CauseEndNotConfirmed is a change that has a recorded start and no confirmed
// end.
const CauseEndNotConfirmed Cause = "end-not-confirmed"

// OpenCode tells why a hold opened.
type OpenCode string

// The reason codes of an opening.
const (
	// OpenLeaseEnded is a lease that ended with no result.
	OpenLeaseEnded OpenCode = "lease-ended"
	// OpenLeaseLost is a result that says that the launcher lost its lease.
	OpenLeaseLost OpenCode = "lease-lost-reported"
	// OpenStepNotEnded is a result of a phase in which a changing step has no
	// end of its own.
	OpenStepNotEnded OpenCode = "step-not-ended"
	// OpenGivenBack is a phase that its runner gave back.
	OpenGivenBack OpenCode = "given-back"
	// OpenCanceled is a phase that a cancel ended with no result.
	OpenCanceled OpenCode = "canceled"
	// OpenReconciled is a job that the server ended, because its operation
	// ended first.
	OpenReconciled OpenCode = "reconciled"
	// OpenRestored is a hold that was not open when a restore ran.
	OpenRestored OpenCode = "restored"
	// OpenFinalStateMissing is a phase that ended with no stored final state:
	// the signed finish carried no final save, or the launcher kept or lost
	// the recovery file. A refresh cannot clear this hold.
	OpenFinalStateMissing OpenCode = "final-state-missing"
	// OpenFinalStateRefused is a phase whose last state write the server
	// refused, even when the launcher reported nothing.
	OpenFinalStateRefused OpenCode = "final-state-refused"
)

// Valid reports whether c is a code of this package.
func (c OpenCode) Valid() bool {
	switch c {
	case OpenLeaseEnded, OpenLeaseLost, OpenStepNotEnded, OpenGivenBack, OpenCanceled, OpenReconciled, OpenRestored,
		OpenFinalStateMissing, OpenFinalStateRefused:
		return true
	default:
		return false
	}
}

// EndKind tells how a hold ended.
type EndKind string

// The ends of a hold.
const (
	// EndConfirmed is a signed result of the phase, in time.
	EndConfirmed EndKind = "confirmed"
	// EndReleased is the release by a person.
	EndReleased EndKind = "released"
)

// Key names one hold. A unit has one hold for each cause, job and phase.
type Key struct {
	UnitID string
	Cause  Cause
	Job    string
	Phase  int
}

// Hold is one change hold.
type Hold struct {
	Key

	// Operation and Token name the durable claim that recorded the start.
	Operation string
	Token     int64
	StartedAt time.Time
	// OpenedAt is the time when the hold opened, or zero.
	OpenedAt time.Time
	OpenCode OpenCode
	// EndedAt is the time of the end, or zero.
	EndedAt time.Time
	EndKind EndKind
	// EndedBy is the person of a release, and EndReason the reason.
	EndedBy   string
	EndReason string

	// StateStored is true when the unit stored a durable final state version
	// of this attempt after the changing step began.
	StateStored bool
	// StateRefused is true when the server refused the last state write of
	// this attempt after the changing step began.
	StateRefused bool
	// BaseStateVersionID is the last durable state version of the unit of
	// this attempt: the version at the recorded start, then each stored
	// version. It is empty for a unit with no state.
	BaseStateVersionID string
}

// Validate returns an error that wraps ErrInvalid for a hold that no write
// stores. A store calls it on each row that it reads, so that a damaged row
// fails the read and the write that asked for it.
func (h *Hold) Validate() error {
	if h.unknownOpening() {
		// An authorized release preserves the original code. Backups must
		// still be able to read that history, never an open damaged row.
		if h.EndKind == EndReleased {
			return h.ValidateRelease()
		}

		return fmt.Errorf("%w: unknown opening code", ErrInvalid)
	}

	return h.validateRecord()
}

// maxUnitIDBytes bounds the stable ID of a held unit.
const maxUnitIDBytes = 128

// KnownUnitID reports whether id has the form of the stable ID of a unit: not
// empty, at most 128 bytes, and only ASCII letters, digits, "-" and "_".
func KnownUnitID(id string) bool {
	return id != "" && len(id) <= maxUnitIDBytes && !strings.ContainsFunc(id, notInUnitID)
}

// KnownUnitIDs checks the bound and the form of every stable ID before
// using a stored list in an audit entry or displaying it to an operator.
func KnownUnitIDs(units []string, limit int) bool {
	if len(units) > limit {
		return false
	}

	for _, id := range units {
		if !KnownUnitID(id) {
			return false
		}
	}

	return true
}

// notInUnitID reports whether r is outside of the characters of a stable ID.
func notInUnitID(r rune) bool {
	return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_'
}

// Lease is the claim that the durable operation of a hold has now. The zero
// value is an operation that does not exist or does not run.
type Lease struct {
	Token int64
	Until time.Time
}

// Ended reports whether the hold ended. An ended hold blocks nothing.
func (h *Hold) Ended() bool {
	return !h.EndedAt.IsZero()
}

// Live reports whether the job of h still runs its phase at now: the hold is not
// open, it did not end, and l is the live claim that recorded the start.
func (h *Hold) Live(l Lease, now time.Time) bool {
	return !h.Ended() && h.OpenedAt.IsZero() && l.Token == h.Token && now.Before(l.Until)
}

// Write is a write that asks whether a hold stops it.
type Write struct {
	// Job is the job that the server authenticated for this write, or empty.
	Job string
	// NewClaim is true for the registration of an apply claim.
	NewClaim bool
}

// Standing is what the store knows about the job of a hold, in the transaction
// of the write.
type Standing struct {
	Lease Lease
	// HasClaim is true when the job holds a live apply claim of the unit.
	HasClaim bool
	Now      time.Time
}

// Blocks reports whether h stops the write w.
//
// An open hold stops each write, also one of its own job. A hold whose job
// runs stops the writes of the others, because the job can have no lock at all.
// The exception is a new claim while the job holds a claim: the overlap rule of
// the claims decides that case, so applies that share nothing go on.
func (h *Hold) Blocks(w Write, s Standing) bool {
	switch {
	case h.Ended():
		return false
	case !h.Live(s.Lease, s.Now):
		return true
	case w.Job != "" && w.Job == h.Job:
		return false
	default:
		return !w.NewClaim || !s.HasClaim
	}
}

func (h *Hold) validateRecord() error {
	switch {
	case h.UnitID == "" || h.Job == "" || h.Operation == "":
		return fmt.Errorf("%w: the unit, the job or the operation is missing", ErrInvalid)
	case !KnownUnitID(h.UnitID):
		return fmt.Errorf("%w: the unit ID has an unknown form", ErrInvalid)
	case h.Cause != CauseEndNotConfirmed:
		return fmt.Errorf("%w: unknown cause", ErrInvalid)
	case h.Phase < 0 || h.Token < 1 || h.StartedAt.IsZero():
		return fmt.Errorf("%w: the phase, the claim or the start is missing", ErrInvalid)
	case h.OpenedAt.IsZero() != (h.OpenCode == ""):
		return fmt.Errorf("%w: the opening has no time or no known code", ErrInvalid)
	case len(h.BaseStateVersionID) > maxUnitIDBytes:
		return fmt.Errorf("%w: the base state version ID is too long", ErrInvalid)
	default:
		return h.validateEnd()
	}
}

// validateEnd checks the end of h.
func (h *Hold) validateEnd() error {
	person := h.EndedBy != "" && h.EndReason != ""
	none := h.EndedBy == "" && h.EndReason == ""
	ended, opened := h.Ended(), !h.OpenedAt.IsZero()

	// A hold that opened waits for a person, whatever result comes later.
	valid := map[EndKind]bool{
		"":           !ended && none,
		EndConfirmed: ended && none && !opened,
		EndReleased:  ended && person && opened,
	}[h.EndKind]
	if !valid {
		return fmt.Errorf("%w: the end does not fit its kind", ErrInvalid)
	}

	return nil
}

// The exit codes of a step that did not end by itself. A shell gives 128 plus
// the number of the signal, and the launcher does too.
const (
	exitNone        = -1
	firstSignalExit = 129
	lastSignalExit  = 159
)

// EndedByItself reports whether an exit code is the end of the process of a
// step, and not a signal or a process that the launcher lost. A tool can use a
// code of a signal too. The hold then stays, which is the strict side.
func EndedByItself(exitCode int) bool {
	return exitCode != exitNone && (exitCode < firstSignalExit || exitCode > lastSignalExit)
}

// Row is a hold that did not end, with what the store knows about its job.
type Row struct {
	// AcceptedOutcome belongs to the job document only. It never changes
	// whether a hold blocks a write.
	AcceptedOutcome string
	Hold            Hold
	Lease           Lease
	HasClaim        bool
}

// Unit names the stack or the workspace of a refused write.
type Unit struct {
	// Noun is the word of the tool for the unit, for example "Workspace".
	Noun      string
	Namespace string
	Name      string
	ID        string
}

// Refuse returns a *HeldError when one of rows, the holds of u, stops the write w
// at now. A damaged row returns an error that wraps ErrInvalid, so the write
// fails.
func Refuse(rows []Row, w Write, u Unit, now time.Time) error {
	return checkRows(rows, u, now, func(h *Hold, s Standing) bool {
		return h.Blocks(w, s)
	})
}

// checkRows checks each row before deciding whether it stops the write. A
// release by the tool needs only the open rows, but must check damaged rows too.
func checkRows(rows []Row, u Unit, now time.Time, blocks func(*Hold, Standing) bool) error {
	for i := range rows {
		h := &rows[i].Hold
		if err := h.Validate(); err != nil {
			return fmt.Errorf("read a change hold of unit %s: %w", u.ID, err)
		}

		// Defense in depth: the query reads the holds of one unit. This check
		// does not rely on it.
		if h.UnitID != u.ID {
			return fmt.Errorf("%w: the hold is on another unit than %s", ErrInvalid, u.ID)
		}

		if blocks(h, Standing{Lease: rows[i].Lease, HasClaim: rows[i].HasClaim, Now: now}) {
			return &HeldError{
				Noun: u.Noun, Name: u.Name, Namespace: u.Namespace, UnitID: u.ID, Job: h.Job,
				Running: h.Live(rows[i].Lease, now), OpenCode: h.OpenCode,
			}
		}
	}

	return nil
}

// HeldError is the refusal of a write on a held unit.
type HeldError struct {
	// Noun is the word of the tool for the unit, for example "Workspace".
	Noun      string
	Name      string
	Namespace string
	UnitID    string
	Job       string
	// Running is true while the job of the hold runs.
	Running bool
	// OpenCode is the reason of the opening when the hold is open, else empty.
	OpenCode OpenCode
}

// Error returns the refusal with the one command that helps.
func (e *HeldError) Error() string {
	if e.Running {
		return fmt.Sprintf("%s %s has a change hold: the job %s changes it now. "+
			"Wait for the end of the job, then try again", e.Noun, e.Name, e.Job)
	}
	if e.OpenCode == OpenFinalStateMissing || e.OpenCode == OpenFinalStateRefused {
		return fmt.Sprintf("%s %s has a change hold: Final state missing. Further writes are blocked. "+
			"Examine the infrastructure, then run %s", e.Noun, e.Name, e.ReleaseCommand())
	}

	return fmt.Sprintf("%s %s has a change hold: the end of the job %s is not confirmed. "+
		"Examine the infrastructure, then run %s",
		e.Noun, e.Name, e.Job, e.ReleaseCommand())
}

// ReleaseCommand names only the target of the request, without the job of
// the hold. A person who can cancel an update may lack permission to read jobs.
func (e *HeldError) ReleaseCommand() string {
	return fmt.Sprintf("opendustpan units release-hold --namespace %s %s --reason TEXT", e.Namespace, e.UnitID)
}

// Is reports whether target is ErrHeld.
func (e *HeldError) Is(target error) bool {
	return target == ErrHeld
}

// RefuseOpen checks a Pulumi cancel or a force-unlock without a reason. Only an open hold
// stops it. A live job can share the unit with a job whose hold opened.
func RefuseOpen(rows []Row, u Unit, now time.Time) error {
	return checkRows(rows, u, now, func(h *Hold, s Standing) bool {
		return !h.Ended() && !h.Live(s.Lease, s.Now)
	})
}

// ClaimInUseError identifies the first other live claim of the workspace.
// Job is empty for the local wrapper.
type ClaimInUseError struct {
	Claim     string
	Job       string
	Principal string
}

func (e *ClaimInUseError) Error() string {
	return fmt.Sprintf("%s: claim %q of %q", ErrInUse, e.Claim, e.Principal)
}

// Is reports whether target is ErrInUse.
func (e *ClaimInUseError) Is(target error) bool {
	return target == ErrInUse
}
