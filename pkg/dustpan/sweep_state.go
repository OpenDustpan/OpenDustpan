package dustpan

import (
	"context"
	"errors"
	"fmt"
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
// Each move goes through ScanStore.AdvanceScanRecorded, which appends the
// audit entry of the move in the transaction of the move.
type sweepStateStore struct {
	scans unmanaged.ScanStore
	now   func() time.Time
}

var _ runner.SweepStateStore = (*sweepStateStore)(nil)

// newSweepStateStore returns the state store of the sweeps over scans. It
// records each move with the time from now.
func newSweepStateStore(scans unmanaged.ScanStore, now func() time.Time) *sweepStateStore {
	return &sweepStateStore{scans: scans, now: now}
}

// MarkClaimed applies dispatch, when the sweep is queued, and then claim. It
// returns runner.ErrSweepState when the sweep takes no claim event.
func (s *sweepStateStore) MarkClaimed(
	ctx context.Context, sweep string, c durable.Claim, fence namespace.Fence,
) error {
	if err := checkSweepID(sweep); err != nil {
		return err
	}

	current, err := s.scans.Scan(ctx, fence.Namespace, sweep)
	if err != nil {
		return sweepStateError(err)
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
// is not running.
func (s *sweepStateStore) MarkReleased(
	ctx context.Context, sweep string, c durable.Claim, fence namespace.Fence,
) error {
	if err := checkSweepID(sweep); err != nil {
		return err
	}

	return s.advance(ctx, sweep, unmanaged.ScanEventRelease, fence, c)
}

// advance applies the event to the sweep under the fence, with an audit entry
// that names the runner, the operation and the event. The move and its entry
// share one transaction: when the append fails, the sweep does not move.
func (s *sweepStateStore) advance(
	ctx context.Context, sweep string, ev unmanaged.ScanEvent, fence namespace.Fence, c durable.Claim,
) error {
	entry := sweepStateEntry(fence.Namespace, sweep, c)
	entry.Reason = string(ev)
	entry.At = s.now()

	_, err := s.scans.AdvanceScanRecorded(ctx, unmanaged.ScanAdvance{
		Namespace: fence.Namespace, ID: sweep, Event: ev,
		Update: unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
	}, fence, entry)
	if err != nil {
		return sweepStateError(err)
	}

	return nil
}

// checkSweepID refuses an empty sweep ID and an ID with a hidden character.
func checkSweepID(sweep string) error {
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
// sweep. The sweep store appends it with each move.
func sweepStateEntry(ns namespace.Name, sweep string, c durable.Claim) audit.Entry {
	return sweepClaimEntry("runner.sweep.state", ns, sweep, c)
}

// sweepClaimEntry is the audit entry of a sweep action of a claim owner. The
// store sets the time.
func sweepClaimEntry(action string, ns namespace.Name, sweep string, c durable.Claim) audit.Entry {
	return audit.Entry{
		At: time.Time{}, Namespace: ns, Subject: c.Owner, IDPSubject: "", TokenID: "",
		Action: action, Object: "sweep:" + sweep, Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1", UserAgent: "runner",
		Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         string(c.Operation),
		Origin:        nil,
	}
}
