package workspace

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/internal/ctxread"
)

// MaxStateBytes returns the largest size of one state version that the
// service accepts. A read of the state of a write for the gates has the same
// bound.
func (s *Service) MaxStateBytes() int64 {
	return s.maxState
}

// ReadWriteChange reads the change that a write of the plain state next makes
// in the workspace id: the current state version that the write replaces, the
// count of resource instances in next, and the instance addresses that the
// current state holds and next does not hold. It reads the current state
// through Open, the same path the download uses.
//
// A workspace with no current state gives the empty Current and no removed
// address. The caller writes only if the current version is still Current,
// with WriteStateExpecting.
//
// It fails closed, as ReadRollbackChange does: next above MaxStateBytes fails
// with ErrTooLarge before any read, a state that nests deeper than
// MaxStateDepth fails with ErrStateBound, a state with more than
// MaxRollbackInstances instances fails with ErrTooManyResources, and a state
// that the server cannot read fails with ErrInvalidState. The read of the
// current state charges the body budget of ctx first, and fails with ErrBusy
// or ErrBudgetTooSmall when the budget cannot hold it. A state in the
// encryption envelope of the client, the current state or next, gives
// Encrypted true and no resource data.
func (s *Service) ReadWriteChange(ctx context.Context, id ID, next []byte) (RollbackChange, error) {
	// Defense in depth: the HTTP adapter reads at most this many bytes of the
	// body. This check stays so that a new caller cannot make the server
	// decode a state that the write itself would refuse.
	if int64(len(next)) > s.maxState {
		return RollbackChange{}, fmt.Errorf("%w: the state is above %d bytes", ErrTooLarge, s.maxState)
	}

	current, err := s.states.CurrentStateVersion(ctx, id)
	if errors.Is(err, ErrNoState) {
		return writeChangeOf(ctx, next, nil, "")
	}

	if err != nil {
		return RollbackChange{}, fmt.Errorf("current state of %s: %w", id, err)
	}

	// Defense in depth: the store reads the current version of id. This check
	// stays so that a store bug cannot make the gates read another workspace.
	if current.Workspace != id {
		return RollbackChange{}, fmt.Errorf("%w: current state of %s", ErrStateVersionNotFound, id)
	}

	// The current state is held in memory with the written one, so its bytes
	// count against the body budget in ctx before the read. A size that the
	// metadata does not give counts as the bound of one version.
	held := current.Size
	if held <= 0 || held > s.maxState {
		held = s.maxState
	}

	if chargeErr := charge(ctx, held); chargeErr != nil {
		return RollbackChange{}, fmt.Errorf("read the current state of %s: %w", id, chargeErr)
	}

	cur, _, err := s.openStateBytes(ctx, current.ID)
	if err != nil {
		return RollbackChange{}, err
	}

	return writeChangeOf(ctx, next, cur, current.ID)
}

// writeChangeOf computes the change of a write of next over the current state
// cur, the version curID. A nil cur is a workspace with no state. It reads no
// store.
func writeChangeOf(ctx context.Context, next, cur []byte, curID StateVersionID) (RollbackChange, error) {
	encrypted, err := eitherEncrypted(next, cur, curID)
	if err != nil {
		return RollbackChange{}, err
	}

	if encrypted {
		return RollbackChange{Current: curID, Resources: 0, Removed: nil, Encrypted: true}, nil
	}

	// The written state comes from the client, so its decode has a depth
	// bound. The current state is read as the read of a rollback reads it.
	nextDoc, err := decodeBoundedState(ctx, next)
	if errors.Is(err, ErrStateBound) || ctxread.Ended(err) {
		// A read that stops because ctx ended is not an invalid state.
		return RollbackChange{}, fmt.Errorf("read the written state: %w", err)
	}

	if err != nil {
		return RollbackChange{}, fmt.Errorf("%w: the written state: %w", ErrInvalidState, err)
	}

	nextSet, err := stateInstancesOf(nextDoc, "of the write")
	if err != nil {
		return RollbackChange{}, err
	}

	curSet := map[string]struct{}{}

	if cur != nil {
		if curSet, err = stateInstances(ctx, cur, curID); err != nil {
			return RollbackChange{}, err
		}
	}

	return RollbackChange{
		Current: curID, Resources: int64(len(nextSet)), Removed: removedFrom(curSet, nextSet), Encrypted: false,
	}, nil
}

// eitherEncrypted reports whether the client encrypted next or cur. A nil cur
// is no state. It returns ErrInvalidState for a document that is not a state.
func eitherEncrypted(next, cur []byte, curID StateVersionID) (bool, error) {
	nextEnc, err := IsClientEncrypted(next)
	if err != nil {
		return false, fmt.Errorf("read the written state: %w", err)
	}

	if cur == nil {
		return nextEnc, nil
	}

	curEnc, err := IsClientEncrypted(cur)
	if err != nil {
		return false, fmt.Errorf("read the current state %s: %w", curID, err)
	}

	return nextEnc || curEnc, nil
}

// removedFrom returns the addresses of cur that next does not hold, sorted.
func removedFrom(cur, next map[string]struct{}) []string {
	removed := []string{}

	for a := range cur {
		if _, kept := next[a]; !kept {
			removed = append(removed, a)
		}
	}

	slices.Sort(removed)

	return removed
}
