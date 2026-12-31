package job

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ErrFreezeActive reports a create of a change freeze on a namespace that
// already has an active freeze. The first freeze stays unchanged. The
// store checks it in the transaction of the create.
var ErrFreezeActive = errors.New(
	"a change freeze of the namespace is already active; list the freezes with GET /api/dustpan/v1/namespaces/{namespace}/freezes",
)

// ErrNoActiveFreeze reports an end of a freeze on a namespace with no active
// freeze.
var ErrNoActiveFreeze = errors.New(
	"no change freeze is active in the namespace; list the freezes with GET /api/dustpan/v1/namespaces/{namespace}/freezes",
)

// ErrFreezeDamaged reports a stored change freeze that this version cannot
// read, such as an active freeze with an empty ID. A store returns it and
// never reads such a row as "no freeze": the dispatch fails closed. List the
// freezes with GET /api/dustpan/v1/namespaces/{namespace}/freezes.
var ErrFreezeDamaged = errors.New(
	"a stored change freeze is damaged; list the freezes with GET /api/dustpan/v1/namespaces/{namespace}/freezes",
)

// CheckReason checks the reason of a freeze or of a break-glass start. It
// returns ErrInvalid for a reason of fewer than 1 or more than 500 characters,
// or for text that the audit log refuses.
func CheckReason(reason string) error {
	if n := []rune(reason); len(n) < 1 || len(n) > audit.MaxReasonLen {
		return fmt.Errorf("%w: the reason of a freeze has 1 to %d characters", ErrInvalid, audit.MaxReasonLen)
	}

	if err := audit.ValidateReason(reason); err != nil {
		return fmt.Errorf("%w: reason: %w", ErrInvalid, err)
	}

	return nil
}

// ErrNoFreezeStore reports a freeze gate that has no store to read. The gate
// fails closed: it never reads a missing store as "no freeze".
var ErrNoFreezeStore = errors.New("no freeze store: the freeze gate cannot read the freezes of the namespace")

// freezeGate holds the active freeze of one namespace at one time. Only
// NewFreezeGate makes one.
type freezeGate struct {
	active Freeze
	found  bool
}

// NewFreezeGate loads the active freeze of ns through freezes at the time at.
// It returns ErrNoFreezeStore for a nil freezes.
//
//nolint:revive // The unexported concrete freeze gate is returned for its methods.
func NewFreezeGate(ctx context.Context, freezes FreezeStore, ns namespace.Name, at time.Time) (*freezeGate, error) {
	if freezes == nil {
		return nil, ErrNoFreezeStore
	}

	active, found, err := findActiveFreeze(ctx, freezes, ns, at)
	if err != nil {
		return nil, err
	}

	return &freezeGate{active: active, found: found}, nil
}

// maxFreezePages is the most pages that findActiveFreeze reads. It bounds the
// read to maxFreezePages * MaxFreezePage freezes that end after the time of
// the check.
const maxFreezePages = 20

// ErrTooManyFreezes reports a namespace with more current and future freezes
// than the freeze gate reads. The gate fails closed: it never reads the
// freezes that it did not see as "no freeze". List the freezes with
// GET /api/dustpan/v1/namespaces/{namespace}/freezes.
var ErrTooManyFreezes = errors.New(
	"the namespace has too many current and future change freezes to check; list the freezes with GET /api/dustpan/v1/namespaces/{namespace}/freezes",
)

// findActiveFreeze returns the freeze of ns that is active at at, and false
// when no freeze is active. It reads the freezes that end after at, or never
// end, one page at a time, and stops at the first active freeze. It returns
// ErrTooManyFreezes when the pages are not enough.
func findActiveFreeze(ctx context.Context, freezes FreezeStore, ns namespace.Name, at time.Time) (Freeze, bool, error) {
	page := FreezePage{After: FreezeCursor{StartsAt: time.Time{}, ID: ""}, Limit: MaxFreezePage}

	for range maxFreezePages {
		got, err := freezes.ListFreezes(ctx, ns, at, page)
		if err != nil {
			return noFreeze(), false, fmt.Errorf("list freezes: %w", err)
		}

		for i := range got {
			if got[i].ActiveAt(at) {
				return got[i], true, nil
			}
		}

		if len(got) < page.Limit {
			return noFreeze(), false, nil
		}

		page.After = CursorAfter(&got[len(got)-1])
	}

	return noFreeze(), false, fmt.Errorf("%w: %s", ErrTooManyFreezes, ns)
}

func noFreeze() Freeze {
	return Freeze{
		ID: "", Namespace: "", Reason: "", StartsAt: time.Time{}, EndsAt: time.Time{}, CreatedBy: "", EndedBy: "",
	}
}

// Active returns the active freeze of the gate.
func (g *freezeGate) Active() (Freeze, bool) {
	return g.active, g.found
}

// Allow refuses a phase that changes the unit when the gate holds an active
// freeze and the job has no break-glass.
func (g *freezeGate) Allow(kind PhaseKind, bg *BreakGlass) error {
	if !g.found || bg != nil || !kind.Changes() {
		return nil
	}

	return &FrozenError{Freeze: g.active.ID}
}

// BusyError is the error of a dispatch while another job holds the unit. It wraps
// ErrUnitBusy and names that job, so that the waiting job can show it.
type BusyError struct {
	// Holder is the ID of the job that holds the unit.
	Holder ID
	// Unit is the unit of both jobs.
	Unit identity.Object
}

// Error implements error.
func (e *BusyError) Error() string {
	return fmt.Sprintf("%s: job %s holds unit %s", ErrUnitBusy, e.Holder, e.Unit)
}

// Unwrap returns ErrUnitBusy.
func (e *BusyError) Unwrap() error {
	return ErrUnitBusy
}

// FrozenError is the error of a refusal for a freeze. It wraps ErrFrozen and
// names the freeze, so that the service can write the freeze ID in the audit
// entry of the refusal.
type FrozenError struct {
	// Freeze is the ID of the freeze that refused the start.
	Freeze string
}

// Error implements error.
func (e *FrozenError) Error() string {
	return fmt.Sprintf("%s: %s", ErrFrozen, e.Freeze)
}

// Unwrap returns ErrFrozen.
func (e *FrozenError) Unwrap() error {
	return ErrFrozen
}
