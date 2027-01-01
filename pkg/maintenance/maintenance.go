// Package maintenance models the installation state of OpenDustpan (ADR 38
// decision 4): normal operation or maintenance mode for a restore.
//
// The state lives in the database, so every server instance reads the same
// value. In maintenance mode the tool APIs answer 503 while the installation
// API and the probes stay available. The server enters maintenance mode only
// after the restore checks pass, and leaves it when the restore ends, also
// after a failure.
//
// The package holds no SQL and no HTTP. Each store adapter implements the
// Store port, and the conformance suite store/storetest.RunMaintenance
// exercises it before any adapter does.
package maintenance

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// States of an installation.
const (
	// StateNormal serves every API.
	StateNormal State = "normal"
	// StateMaintenance refuses tool calls with 503 while a restore runs.
	StateMaintenance State = "maintenance"
)

// maintenanceSubject names the principal of a force-unlock that maintenance
// mode makes, so the fence version of each released workspace says where it came from.
const maintenanceSubject = "maintenance"

// maintenanceReason is the reason in the audit entry of a force-unlock that
// maintenance mode makes.
const maintenanceReason = "maintenance mode started"

// DefaultCacheLimit bounds how long a Watcher trusts its read of the
// installation state. The limit only saves reads for the HTTP gate and the
// probes. A write never uses it: each write transaction reads the stored
// state itself (ErrInMaintenance).
const DefaultCacheLimit = 2 * time.Second

// Sentinel errors returned by this package and by Store implementations.
var (
	// ErrInvalidState reports a state that is neither normal nor maintenance.
	ErrInvalidState = errors.New("invalid installation state")
	// ErrActiveWork reports that entering maintenance mode found a running
	// update or run, or a job that changes resources. The error text names each
	// update and run as a unit reference, and each job by its ID and its unit.
	ErrActiveWork = errors.New("cannot enter maintenance mode while work is active")
	// ErrInMaintenance reports a write that the store refused because the
	// installation is in maintenance mode. A store adapter checks the stored
	// state in each write transaction, so the refusal holds on every instance
	// at once, at installation scope too, and without a wait for a cache.
	// A store that cannot read the state refuses the write with
	// ErrUnavailable: it never admits the write.
	ErrInMaintenance = namespace.ErrInMaintenance
	// ErrStateChanged reports that a conditional write found another state
	// than expected: another instance entered or left first. The caller
	// re-reads the state instead of overwriting it.
	ErrStateChanged = errors.New("installation state changed")
	// ErrHeld reports a leave while the hold of the service keeps
	// maintenance mode: a change of the audit chain waits for its approval
	// or its migration.
	ErrHeld = errors.New("maintenance mode is held until the audit chain change ends")
	// ErrRestoreUnchecked reports a leave of the maintenance mode that a restore
	// keeps, because its live data did not pass its checks, when the leave names
	// no restore or another one, or when that restore still runs. The error is an
	// *UncheckedRestoreError.
	ErrRestoreUnchecked = errors.New("the live data of a restore did not pass its checks")
	// ErrNoUncheckedRestore reports a leave that names a restore while no
	// restore keeps maintenance mode.
	ErrNoUncheckedRestore = errors.New("no restore keeps maintenance mode")
	// ErrUnavailable reports that the installation state cannot be read or
	// stored. Store adapters translate driver failures to it, so callers
	// never see driver text.
	ErrUnavailable = errors.New("installation state unavailable")
	// ErrBusy reports an enter of maintenance mode that waited for the
	// writes in flight for the bound of the store, and gave up. The state
	// did not change. The caller tries again later.
	ErrBusy = errors.New("cannot enter maintenance mode: the writes in flight did not end in time")
)

// State is the installation state: normal or maintenance.
type State string

// String returns the state as a plain string.
func (s State) String() string {
	return string(s)
}

// ParseState validates s as an installation state.
func ParseState(s string) (State, error) {
	switch State(s) {
	case StateNormal:
		return StateNormal, nil
	case StateMaintenance:
		return StateMaintenance, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrInvalidState, s)
	}
}

// Store is the persistence port for the installation state. It describes the
// installation, not one namespace, so its rows carry no fence, as with the
// backup registry. Every SQL adapter serves it from one database connection.
type Store interface {
	// GetState returns the installation state. A fresh database reads
	// normal: the migration seeds the one row. It reports ErrUnavailable
	// when the state cannot be read, when the row is missing, and when the
	// stored value is outside the known set: an unknown stored value is a
	// server fault, never a bad request.
	GetState(ctx context.Context) (State, error)
	// SetState stores state in the seeded row. It reports ErrInvalidState
	// for any other value and ErrUnavailable when the state cannot be
	// stored, also when the row is missing: it never creates the row. A
	// store that waits for the writes in flight before it enters maintenance
	// mode bounds that wait, and reports ErrBusy and changes nothing when the
	// bound ends first.
	SetState(ctx context.Context, state State) error
	// SetStateIf stores next only when the stored state is expected: one
	// compare-and-set, so enters on several instances of one database stay
	// ordered. It reports ErrStateChanged when the stored state is not
	// expected and changes nothing, ErrInvalidState for any other expected
	// or next value, and ErrUnavailable when the state cannot be stored. It
	// reports ErrBusy as SetState does. A move from maintenance to normal
	// reports ErrRestoreUnchecked and changes nothing while the live data of a
	// restore did not pass its checks. The check runs in the transaction of the
	// move.
	SetStateIf(ctx context.Context, expected, next State) error
	// EnterMaintenance runs SetStateIf from normal to maintenance, and returns
	// the number of this entry. A store counts each entry, also a SetStateIf
	// from maintenance to maintenance, which is an entry that finds the mode
	// on. It also counts each end of maintenance mode. A restore keeps the
	// counts of the live installation and never takes them from the backup.
	EnterMaintenance(ctx context.Context) (int64, error)
	// MoveBack stores normal when the stored state is maintenance and entry is
	// the number of the last entry. It reports ErrStateChanged and changes
	// nothing when the state is normal or when another entry came after this
	// one: that caller has the answer that the mode is on. It does not read
	// the wait of the audit chain, because an enter that found active work
	// must move back to normal also while a change waits.
	MoveBack(ctx context.Context, entry int64) error
	// LeaveMaintenance stores normal when the stored state is maintenance and
	// no change of the audit chain waits. It reads the wait in the
	// transaction of the write and with a lock on the record of the chain, so
	// a change that another instance marks at the same time either stops this
	// leave or enters maintenance mode after it. It reports ErrHeld while a
	// change waits, ErrRestoreUnchecked as SetStateIf does, and
	// ErrStateChanged when the stored state is normal, and then changes
	// nothing. In the same transaction it clears the note that
	// the chain entered maintenance mode, because the note is about the stay
	// that ends. An enter with SetStateIf clears the note of an earlier stay
	// too.
	LeaveMaintenance(ctx context.Context) error
}

// UncheckedRestoreError is an ErrRestoreUnchecked that names the restore.
type UncheckedRestoreError struct {
	// Restore is the ID of the restore that keeps maintenance mode.
	Restore string
	// Running reports that the restore still checks its live data. No leave
	// ends the mode before the restore ends.
	Running bool
}

// Error implements error.
func (e *UncheckedRestoreError) Error() string {
	if e.Running {
		return "restore " + e.Restore + " still checks its live data: wait for its end to leave maintenance mode"
	}

	return ErrRestoreUnchecked.Error() + ": name the restore " + e.Restore + " to leave maintenance mode"
}

// Unwrap returns ErrRestoreUnchecked.
func (e *UncheckedRestoreError) Unwrap() error { return ErrRestoreUnchecked }

// StateWriter changes the installation state for a caller that holds a
// claim, for example a restore that runs as a durable operation. The
// service methods EnterWith and LeaveWith run the sequence of Enter and
// Leave, and make each state write through it. Then a caller that lost its
// claim can never enter or leave maintenance mode.
type StateWriter interface {
	// SetStateIf stores next only when the stored state is expected, with
	// the rules of Store.SetStateIf, and with the claim check of the caller
	// in the same transaction. It returns the error of the claim check
	// first, and changes nothing then. From normal to maintenance it is an
	// entry of the caller. From maintenance to maintenance it counts an entry
	// that finds the mode on. From maintenance to normal it moves the entry
	// of the caller back, with the rules of Store.MoveBack: it reports
	// ErrStateChanged when another entry came after it.
	SetStateIf(ctx context.Context, expected, next State) error
	// LeaveMaintenance leaves maintenance mode with the rules of
	// Store.LeaveMaintenance, and with the claim check of the caller first,
	// as in SetStateIf.
	LeaveMaintenance(ctx context.Context) error
	// Check returns nil while the claim of the caller is live. EnterWith
	// calls it just before it cancels unit, the reference of one active
	// work, and cancels nothing when it fails. A writer can store the cancel
	// of unit for its audit in the same check, so the record exists before
	// the cancel.
	Check(ctx context.Context, unit string) error
	// Actor names the caller in the audit entry of each cancel, for example
	// the restore ID and the claim token.
	Actor() string
}

// Service enters and leaves maintenance mode. The zero value is not usable:
// call NewService. Enter and Leave hold one mutex, so calls in one process
// run one after another instead of canceling the same work twice or
// interleaving a read-modify-write with an enter. Enters on different
// instances serialize on the stored state: each enter writes maintenance
// only when the stored state is still normal, so a loser re-reads instead
// of overwriting the winner; the non-force rollback writes normal only when
// no other entry came after the entry that this enter wrote, so it never ends
// the maintenance mode of another caller. The winner always re-checks for active work
// after its write, so work that started before the write is still caught.
type Service struct {
	store      Store
	namespaces *namespace.Service
	stacks     *stack.Service
	updates    *stack.Updates
	workspaces *workspace.Service
	jobs       Jobs
	hold       func(ctx context.Context) (bool, error)
	mu         sync.Mutex
}

// Config holds the dependencies of a Service.
type Config struct {
	Store      Store
	Namespaces *namespace.Service
	Stacks     *stack.Service
	Updates    *stack.Updates
	Workspaces *workspace.Service
	// Jobs lists the jobs that change resources now. Nil is for a server with
	// no job store: such a server runs no job.
	Jobs Jobs
	// Hold, when it is not nil, reports whether maintenance mode must stay:
	// Leave refuses with ErrHeld while it reports true. Nil holds nothing.
	Hold func(ctx context.Context) (bool, error)
}

// NewService returns a Service. Every dependency is required, except Jobs
// and Hold.
func NewService(cfg Config) (*Service, error) {
	switch {
	case cfg.Store == nil:
		return nil, fmt.Errorf("%w: maintenance store", ErrMissingDependency)
	case cfg.Namespaces == nil:
		return nil, fmt.Errorf("%w: namespace service", ErrMissingDependency)
	case cfg.Stacks == nil:
		return nil, fmt.Errorf("%w: stack service", ErrMissingDependency)
	case cfg.Updates == nil:
		return nil, fmt.Errorf("%w: update service", ErrMissingDependency)
	case cfg.Workspaces == nil:
		return nil, fmt.Errorf("%w: workspace service", ErrMissingDependency)
	}

	//nolint:exhaustruct_v5 // The enter mutex starts zero; only the dependencies are set.
	return &Service{
		store:      cfg.Store,
		namespaces: cfg.Namespaces,
		stacks:     cfg.Stacks,
		updates:    cfg.Updates,
		workspaces: cfg.Workspaces,
		jobs:       cfg.Jobs,
		hold:       cfg.Hold,
	}, nil
}

// ErrMissingDependency reports a Config without a required dependency.
var ErrMissingDependency = errors.New("missing dependency")

// maxForceAttempts bounds the attempts of a forced Enter. Work that starts
// between the cancel and the write of the state makes an attempt end with
// ErrActiveWork. A forced Enter tries again, and each new attempt cancels
// that work. A writer that keeps starting work then fails the call after
// this many attempts instead of looping without end.
const maxForceAttempts = 3

// ActiveWorkError is the ErrActiveWork answer. It names the work that blocked
// the enter and, for a forced enter, the work that the attempts canceled
// before the enter gave up.
type ActiveWorkError struct {
	// Work holds the references of the work that blocked the enter, in a
	// stable order: the unit reference of an update or a run, and the ID and
	// the unit of a job.
	Work []string
	// HasJobs reports whether a job that changes resources is in Work.
	HasJobs bool
	// Canceled holds the unit references that a forced enter canceled
	// before it gave up, in a stable order. It is empty without force.
	Canceled []string
	// StaysOn reports that maintenance mode is on although the enter failed:
	// another caller entered it too, after this enter turned it on.
	StaysOn bool
}

// staysOnHelp says why the mode is on after a refused enter, and what to do.
const staysOnHelp = "maintenance mode stays on, because another caller entered it too: " +
	"leave maintenance mode, and enter it again when the work ends"

// Error returns the sentinel text with the references of Work. When a job is
// in Work, the text also gives the ways out.
func (e *ActiveWorkError) Error() string {
	text := ErrActiveWork.Error() + ": " + strings.Join(e.Work, ", ")
	if e.HasJobs {
		text += "; " + jobsHelp
	}

	if e.StaysOn {
		text += "; " + staysOnHelp
	}

	return text
}

// Unwrap lets errors.Is match ErrActiveWork.
func (e *ActiveWorkError) Unwrap() error { return ErrActiveWork }

// CanceledError wraps a failure of a forced enter, other than ErrActiveWork,
// that came after the enter canceled work. The cancel stays: the error names
// the units so that the caller can tell the operator what stopped. It
// unwraps to Err.
type CanceledError struct {
	// Err is the failure of the enter.
	Err error
	// Canceled holds the unit references that the forced enter canceled
	// before it failed, in a stable order.
	Canceled []string
}

// Error returns the text of Err and the unit references of Canceled.
func (e *CanceledError) Error() string {
	return fmt.Sprintf("%v (canceled before the failure: %s)", e.Err, strings.Join(e.Canceled, ", "))
}

// Unwrap returns Err, so errors.Is and errors.As reach the failure.
func (e *CanceledError) Unwrap() error { return e.Err }

// EnterResult names the work that entering maintenance mode canceled. Each
// entry is a unit reference, for example "pulumi:acme/web/prod".
type EnterResult struct {
	// Entered reports whether this enter moved the installation to maintenance
	// mode. It is false when the state was maintenance already, or when another
	// instance entered first.
	Entered  bool
	Canceled []string
	// Left holds the references of the jobs that change resources and that
	// maintenance mode did not stop, in a stable order: after an enter with
	// force, or when maintenance mode was on already. It holds the text
	// JobsUnknown when the server could not list the jobs.
	Left []string
}

// Get returns the installation state.
func (s *Service) Get(ctx context.Context) (State, error) {
	state, err := s.store.GetState(ctx)
	if err != nil {
		return "", fmt.Errorf("get installation state: %w", err)
	}

	return state, nil
}

// Enter moves the installation to maintenance mode. While an update or a run
// is active it reports ErrActiveWork naming each one, unless force cancels
// them first and the result names what it canceled. A job that changes
// resources stops an enter without force too. With force, no job stops the
// enter, also when the server cannot read the jobs: a restore can be the
// repair of a damaged job row. The result names the jobs that still run.
// Entering twice keeps maintenance mode: the result holds what this call
// canceled, if anything, and the jobs that still run.
//
// Enter holds the service mutex, so two concurrent enters cannot cancel the
// same work twice: the second one sees maintenance mode and cancels nothing.
// The write is a compare-and-set on normal, so two enters on different
// instances cannot both win: the loser re-reads, sees maintenance, and
// answers what it canceled, if anything. When the re-read finds normal (a
// leave or a rollback landed in between), the enter tries again from the
// fresh state. After the write, Enter lists the active work again: an update
// or a run that started between the first check and the write is still
// active during maintenance. In that case Enter moves back to normal and
// reports ErrActiveWork naming it. With force Enter then tries again and the
// new attempt cancels that work, up to maxForceAttempts attempts. When
// writers keep starting work, the last attempt reports an *ActiveWorkError
// that names the work and every unit that the attempts canceled. A start
// after the second check meets the tool adapters, which answer 503.
func (s *Service) Enter(ctx context.Context, force bool) (EnterResult, error) {
	return s.EnterWith(ctx, EnterOptions{Force: force, Writer: newStoreWriter(s.store)})
}

// EnterOptions are the options of EnterWith and RecheckWith: whether to
// cancel the active work, and the writer of each state write.
type EnterOptions struct {
	Force  bool
	Writer StateWriter
}

// EnterWith runs Enter with opts.Force, and makes each state write through
// w, which is opts.Writer: the write of
// maintenance, and the move back to normal when work raced it. It calls
// w.Check just before each cancel of active work, and cancels nothing when
// the check fails. Each release of a lock names w.Actor in its audit entry.
// When the state is already maintenance, it only counts this entry, so that
// an earlier entry that moves back does not end the mode, and it refuses
// nothing. The result then names the jobs that still change resources, so that
// a caller whose earlier enter failed learns of them.
func (s *Service) EnterWith(ctx context.Context, opts EnterOptions) (EnterResult, error) {
	force, w := opts.Force, opts.Writer

	s.mu.Lock()
	defer s.mu.Unlock()

	var canceled []string

	for attempt := 1; ; attempt++ {
		retry, res, err := s.enterAttempt(ctx, force, w)
		canceled = append(canceled, res.Canceled...)

		// An enter that lost its write starts over. Work that raced a
		// successful write only permits a bounded retry with force.
		if retry && (err == nil || force && attempt < maxForceAttempts) {
			continue
		}

		blocked, isBlocked := errors.AsType[*ActiveWorkError](err)
		isBlocked = isBlocked && blocked != nil

		if err == nil {
			slices.Sort(canceled)

			return EnterResult{Entered: res.Entered, Canceled: canceled, Left: res.Left}, nil
		}

		if len(canceled) > 0 {
			slices.Sort(canceled)

			if isBlocked {
				blocked.Canceled = canceled
			} else {
				err = &CanceledError{Err: err, Canceled: canceled}
			}
		}

		return EnterResult{Entered: false, Canceled: nil, Left: nil}, err
	}
}

// Leave moves the installation back to normal operation. Leaving twice keeps
// normal operation. It holds the service mutex, the same critical section as
// Enter, so an overlapping enter and leave run one after another: the final
// state is the one the last call wrote, and each caller reports it. While
// the hold reports true, Leave reports ErrHeld and keeps maintenance mode.
func (s *Service) Leave(ctx context.Context) error {
	return s.LeaveWith(ctx, newStoreWriter(s.store))
}

// LeaveWith runs Leave, and makes the write of normal through w.
func (s *Service) LeaveWith(ctx context.Context, w StateWriter) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	state, err := s.store.GetState(ctx)
	if err != nil {
		return fmt.Errorf("get installation state: %w", err)
	}

	if state == StateNormal {
		return nil
	}

	// Defense in depth: LeaveMaintenance reads the waiting change of the audit
	// chain again in its transaction. This check stays, because it covers a
	// hold that the store does not know. The read of the store covers a change
	// that starts to wait after this check.
	if s.hold != nil {
		held, holdErr := s.hold(ctx)
		if holdErr != nil {
			return fmt.Errorf("read the maintenance hold: %w", holdErr)
		}

		if held {
			return ErrHeld
		}
	}

	// A leave that found normal lost to another leave, and the state is what
	// this leave wants. A writer with a claim also refuses with this error when
	// another caller entered the mode too: the mode then stays for that caller.
	if err := w.LeaveMaintenance(ctx); err != nil && !errors.Is(err, ErrStateChanged) {
		return fmt.Errorf("leave maintenance mode: %w", err)
	}

	return nil
}

// Held reports whether the hold of the server keeps maintenance mode, so
// that a leave would answer ErrHeld. With no hold it reports false.
func (s *Service) Held(ctx context.Context) (bool, error) {
	if s.hold == nil {
		return false, nil
	}

	held, err := s.hold(ctx)
	if err != nil {
		return false, fmt.Errorf("read the maintenance hold: %w", err)
	}

	return held, nil
}

// RecheckWith lists the active work again while the state is maintenance,
// as the second list of EnterWith does, and cancels it with opts.Force,
// through the writer w of opts. It is for
// a caller that entered maintenance mode, lost its claim before it confirmed
// the enter, and runs again under a new claim: the write of maintenance is
// done, so EnterWith would skip the list. Without force it moves back to
// normal through w and reports ErrActiveWork when work is active. With force,
// the result names the jobs that still run. It calls w.Check just before each
// cancel.
func (s *Service) RecheckWith(ctx context.Context, opts EnterOptions) (EnterResult, error) {
	w := opts.Writer

	s.mu.Lock()
	defer s.mu.Unlock()

	active, left, err := s.blockingWork(ctx, opts)
	if err != nil {
		return EnterResult{Entered: false, Canceled: nil, Left: nil}, err
	}

	if len(active) == 0 {
		return EnterResult{Entered: false, Canceled: nil, Left: left}, nil
	}

	if !opts.Force {
		_, refusal := s.refuseEntered(ctx, w, active)

		return EnterResult{Entered: false, Canceled: nil, Left: nil}, refusal
	}

	canceled, err := s.cancelWork(ctx, w, active)
	if err != nil {
		return EnterResult{Entered: false, Canceled: nil, Left: nil}, err
	}

	return EnterResult{Entered: false, Canceled: canceled, Left: left}, nil
}

// storeWriter is the StateWriter of Enter and Leave: the store, with no
// claim to check.
type storeWriter struct {
	store Store
	// entry is the number of the last entry of this writer, or noEntry.
	entry int64
}

// noEntry is the number of a writer that did not enter. No entry has it.
const noEntry = -1

// newStoreWriter returns the writer of one Enter or Leave.
func newStoreWriter(store Store) *storeWriter {
	return &storeWriter{store: store, entry: noEntry}
}

// SetStateIf implements StateWriter.
func (w *storeWriter) SetStateIf(ctx context.Context, expected, next State) error {
	switch {
	case expected == StateNormal && next == StateMaintenance:
		entry, err := w.store.EnterMaintenance(ctx)
		if err != nil {
			return err
		}

		w.entry = entry

		return nil
	case expected == StateMaintenance && next == StateNormal:
		return w.store.MoveBack(ctx, w.entry)
	default:
		return w.store.SetStateIf(ctx, expected, next)
	}
}

// LeaveMaintenance implements StateWriter.
func (w *storeWriter) LeaveMaintenance(ctx context.Context) error {
	return w.store.LeaveMaintenance(ctx)
}

// Check implements StateWriter: the store has no claim.
func (*storeWriter) Check(context.Context, string) error { return nil }

// Actor implements StateWriter: Enter and Leave of a request name no actor.
func (*storeWriter) Actor() string { return "" }

// enterAttempt runs one enter attempt: read the state, check for active
// work, cancel it with force, and write maintenance with a compare-and-set.
// It reports retry when the write lost to another instance and the state
// moved back to normal. With a refusal it reports retry only when the
// rollback succeeded or the state is known to be normal again.
//
//nolint:revive // The force flag is the API: ADR 38 decision 5 names it, and the route maps it from the request body.
func (s *Service) enterAttempt(ctx context.Context, force bool, w StateWriter) (bool, EnterResult, error) {
	state, err := s.store.GetState(ctx)
	if err != nil {
		return false, EnterResult{
			Entered:  false,
			Canceled: nil,
			Left:     nil,
		}, fmt.Errorf(
			"get installation state: %w",
			err,
		)
	}

	if state == StateMaintenance {
		return s.join(ctx, w, nil)
	}

	active, _, err := s.blockingWork(ctx, EnterOptions{Force: force, Writer: w})
	if err != nil {
		return false, EnterResult{Entered: false, Canceled: nil, Left: nil}, err
	}

	if len(active) > 0 && !force {
		return false, EnterResult{Entered: false, Canceled: nil, Left: nil}, activeWorkError(active)
	}

	var canceled []string

	if force {
		var cancelErr error

		canceled, cancelErr = s.cancelWork(ctx, w, active)
		if cancelErr != nil {
			return false, EnterResult{Entered: false, Canceled: nil, Left: nil}, cancelErr
		}
	}

	setErr := s.setStateIf(ctx, w, StateNormal, StateMaintenance)
	if setErr != nil {
		if !errors.Is(setErr, ErrStateChanged) {
			// The cancel stays: the result names it, and Enter attaches it to the error.
			return false, EnterResult{Entered: false, Canceled: canceled, Left: nil}, setErr
		}

		return s.enterRaced(ctx, w, canceled)
	}

	// With force too: once the state is maintenance, a cancel is a checked
	// write and maintenance mode refuses it. Work that raced the write moves
	// the installation back to normal and the caller enters again.
	var already activeWork
	if force {
		already = active
	}

	// The result holds what this attempt canceled also when work raced the
	// write: a forced Enter that gives up names it in the error.
	retry, raced, racedErr := s.refuseRaced(ctx, EnterOptions{Force: force, Writer: w}, already)

	return retry, EnterResult{Entered: racedErr == nil, Canceled: canceled, Left: raced.Left}, racedErr
}

// enterRaced answers a lost compare-and-set: another instance changed the
// state after this enter read it. Maintenance means someone else entered:
// this enter owns nothing and answers what it canceled, if anything. The
// winner looks for raced work itself and names it to its own caller. Normal means a leave or
// a rollback landed in between: the caller tries again from it.
func (s *Service) enterRaced(ctx context.Context, w StateWriter, canceled []string) (bool, EnterResult, error) {
	state, err := s.store.GetState(ctx)
	if err != nil {
		return false, EnterResult{
			Entered:  false,
			Canceled: nil,
			Left:     nil,
		}, fmt.Errorf(
			"get installation state: %w",
			err,
		)
	}

	if state == StateMaintenance {
		return s.join(ctx, w, canceled)
	}

	return true, EnterResult{Entered: false, Canceled: canceled, Left: nil}, nil
}

// join answers an enter that finds maintenance mode on. It counts the entry
// first, so that the entry that turned the mode on cannot move back after this
// answer. When the mode ended before the count, it reports retry.
func (s *Service) join(ctx context.Context, w StateWriter, canceled []string) (bool, EnterResult, error) {
	err := s.setStateIf(ctx, w, StateMaintenance, StateMaintenance)

	switch {
	case errors.Is(err, ErrStateChanged):
		return true, EnterResult{Entered: false, Canceled: canceled, Left: nil}, nil
	case err != nil:
		return false, EnterResult{Entered: false, Canceled: canceled, Left: nil}, err
	default:
		return false, EnterResult{Entered: false, Canceled: canceled, Left: s.jobsNow(ctx)}, nil
	}
}

// refuseRaced answers work that started between the enter check and its
// write: it moves back to normal and reports ErrActiveWork naming it. The
// rollback names its entry, so it moves back only when no other entry came
// after it: it never ends the maintenance mode of another caller. When
// another entry came or the mode ended (ErrStateChanged), the raced work is
// still reported, but the state is left alone, and the error says so when the
// mode is on. Work in already is not raced: a
// forced enter met it before the write and left it (a client-encrypted
// state keeps its lock). The result of a forced enter names the jobs that
// still run after the write. When the server cannot list the work, it moves
// back to normal too: a second enter would find maintenance and list nothing.
func (s *Service) refuseRaced(ctx context.Context, opts EnterOptions, already activeWork) (bool, EnterResult, error) {
	found, left, err := s.blockingWork(ctx, opts)
	if err != nil {
		if backErr := s.moveBack(ctx, opts.Writer); backErr != nil && !errors.Is(backErr, ErrStateChanged) {
			err = errors.Join(err, backErr)
		}

		return false, EnterResult{Entered: false, Canceled: nil, Left: nil}, err
	}

	raced := make(activeWork, 0, len(found))

	for _, u := range found {
		if !slices.ContainsFunc(already, func(a activeUnit) bool { return sameUnit(a, u) }) {
			raced = append(raced, u)
		}
	}

	if len(raced) == 0 {
		return false, EnterResult{Entered: false, Canceled: nil, Left: left}, nil
	}

	retry, refusal := s.refuseEntered(ctx, opts.Writer, raced)

	return retry, EnterResult{Entered: false, Canceled: nil, Left: nil}, refusal
}

// moveBackTimeout bounds each store call when moving back to normal.
const moveBackTimeout = 10 * time.Second

// moveBack moves the state of this enter from maintenance back to normal. The
// write also runs when the caller of the enter is gone, so that a request that
// ends early does not leave maintenance mode on.
func (s *Service) moveBack(ctx context.Context, w StateWriter) error {
	backCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), moveBackTimeout)
	defer cancel()

	return s.setStateIf(backCtx, w, StateMaintenance, StateNormal)
}

// refuseEntered answers work that an enter found after its write of
// maintenance. It moves back to normal and reports ErrActiveWork that names
// the work. When the move back finds another state (ErrStateChanged), it
// leaves the state alone. The error then says whether the mode is on: another
// caller entered it too, so a new attempt of this enter would find it on and
// would not look for the work.
// A retry is safe only when the mode is off. A failed state read or an
// active maintenance mode could let a retry hide the raced work.
func (s *Service) refuseEntered(ctx context.Context, w StateWriter, work activeWork) (bool, error) {
	err := s.moveBack(ctx, w)
	if err == nil {
		return true, activeWorkError(work)
	}

	if !errors.Is(err, ErrStateChanged) {
		return false, err
	}

	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), moveBackTimeout)
	defer cancel()

	state, err := s.store.GetState(readCtx)
	if err != nil {
		return false, fmt.Errorf("%w: get installation state: %w", activeWorkError(work), err)
	}

	if state == StateMaintenance {
		return false, &ActiveWorkError{Work: work.names(), HasJobs: work.hasJobs(), Canceled: nil, StaysOn: true}
	}

	return true, activeWorkError(work)
}

// activeWorkError reports ErrActiveWork naming each unit of work.
func activeWorkError(work activeWork) error {
	return &ActiveWorkError{Work: work.names(), HasJobs: work.hasJobs(), Canceled: nil, StaysOn: false}
}

// setStateIf stores next through w only when the stored state is expected.
func (*Service) setStateIf(ctx context.Context, w StateWriter, expected, next State) error {
	if err := w.SetStateIf(ctx, expected, next); err != nil {
		return fmt.Errorf("set installation state %q: %w", next, err)
	}

	return nil
}

// activeUnit is one running update, locked workspace or active job with its
// reference. It holds only the references and IDs the cancel needs, not the
// full update or workspace, so listing the active work copies little. An
// update unit leaves workspaceID empty; a workspace unit leaves the update
// fields empty. A job sets only jobID.
type activeUnit struct {
	reference   string
	updateRef   stack.Ref
	updateID    stack.UpdateID
	workspaceID workspace.ID
	isUpdate    bool
	jobID       string
}

// sameUnit reports whether a and b name the same running update, the same
// locked workspace or the same job.
func sameUnit(a, b activeUnit) bool {
	return a.reference == b.reference && a.updateID == b.updateID && a.workspaceID == b.workspaceID &&
		a.isUpdate == b.isUpdate && a.jobID == b.jobID
}

// activeWork holds every running update, locked workspace and active job of
// the installation.
type activeWork []activeUnit

// hasJobs reports whether a job is in w.
func (w activeWork) hasJobs() bool {
	return slices.ContainsFunc(w, func(u activeUnit) bool { return u.jobID != "" })
}

// names returns the unit references in a stable order.
func (w activeWork) names() []string {
	out := make([]string, 0, len(w))
	for _, u := range w {
		out = append(out, u.reference)
	}

	slices.Sort(out)

	return out
}

// JobsUnknown is the text of EnterResult.Left when the server could not list
// the jobs that still run.
const JobsUnknown = "the jobs are unknown: the server could not list them"

// blockingWork returns the work that stops an enter, and the references of
// the jobs that a forced enter leaves. Without force, a job stops the enter,
// and a job list that fails stops it too: fail closed. With force, neither
// stops it. A database that does not answer is no damaged list, so its error
// stops the enter also with force.
func (s *Service) blockingWork(ctx context.Context, opts EnterOptions) (activeWork, []string, error) {
	work, err := s.activeWork(ctx)
	if err != nil {
		return nil, nil, err
	}

	jobs, err := s.activeJobs(ctx)

	switch {
	case err == nil && opts.Force:
		return work, jobs.names(), nil
	case err == nil:
		return append(work, jobs...), nil, nil
	case opts.Force && ctx.Err() == nil && !errors.Is(err, namespace.ErrUnavailable):
		return work, []string{JobsUnknown}, nil
	default:
		return nil, nil, err
	}
}

// activeWork lists every running mutating update and every locked workspace
// of the installation. A locked workspace is an active run: OpenTofu holds
// the lock while it changes state.
func (s *Service) activeWork(ctx context.Context) (activeWork, error) {
	namespaces, err := s.namespaces.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list namespaces: %w", err)
	}

	var out activeWork

	for i := range namespaces {
		ns := namespaces[i].Name

		updates, err := s.activeUpdates(ctx, ns)
		if err != nil {
			return nil, err
		}

		out = append(out, updates...)

		locked, err := s.lockedWorkspaces(ctx, ns)
		if err != nil {
			return nil, err
		}

		out = append(out, locked...)
	}

	slices.SortFunc(out, func(a, b activeUnit) int { return strings.Compare(a.reference, b.reference) })

	return out, nil
}

// jobsNow returns the references of the jobs that change resources while
// maintenance mode is on. It only reads. A list that fails gives JobsUnknown.
func (s *Service) jobsNow(ctx context.Context) []string {
	jobs, err := s.activeJobs(ctx)
	if err != nil {
		return []string{JobsUnknown}
	}

	return jobs.names()
}

// activeJobs returns the jobs that change resources now. One list answers for
// the installation, so the read count does not grow with the number of
// namespaces.
func (s *Service) activeJobs(ctx context.Context) (activeWork, error) {
	if s.jobs == nil {
		return nil, nil
	}

	jobs, err := s.jobs.ActiveJobs(ctx)
	if err != nil {
		return nil, fmt.Errorf("active jobs: %w", err)
	}

	out := make(activeWork, 0, len(jobs))

	for _, j := range jobs {
		out = append(out, activeUnit{
			reference:   j.reference(),
			updateRef:   stack.Ref{Namespace: "", Project: "", Stack: ""},
			updateID:    "",
			workspaceID: "",
			isUpdate:    false,
			jobID:       j.ID,
		})
	}

	return out, nil
}

// activeUpdates returns the running mutating updates of one namespace. One
// store read answers for every stack, so the read count does not grow with the
// number of stacks.
func (s *Service) activeUpdates(ctx context.Context, ns namespace.Name) (activeWork, error) {
	updates, err := s.updates.ActiveInNamespace(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("active updates in %q: %w", ns, err)
	}

	var out activeWork

	for i := range updates {
		u := updates[i]

		ref, err := unitObject(
			"pulumi",
			u.Ref.Namespace,
			u.Ref.Project.String()+"/"+u.Ref.Stack.String(),
		)
		if err != nil {
			return nil, err
		}

		out = append(out, activeUnit{
			reference:   ref,
			updateRef:   u.Ref,
			updateID:    u.ID,
			workspaceID: "",
			isUpdate:    true,
			jobID:       "",
		})
	}

	return out, nil
}

// lockedWorkspaces returns the locked workspaces of one namespace.
func (s *Service) lockedWorkspaces(ctx context.Context, ns namespace.Name) (activeWork, error) {
	list, err := s.workspaces.List(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("list workspaces in %q: %w", ns, err)
	}

	var out activeWork

	for i := range list {
		// No tool runs under a lock that a restore set, so it is no active work.
		// Only a person who examined the workspace ends it.
		if list[i].Lock.Holder == "" || list[i].Lock.SetByRestore() {
			continue
		}

		ref, err := unitObject("opentofu", list[i].Ref.Namespace, list[i].Ref.Name.String())
		if err != nil {
			return nil, err
		}

		out = append(out, activeUnit{
			reference:   ref,
			updateRef:   stack.Ref{Namespace: "", Project: "", Stack: ""},
			updateID:    "",
			workspaceID: list[i].ID,
			isUpdate:    false,
			jobID:       "",
		})
	}

	return out, nil
}

// cancelWork cancels every active update and releases every held lock,
// returning the unit references it canceled in a stable order. Work that
// ended on its own stays out of the result: only canceled work is named.
func (s *Service) cancelWork(ctx context.Context, w StateWriter, work activeWork) ([]string, error) {
	canceled := make([]string, 0, len(work))

	for _, u := range work {
		// A caller with a claim that it lost cancels nothing more.
		if err := w.Check(ctx, u.reference); err != nil {
			return nil, fmt.Errorf("check the claim before the cancel of %s: %w", u.reference, err)
		}

		name, ok, err := s.cancelOne(ctx, u, w.Actor())
		if err != nil {
			return nil, err
		}

		if ok {
			canceled = append(canceled, name)
		}
	}

	slices.Sort(canceled)

	return canceled, nil
}

// cancelOne cancels one active update or releases one held lock. It reports
// whether it canceled anything: work that ended on its own reports false.
func (s *Service) cancelOne(ctx context.Context, u activeUnit, actor string) (string, bool, error) {
	if u.isUpdate {
		if _, err := s.updates.Cancel(ctx, u.updateRef, u.updateID); err != nil {
			if errors.Is(err, stack.ErrUpdateNotFound) || errors.Is(err, stack.ErrWrongUpdateState) {
				return "", false, nil
			}

			return "", false, fmt.Errorf("cancel update %s of %s: %w", u.updateID, u.updateRef, err)
		}

		return u.reference, true, nil
	}

	// Maintenance holds no override: a client-encrypted state keeps its lock.
	none := namespace.Overrides{Forced: false, Unlocked: false}

	entry := audit.Entry{
		At:         time.Time{},
		Namespace:  "",
		Subject:    "",
		IDPSubject: "",
		TokenID:    "",
		Action:     string(identity.ActionUnitWriteForced),
		Object:     u.reference,
		Version:    "",
		ValuePath:  "",
		ValueCount: nil,
		Changes:    nil,
		SourceIP:   "",
		UserAgent:  "",
		// ChannelAPI: the request that enters maintenance mode is an API request,
		// and no channel names the installation as the actor.
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        cancelReason(actor),
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}

	if _, _, err := s.workspaces.ForceUnlock(ctx, u.workspaceID, maintenanceSubject, none, nil, entry); err != nil {
		// A client-encrypted state cannot be fenced, so its lock stays. The
		// enter goes on and does not report the unit as released.
		if errors.Is(err, workspace.ErrNotFound) || errors.Is(err, workspace.ErrNotLocked) ||
			errors.Is(err, workspace.ErrClientEncrypted) {
			return "", false, nil
		}

		return "", false, fmt.Errorf("release lock of %s: %w", u.reference, err)
	}

	return u.reference, true, nil
}

// unitObject maps a tool and its unit name to the tool-neutral unit reference
// that authorization uses.
func unitObject(tool string, ns namespace.Name, name string) (string, error) {
	obj, err := identity.UnitObject(tool, ns, name)
	if err != nil {
		return "", fmt.Errorf("unit reference of %s:%s/%s: %w", tool, ns, name, err)
	}

	return obj.String(), nil
}

// Watcher reads the installation state with a short cache limit, so every
// request does not read the database. It only gives the HTTP gate a cheap
// early refusal. It never decides a write: the store checks the stored state
// in each write transaction, so a cached or kept state cannot admit a write.
// The zero value is not usable: call NewWatcher.
type Watcher struct {
	store Store
	now   func() time.Time
	limit time.Duration
	mu    sync.Mutex
	at    time.Time
	state State
	read  bool
}

// NewWatcher returns a Watcher over store. A nil now means time.Now; a
// non-positive limit means DefaultCacheLimit.
func NewWatcher(store Store, now func() time.Time, limit time.Duration) *Watcher {
	if now == nil {
		now = time.Now
	}

	if limit <= 0 {
		limit = DefaultCacheLimit
	}

	//nolint:exhaustruct_v5 // NewWatcher sets only the inputs; the mutex and the cache start zero.
	return &Watcher{store: store, now: now, limit: limit}
}

// State returns the installation state, reading the database at most once
// per cache limit. A read failure keeps the last state it read. Before the
// first good read, a read failure answers maintenance: the watcher does not
// know the state, so it refuses the request instead of letting it write
// during maintenance mode.
func (w *Watcher) State(ctx context.Context) State {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.read && w.now().Sub(w.at) < w.limit {
		return w.state
	}

	state, err := w.store.GetState(ctx)
	if err != nil {
		if !w.read {
			return StateMaintenance
		}

		return w.state
	}

	w.state, w.at, w.read = state, w.now(), true

	return state
}

// cancelReason is the reason in the audit entry of a release of a lock: the
// start of maintenance mode, and the actor of the enter when there is one.
func cancelReason(actor string) string {
	if actor == "" {
		return maintenanceReason
	}

	return maintenanceReason + " by " + actor
}
