package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// SweepOperationStore is the part of durable.Store that a sweep claim uses.
// durable.Store implements it.
type SweepOperationStore interface {
	// Claim takes one operation that req allows, or returns durable.ErrNoWork.
	Claim(ctx context.Context, req durable.ClaimRequest) (durable.Operation, error)
	// Extend moves the expiry of c to now plus lease, or returns
	// durable.ErrClaimLost.
	Extend(ctx context.Context, c durable.Claim, lease time.Duration) (durable.Claim, error)
	// Release returns the operation of c to pending, or returns
	// durable.ErrClaimLost.
	Release(ctx context.Context, c durable.Claim) error
	// Get returns the operation id, whose Key is the sweep ID. The claimer
	// uses it to name the sweep in a release, because a claim carries the
	// operation ID and not its key.
	Get(ctx context.Context, id durable.ID) (durable.Operation, error)
}

// SweepScopeReader returns the pool of a sweep kind and the fences of its
// namespace. The adapter reads the stored purpose of the pool, never a purpose
// that the request carries.
type SweepScopeReader interface {
	// Scope returns the pool that kind names and the current fence of its
	// namespace. It returns ErrInvalid for a kind that names no pool.
	Scope(ctx context.Context, kind durable.Kind) (Pool, namespace.Fence, error)
	// Fence returns the current fence of the namespace called name.
	Fence(ctx context.Context, name namespace.Name) (namespace.Fence, error)
}

// SweepReportStore checks and stores the report of a sweep under the fence of
// its namespace, and ends the claim and the operation in one transaction. The
// adapter applies the bounds of the report, the rules of its format and the
// rules of its scopes. The adapter reads r to its end before it commits the
// report. A reader that fails ends the upload, and
// the adapter drops the staged report.
type SweepReportStore interface {
	StoreSweepReport(ctx context.Context, c durable.Claim, fence namespace.Fence, r io.Reader) error
}

// SweepStateStore moves the sweep of a claim through its state table. The
// claimer calls MarkClaimed right after the durable claim, with the sweep ID
// from the key of the claimed operation, and MarkReleased after the durable
// release. The adapter reads the sweep with unmanaged.ScanStore.Scan and
// applies each event with unmanaged.ScanStore.AdvanceScan under the fence.
type SweepStateStore interface {
	// MarkClaimed applies dispatch, when the sweep is queued, and then claim.
	// It returns ErrSweepState when the sweep takes no claim event.
	MarkClaimed(ctx context.Context, sweep string, c durable.Claim, fence namespace.Fence) error
	// MarkReleased applies release. It returns ErrSweepState when the sweep is
	// not running.
	MarkReleased(ctx context.Context, sweep string, c durable.Claim, fence namespace.Fence) error
}

// ErrSweepState reports a sweep whose status takes no such event: canceled,
// expired, ended, matching, or a state check, or a sweep that is not found. The
// claimer treats it as no work.
var ErrSweepState = errors.New("sweep takes no such event")

// ErrReportTooLarge reports a sweep report above its bound: more than 1 GiB or
// 5,000,000 records, or a line above 64 KiB. It wraps ErrInvalid, so the
// contract of SweepClaimer.Report stays true: Report returns ErrInvalid for a
// report above its limit. The runner protocol answers it with 413.
var ErrReportTooLarge = fmt.Errorf("%w: the sweep report is above its bound", ErrInvalid)

// ErrSweepClaimRefused reports a sweep claim that the claimer took and then
// refused because the pool or the fence changed during the claim. The claimer
// released the claim, so the operation stays queued. The poll handler writes a
// record of the release.
var ErrSweepClaimRefused = errors.New("the sweep claim was taken, then refused and released")

// sweepClaimer is the SweepClaimer over the operation, scope, report and state
// ports. The protocol adds no rule to it: the poll calls Claim, the release
// path calls Release, and the report path calls Report.
type sweepClaimer struct {
	operations SweepOperationStore
	scopes     SweepScopeReader
	reports    SweepReportStore
	states     SweepStateStore
}

var _ SweepClaimer = (*sweepClaimer)(nil)

// NewSweepClaimer returns the claimer of the sweeps. It rejects a nil port, so
// a server that cannot store a report or move the sweep state never claims a
// sweep.
func NewSweepClaimer(
	operations SweepOperationStore, scopes SweepScopeReader, reports SweepReportStore, states SweepStateStore,
) (*sweepClaimer, error) {
	switch {
	case operations == nil:
		return nil, fmt.Errorf("%w: the sweep claimer has no operation store", ErrInvalid)
	case scopes == nil:
		return nil, fmt.Errorf("%w: the sweep claimer has no scope reader", ErrInvalid)
	case reports == nil:
		return nil, fmt.Errorf("%w: the sweep claimer has no report store", ErrInvalid)
	case states == nil:
		return nil, fmt.Errorf("%w: the sweep claimer has no state store", ErrInvalid)
	default:
		return &sweepClaimer{operations: operations, scopes: scopes, reports: reports, states: states}, nil
	}
}

// Claim implements SweepClaimer. It reads the stored purpose of the pool
// before it claims, so a kind of a pool that does not run sweeps gets no work
// and the operation stays queued.
func (c *sweepClaimer) Claim(ctx context.Context, req durable.ClaimRequest) (SweepClaim, error) {
	var none SweepClaim

	if req.Owner == "" {
		return none, fmt.Errorf("%w: the claim names no owner", ErrInvalid)
	}

	if req.Lease <= 0 {
		return none, fmt.Errorf("%w: the lease is not positive", ErrInvalid)
	}

	fence, err := c.scopeOf(ctx, req.Kinds)
	if err != nil {
		return none, err
	}

	op, err := c.operations.Claim(ctx, req)
	if err != nil {
		return none, fmt.Errorf("claim the sweep: %w", err)
	}

	// The operation port takes no pool, so it cannot check the purpose in its
	// own transaction. The claimer reads the pool again after the claim: when
	// the pool no longer runs sweeps or its fence moved, the claim is released
	// and the operation stays queued.
	recheck, err := c.scopeOf(ctx, req.Kinds)
	if err == nil && recheck != fence {
		err = fmt.Errorf("%w: the fence of %s moved during the claim", namespace.ErrFenced, fence.Namespace)
	}

	if err != nil {
		if relErr := c.operations.Release(context.WithoutCancel(ctx), op.Claim); relErr != nil &&
			!errors.Is(relErr, durable.ErrClaimLost) {
			err = errors.Join(err, fmt.Errorf("release the sweep claim: %w", relErr))
		}

		return none, fmt.Errorf("%w: %w", ErrSweepClaimRefused, err)
	}

	// The sweep ID is the key of the claimed operation. Move the sweep to
	// running right after the durable claim. When the state move fails, release
	// the durable claim with a context that is not canceled and give no work.
	if stateErr := c.states.MarkClaimed(ctx, op.Key, op.Claim, fence); stateErr != nil {
		c.releaseAfterStateFailure(ctx, op.Claim)

		return none, fmt.Errorf("%w: %w", durable.ErrNoWork, stateErr)
	}

	return SweepClaim{
		Claim: op.Claim,
		Fence: fence,
		Work: Work{
			Operation: string(op.ID), Token: op.Claim.Token, ExpiresAt: op.Claim.ExpiresAt, Lease: req.Lease,
			Job: "", Phase: 0, Sweep: op.Key, Image: "", ServiceAccount: "", Deadline: 0, Grace: 0,
		},
	}, nil
}

// sweepPoolID returns the pool ID of a sweep kind, or ErrInvalid for a kind of
// another form.
func sweepPoolID(kind durable.Kind) (string, error) {
	id, ok := strings.CutPrefix(string(kind), SweepKindPrefix)
	if !ok || id == "" {
		return "", fmt.Errorf("%w: kind %q is not a sweep kind", ErrInvalid, kind)
	}

	return id, nil
}

// Renew implements SweepClaimer. It checks the fence before it renews, so a
// write under a stale fence changes nothing.
func (c *sweepClaimer) Renew(
	ctx context.Context, claim durable.Claim, fence namespace.Fence, d time.Duration,
) (durable.Claim, error) {
	if err := c.checkFence(ctx, fence); err != nil {
		return durable.Claim{}, err
	}

	renewed, err := c.operations.Extend(ctx, claim, d)
	if errors.Is(err, durable.ErrClaimLost) {
		return durable.Claim{}, ErrClaimLost
	}

	if err != nil {
		return durable.Claim{}, fmt.Errorf("renew the sweep claim: %w", err)
	}

	return renewed, nil
}

// Release implements SweepClaimer. It checks the fence before it releases, so
// a write under a stale fence changes nothing.
func (c *sweepClaimer) Release(ctx context.Context, claim durable.Claim, fence namespace.Fence) error {
	if err := c.checkFence(ctx, fence); err != nil {
		return err
	}

	err := c.operations.Release(ctx, claim)
	if errors.Is(err, durable.ErrClaimLost) {
		return ErrClaimLost
	}

	if err != nil {
		return fmt.Errorf("release the sweep claim: %w", err)
	}

	// The durable release succeeded, so the claim token was live. Move the
	// sweep to dispatched. A sweep that is canceled, ended or not found takes
	// no release event, which is no error for the release. A claim carries the
	// operation ID, so the claimer reads the operation to get its key, which
	// is the sweep ID.
	op, getErr := c.operations.Get(ctx, claim.Operation)
	if getErr != nil {
		return fmt.Errorf("read the sweep of the claim: %w", getErr)
	}

	if stateErr := c.states.MarkReleased(ctx, op.Key, claim, fence); stateErr != nil &&
		!errors.Is(stateErr, ErrSweepState) {
		return fmt.Errorf("release the sweep state: %w", stateErr)
	}

	return nil
}

// Report implements SweepClaimer. It checks the fence before the report store
// reads a byte, so a stale fence stores nothing.
func (c *sweepClaimer) Report(
	ctx context.Context, claim durable.Claim, fence namespace.Fence, r io.Reader,
) error {
	if err := c.checkFence(ctx, fence); err != nil {
		return err
	}

	err := c.reports.StoreSweepReport(ctx, claim, fence, r)
	if errors.Is(err, durable.ErrClaimLost) {
		return ErrClaimLost
	}

	if err != nil {
		return fmt.Errorf("store the sweep report: %w", err)
	}

	return nil
}

// releaseAfterStateFailure releases the durable claim after a failed state
// move. It uses a context that is not canceled, so the release runs even when
// the poll request ended. A release that fails is not joined into the answer:
// the claim lapses and the next claim takes it, and the durable operation keeps
// its own claim history.
func (c *sweepClaimer) releaseAfterStateFailure(ctx context.Context, claim durable.Claim) {
	if err := c.operations.Release(context.WithoutCancel(ctx), claim); err != nil &&
		!errors.Is(err, durable.ErrClaimLost) {
		return
	}
}

// scopeOf returns the fence of the pool of kinds, or ErrInvalid for a kind of
// another purpose or of another pool.
func (c *sweepClaimer) scopeOf(ctx context.Context, kinds []durable.Kind) (namespace.Fence, error) {
	if len(kinds) == 0 {
		return namespace.Fence{}, fmt.Errorf("%w: the claim names no kind", ErrInvalid)
	}

	pool, fence, err := c.scopes.Scope(ctx, kinds[0])
	if err != nil {
		return namespace.Fence{}, fmt.Errorf("scope of the sweep pool: %w", err)
	}

	want, err := sweepPoolID(kinds[0])
	if err != nil {
		return namespace.Fence{}, err
	}

	if pool.ID != want {
		return namespace.Fence{}, fmt.Errorf("%w: kind %q names pool %q", ErrInvalid, kinds[0], want)
	}

	if pool.Purpose != PurposeSweeps {
		return namespace.Fence{}, fmt.Errorf("%w: pool %s runs %s, not sweeps", ErrInvalid, pool.ID, pool.Purpose)
	}

	for _, kind := range kinds[1:] {
		id, idErr := sweepPoolID(kind)
		if idErr != nil {
			return namespace.Fence{}, idErr
		}

		if id != pool.ID {
			return namespace.Fence{}, fmt.Errorf("%w: the kinds name pools %q and %q", ErrInvalid, pool.ID, id)
		}
	}

	return fence, nil
}

// checkFence returns namespace.ErrFenced when fence is not the current fence of
// its namespace.
func (c *sweepClaimer) checkFence(ctx context.Context, fence namespace.Fence) error {
	current, err := c.scopes.Fence(ctx, fence.Namespace)
	if err != nil {
		return fmt.Errorf("fence of the namespace of the sweep: %w", err)
	}

	if current != fence {
		return fmt.Errorf("%w: the fence of %s is stale", namespace.ErrFenced, fence.Namespace)
	}

	return nil
}
