package pulumi

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/internal/stackchange"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
)

// errBodyBudgetSmall reports that the stored state can never fit in the budget.
var errBodyBudgetSmall = fmt.Errorf("the stored state does not fit: %w", errBodyBudget)

// gatesOn reports whether the gates of state.write run. With the gates off, no
// gate reads a fact, so a write reads no state for them.
func (h *Handler) gatesOn() bool {
	return h.admit.Effective().Mode == stategate.ModeOn
}

// changeCheck is a write that holds the new state of a stack: its check, the
// bytes of the body budget that the request already holds, and the read of
// what the write changes.
type changeCheck struct {
	check stateCheck
	lease *bodygate.Lease
	read  func(reserve func(int64) error) (stackchange.Change, error)
}

// admittedChange is a write that the gates let pass: the ID of its decision
// record, and the change that the gates read. The change is nil when the gates
// are off.
type admittedChange struct {
	record gate.RecordID
	change *stackchange.Change
	// release frees the memory that the read of the change reserved. The caller
	// runs it after the write, because a restore reads its source again.
	release func()
}

// admitChange reads what the write of c changes in the state, and asks the
// state guard with it. It returns false when the answer is written.
//
// An input that the write itself refuses gets the answer of the write, and no
// gate runs: the write does not happen. Any other failure of the read refuses
// the write at the guard, with a record and an audit entry, and no gate sees an
// empty fact.
func (h *Handler) admitChange(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, c changeCheck,
) (admittedChange, bool) {
	none := admittedChange{record: "", change: nil, release: func() {}}

	if !h.gatesOn() {
		out, ok := h.admitStateWrite(w, r, p, obj, c.check)

		return admittedChange{record: out.Record, change: nil, release: func() {}}, ok
	}

	lease := c.lease
	release := func() {}
	if lease == nil {
		opened, err := h.gate.Open(w, r, p.Subject, 0)
		if err != nil {
			h.writeBusy(w, r, err)
			return none, false
		}
		lease, release = opened, opened.Release
	}
	kept := false
	defer func() {
		if !kept {
			release()
		}
	}()
	change, err := c.read(func(n int64) error {
		if n > lease.Capacity()-lease.Held() {
			return errBodyBudgetSmall
		}
		return lease.Charge(n)
	})

	if err != nil && h.answerUnread(w, r, p, obj, err) {
		return none, false
	}

	check := c.check
	check.state, check.stateErr = gateChange(change, err)

	out, ok := h.admitStateWrite(w, r, p, obj, check)
	if !ok {
		return none, false
	}

	admitted, err := admittedRead(out.Record, change, err)
	if err != nil {
		h.writeError(r.Context(), w, err)

		return none, false
	}

	kept, admitted.release = true, release

	return admitted, true
}

// admittedRead returns the admitted change, or an error when readErr says that
// the server did not read it.
//
// Defense in depth: the guard refuses a write whose state the server could not
// read. This check stays so that a guard that lets such a write pass never
// writes a state that the server did not read.
func admittedRead(record gate.RecordID, change stackchange.Change, readErr error) (admittedChange, error) {
	if readErr != nil {
		return admittedChange{record: "", change: nil, release: func() {}},
			fmt.Errorf("%w: the state of the write was not read", gate.ErrUnavailable)
	}

	return admittedChange{record: record, change: &change, release: func() {}}, nil
}

// gateChange returns the change and the error that the guard gets for the
// result of a read. A state above a bound is a limit and not a fault, so its
// refusal has the code of a limit.
func gateChange(change stackchange.Change, err error) (*gate.StateChange, error) {
	if errors.Is(err, stack.ErrStateBound) || errors.Is(err, stackchange.ErrTooManyResources) {
		return nil, fmt.Errorf("%w: read the state change of the write: %w", gate.ErrLimit, err)
	}

	if err != nil {
		return nil, fmt.Errorf("read the state change of the write: %w", err)
	}

	return &gate.StateChange{
		Current: string(change.Current), Resources: change.Resources, Removed: change.Removed, Unavailable: "",
	}, nil
}

// answerUnread answers a read that failed for a cause that is not a gate
// decision: the body budget, an input that the write refuses too, and a stack
// or a version that has no state. It returns false for any other cause.
func (h *Handler) answerUnread(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, err error,
) bool {
	switch {
	case errors.Is(err, errBodyBudgetSmall):
		h.guard.Record(r.Context(), r, p, refusal.Denial{
			Action: identity.ActionUnitWrite, Object: obj,
			Reason: "the memory budget is too small to read the state", ReasonWithin: nil, Window: 0,
		})
		h.writeError(r.Context(), w, fmt.Errorf("%w: %w", stack.ErrTooLarge, err))
	case errors.Is(err, bodygate.ErrFull), errors.Is(err, bodygate.ErrOwnerFull):
		h.writeBusy(w, r, err)
	case errors.Is(err, stack.ErrInvalidUpdate), errors.Is(err, stack.ErrTooLarge),
		errors.Is(err, stack.ErrNoState), errors.Is(err, stack.ErrNotFound):
		h.writeStateError(w, r, p, obj, err)
	default:
		return false
	}

	return true
}

// importAdmitted imports in. A change that is not nil is the one that the
// gates read, and the import then saves the state only over that state.
func (h *Handler) importAdmitted(
	ctx context.Context, ref stack.Ref, subject string, in stack.CheckpointInput, change *stackchange.Change,
) (stack.Update, error) {
	if change == nil {
		return h.updates.Import(ctx, ref, subject, in)
	}

	return h.updates.ImportExpecting(ctx, ref, subject, in, change.Current)
}

// restoreCall is one restore of a version of the state by subject.
type restoreCall struct {
	ref     stack.Ref
	version int64
	subject string
}

// restoreAdmitted does the restore of c, with the rule of importAdmitted.
func (h *Handler) restoreAdmitted(
	ctx context.Context, c restoreCall, entry audit.Entry, change *stackchange.Change,
) (stack.Update, error) {
	if change == nil {
		return h.updates.Restore(ctx, c.ref, c.version, c.subject, entry)
	}

	return h.updates.RestoreExpecting(ctx, change.Source, c.subject, change.Current, entry)
}
