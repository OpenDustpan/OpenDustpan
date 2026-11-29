package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

// maxSweepIDLength bounds the sweep ID, as the sweep store does.
const maxSweepIDLength = 100

// sweepStateStore is the runner.SweepStateStore over the sweep store. It reads
// the sweep with ScanStore.Scan and applies each event with
// ScanStore.AdvanceScan under the fence, so the sweep moves through the state
// table of unmanaged.NextScan.
//
// AdvanceScan appends the audit entry of each move in the transaction of the
// move: dispatch, claim, release and the move to an end status.
type sweepStateStore struct {
	scans   unmanaged.ScanStore
	now     func() time.Time
	denials *sweepDenials
}

var _ runner.SweepStateStore = (*sweepStateStore)(nil)

// newSweepStateStore returns the state store of the sweeps over scans. It
// stamps the audit entry of each move with the time from now, and writes the
// denial entry of each refusal through denials.
func newSweepStateStore(scans unmanaged.ScanStore, now func() time.Time, denials *sweepDenials) *sweepStateStore {
	return &sweepStateStore{scans: scans, now: now, denials: denials}
}

const (
	denialSweepID    = "the sweep ID is not valid"
	denialSweepState = "the sweep takes no such event"
	denialSweepMove  = "the move of the sweep failed"
)

// MarkClaimed applies dispatch, when the sweep is queued, and then claim. It
// returns runner.ErrSweepState when the sweep takes no claim event. Each
// refusal writes a denial entry.
func (s *sweepStateStore) MarkClaimed(
	ctx context.Context, sweep string, c durable.Claim, fence namespace.Fence,
) error {
	if err := checkSweepID(sweep); err != nil {
		s.denials.record(ctx, fence, sweep, c, denialSweepID)

		return err
	}
	// Defense in depth: the handler validates the sweep ID too; this check stays
	// so that a new caller cannot skip it.

	current, err := s.scans.Scan(ctx, fence.Namespace, sweep)
	if err != nil {
		err = sweepStateError(err)
		s.denials.record(ctx, fence, sweep, c, stateDenialReason(err))

		return err
	}

	// A queued sweep is dispatched first, then claimed. A dispatched or running
	// sweep takes the claim only; a takeover from running is allowed.
	if current.Status == unmanaged.ScanQueued {
		if err := s.advance(ctx, sweep, unmanaged.ScanEventDispatch, fence, c); err != nil {
			return err
		}
	}

	return s.advance(ctx, sweep, unmanaged.ScanEventClaim, fence, c)
}

// MarkReleased applies release. It returns runner.ErrSweepState when the sweep
// is not running. Each refusal writes a denial entry.
func (s *sweepStateStore) MarkReleased(
	ctx context.Context, sweep string, c durable.Claim, fence namespace.Fence,
) error {
	if err := checkSweepID(sweep); err != nil {
		s.denials.record(ctx, fence, sweep, c, denialSweepID)

		return err
	}
	// Defense in depth: the handler validates the sweep ID too; this check stays
	// so that a new caller cannot skip it.

	return s.advance(ctx, sweep, unmanaged.ScanEventRelease, fence, c)
}

// stateDenialReason names the class of a refusal of a state move. The
// sentences are fixed, so a hostile ID cannot put its bytes into the log.
func stateDenialReason(err error) string {
	if errors.Is(err, runner.ErrSweepState) {
		return denialSweepState
	}

	return denialSweepMove
}

// advance applies the event to the sweep under the fence, with an audit entry
// that names the runner, the operation and the event.
func (s *sweepStateStore) advance(
	ctx context.Context, sweep string, ev unmanaged.ScanEvent, fence namespace.Fence, c durable.Claim,
) error {
	entry := sweepStateEntry(fence.Namespace, sweep, c)
	entry.Reason = string(ev)
	entry.At = s.now()

	_, err := s.scans.AdvanceScan(ctx, unmanaged.ScanAdvance{
		Namespace: fence.Namespace, ID: sweep, Event: ev,
		Update: unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
	}, fence, entry)
	if err != nil {
		err = sweepStateError(err)
		s.denials.record(ctx, fence, sweep, c, stateDenialReason(err))

		return err
	}

	return nil
}

// sweepDenials writes the denial entry of a refusal of the sweep stores. The
// entry goes through the audit store in a write of its own, so it survives the
// rollback of the transaction that the refusal ended, and it needs no live
// claim. A write that fails is only logged: the refusal itself stays the
// answer of the caller.
//
// A denial belongs to the namespace of the sweep, written under the current
// fence of that namespace. When the fence of the refusal names another
// namespace, the home reader finds the namespace of the sweep from its
// operation. A denial that the fence of the sweep refuses as stale goes to the
// installation scope.
type sweepDenials struct {
	entries audit.Store
	server  audit.ServerStore
	home    *sweepHome
	now     func() time.Time
	log     *slog.Logger
}

// sweepHome finds the namespace of a sweep and its current fence from the
// durable operation of the claim.
type sweepHome struct {
	operations interface {
		Get(ctx context.Context, id durable.ID) (durable.Operation, error)
	}
	scopes runner.SweepScopeReader
}

// of returns the current fence of the namespace of the sweep that c claims,
// and false when the operation or its pool is not found.
func (h *sweepHome) of(ctx context.Context, c durable.Claim) (namespace.Fence, bool) {
	op, err := h.operations.Get(ctx, c.Operation)
	if err != nil {
		return namespace.Fence{Namespace: "", FailoverVersion: 0}, false
	}

	_, fence, err := h.scopes.Scope(ctx, op.Kind)
	if err != nil {
		return namespace.Fence{Namespace: "", FailoverVersion: 0}, false
	}

	return fence, true
}

// newSweepDenials returns the denial writer over the audit store.
func newSweepDenials(entries audit.Store, now func() time.Time, log *slog.Logger) *sweepDenials {
	return &sweepDenials{entries: entries, server: nil, home: nil, now: now, log: log}
}

// withServer sets the store of the installation scope, for a denial that the
// fence of its namespace refuses.
func (d *sweepDenials) withServer(server audit.ServerStore) *sweepDenials {
	d.server = server

	return d
}

// withHome sets the reader of the home namespace of a sweep.
func (d *sweepDenials) withHome(h *sweepHome) *sweepDenials {
	d.home = h

	return d
}

// record appends the denial entry of a refusal in the namespace of the sweep.
// The entry names the claim owner as the subject, or "unknown-runner" for a
// claim with no owner, and the class of the refusal. A sweep ID that is not
// valid never enters the entry.
func (d *sweepDenials) record(
	ctx context.Context, fence namespace.Fence, sweep string, c durable.Claim, reason string,
) {
	e := d.entry(fence, sweep, c, reason)

	// The refusal can come from a canceled request. The entry still goes in.
	ctx = context.WithoutCancel(ctx)

	// A fence of another namespace never takes the entry: the denial goes to the
	// namespace of the sweep, under its own current fence. When the namespace of
	// the sweep is not known, the fence of the caller can be foreign, so the
	// entry goes to the installation scope.
	var err error

	own, ok := namespace.Fence{Namespace: "", FailoverVersion: 0}, false
	if d.home != nil {
		own, ok = d.home.of(ctx, c)
	}

	switch {
	case !ok:
		why := fmt.Sprintf("the namespace of the sweep is not known; the fence names namespace %s, "+
			"which does not take the entry", fence.Namespace)
		err = d.serverAppend(ctx, e, why)
	case own.Namespace != fence.Namespace:
		e.Namespace = own.Namespace
		err = d.entriesAppend(ctx, own, e)
	default:
		err = d.entriesAppend(ctx, fence, e)
	}

	if err != nil {
		d.log.WarnContext(ctx, "denial entry of a sweep refusal",
			slog.String("reason", reason), slog.Any("error", err))
	}
}

// entry builds the denial entry of a refusal in the namespace of the fence.
func (d *sweepDenials) entry(
	fence namespace.Fence, sweep string, c durable.Claim, reason string,
) audit.Entry {
	object := sweep
	if !ident.Valid(sweep, maxSweepIDLength) {
		object = "invalid"
	}

	e := sweepClaimEntry("runner.sweep.denied", fence.Namespace, object, c)
	e.Outcome = audit.OutcomeFailure
	e.Reason = reason
	e.At = d.now()

	if e.Subject == "" {
		e.Subject = "unknown-runner"
	}

	return e
}

// recordStale writes the denial entry of a refusal to the installation scope,
// for a fence that the namespace refused as stale. The entry names the
// namespace, the stale version and the refusal.
func (d *sweepDenials) recordStale(
	ctx context.Context, fence namespace.Fence, sweep string, c durable.Claim, reason string,
) {
	ctx = context.WithoutCancel(ctx)

	why := fmt.Sprintf("the fence of namespace %s is stale at version %d; the namespace refused: %s",
		fence.Namespace, fence.FailoverVersion, namespace.ErrFenced)

	if err := d.serverAppend(ctx, d.entry(fence, sweep, c, reason), why); err != nil {
		d.log.WarnContext(ctx, "denial entry of a sweep refusal",
			slog.String("reason", reason), slog.Any("error", err))
	}
}

// entriesAppend appends e under fence. A stale fence (namespace.ErrFenced)
// cannot take the entry, so it goes to the installation scope with the
// namespace, the stale version and the refusal. It returns the error of the
// last write that failed.
func (d *sweepDenials) entriesAppend(ctx context.Context, fence namespace.Fence, e audit.Entry) error {
	_, err := d.entries.Append(ctx, fence, e)
	if err == nil || !errors.Is(err, namespace.ErrFenced) || d.server == nil {
		return err
	}

	why := fmt.Sprintf("the fence of namespace %s is stale at version %d; the namespace refused: %s",
		fence.Namespace, fence.FailoverVersion, namespace.ErrFenced)

	return d.serverAppend(ctx, e, why)
}

// errNoServerStore reports a denial entry for the installation scope with no
// store of the installation scope.
var errNoServerStore = errors.New("no store of the installation scope")

// serverAppend appends e to the installation scope, with why after the reason
// of the refusal. With no installation store, it writes nothing and returns an
// error, so that the entry never goes to a namespace that is not verified.
func (d *sweepDenials) serverAppend(ctx context.Context, e audit.Entry, why string) error {
	if d.server == nil {
		return fmt.Errorf("installation scope entry: %w: %s", errNoServerStore, why)
	}

	server := e
	server.Namespace = audit.ServerScope
	server.Reason = e.Reason + "; " + why

	if _, err := d.server.AppendServer(ctx, server); err != nil {
		return fmt.Errorf("installation scope entry: %w", err)
	}

	return nil
}

// checkSweepID refuses an empty sweep ID and an ID with a hidden character.
func checkSweepID(sweep string) error {
	// Defense in depth: the handler, the claimer and the sweep store refuse an
	// empty ID too; this check stays so that a new caller of the state store
	// cannot skip it and move a sweep that has no ID.
	if sweep == "" {
		return fmt.Errorf("%w: the sweep names no ID", runner.ErrSweepState)
	}

	if !ident.Valid(sweep, maxSweepIDLength) {
		return fmt.Errorf("%w: the sweep ID %q is not valid", runner.ErrSweepState, sweep)
	}

	return nil
}

// sweepStateError maps a sweep store error to runner.ErrSweepState for a
// transition or a missing sweep, and keeps any other error.
func sweepStateError(err error) error {
	if errors.Is(err, unmanaged.ErrTransition) || errors.Is(err, unmanaged.ErrNotFound) {
		return fmt.Errorf("%w: %w", runner.ErrSweepState, err)
	}

	return err
}

// sweepStateEntry is the audit entry of a state move: it names the runner (the
// claim owner), the operation and the token, so a reader can see who moved the
// sweep. The sweep store appends it in the transaction of the move.
func sweepStateEntry(ns namespace.Name, sweep string, c durable.Claim) audit.Entry {
	return sweepClaimEntry("runner.sweep.state", ns, sweep, c)
}

// sweepClaimEntry is the audit entry of a sweep action of a claim owner. The
// store sets the time. TokenID holds the token of the claim, in decimal.
func sweepClaimEntry(action string, ns namespace.Name, sweep string, c durable.Claim) audit.Entry {
	return audit.Entry{
		At: time.Time{}, Namespace: ns, Subject: c.Owner, IDPSubject: "", TokenID: strconv.FormatInt(c.Token, 10),
		Action: action, Object: "sweep:" + sweep, Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "",
		Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         string(c.Operation),
		Origin:        nil,
	}
}
