package workspace

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
)

var (
	// ErrHasResources reports a safe delete of a workspace that still manages
	// resources.
	ErrHasResources = errors.New("workspace still manages resources")
	// ErrStateNotReadable reports a safe delete of a workspace whose state the
	// server cannot count.
	ErrStateNotReadable = errors.New("the server cannot read the state of the workspace")
	// ErrDeleteOverride reports a forced delete that needs the action
	// unit:delete-forced, with an audit entry that names another action.
	ErrDeleteOverride = errors.New("the workspace still manages resources, or the server cannot read its state. " +
		"The delete needs the action " + string(identity.ActionUnitDeleteForced))
	// ErrStateChanged reports that the current state of the workspace is not the
	// one that was counted.
	ErrStateChanged = errors.New("the state changed during the delete")
	// ErrInvalid reports an argument that no correct caller sends.
	ErrInvalid = errors.New("invalid workspace argument")
)

// DeleteMode says which refusals a delete has. The zero value refuses the most.
type DeleteMode uint8

const (
	// DeleteSafe refuses a workspace with resources, with a state that the server
	// cannot read, or with followers.
	DeleteSafe DeleteMode = iota
	// DeleteForced refuses a workspace with resources only without the override. It
	// records the number of followers on the audit entry.
	DeleteForced
)

// CheckedState is the result of a count of the managed resources of a workspace:
// the workspace, the state version that was counted and the count. A delete
// applies only to that state version. The zero value is no result, and each
// delete refuses it.
type CheckedState struct {
	workspace ID
	current   StateVersionID
	count     ResourceCount
}

// NewCheckedState returns the result of a count, for a caller that has a store
// and no service. It returns ErrInvalid for an empty id or an unknown count. An
// empty current means that the workspace has no state version.
func NewCheckedState(id ID, current StateVersionID, count ResourceCount) (CheckedState, error) {
	checked := CheckedState{workspace: id, current: current, count: count}

	return checked, checked.Validate()
}

// Validate returns ErrInvalid for the zero value.
func (c CheckedState) Validate() error {
	if c.workspace == "" || c.count < ResourcesNotReadable || c.count > ResourcesSome {
		return fmt.Errorf("%w: the state was not checked", ErrInvalid)
	}

	return nil
}

// Count returns the result of the count. The zero value of c gives the zero value.
func (c CheckedState) Count() ResourceCount { return c.count }

// NeedsOverride reports whether a forced delete needs the action
// unit:delete-forced. It is true for the zero value.
func (c CheckedState) NeedsOverride() bool { return c.count != ResourcesNone }

// DeleteGuard is what a store checks in the transaction of a delete: the counted
// state and the mode. The zero value deletes nothing, because it has no count.
type DeleteGuard struct {
	State CheckedState
	Mode  DeleteMode
}

// Allow is the check of a store in the transaction of the delete. id and current
// are the values of the row, and action is the action of the audit entry. It
// returns ErrInvalid for a zero value or an unknown mode, and ErrStateChanged for
// another workspace or state version. For a state that needs the override, it
// returns ErrHasResources or ErrStateNotReadable with DeleteSafe, and
// ErrDeleteOverride with DeleteForced and another action than
// unit:delete-forced.
//
// Defense in depth: the service checks the count and the action too. This check
// stays so that a caller of the store cannot skip them. It does not rely on the
// handler or on the service.
func (g DeleteGuard) Allow(action string, id ID, current StateVersionID) error {
	if err := g.State.Validate(); err != nil {
		return err
	}

	if g.Mode != DeleteSafe && g.Mode != DeleteForced {
		return fmt.Errorf("%w: unknown delete mode", ErrInvalid)
	}

	if g.State.workspace != id || g.State.current != current {
		return ErrStateChanged
	}

	if g.Mode == DeleteSafe {
		return g.State.refuseSafe()
	}

	if g.State.NeedsOverride() && action != string(identity.ActionUnitDeleteForced) {
		return ErrDeleteOverride
	}

	return nil
}

// refuseSafe returns the reason why a safe delete refuses the state, or nil.
func (c CheckedState) refuseSafe() error {
	if c.count == ResourcesNone {
		return nil
	}

	if c.count == ResourcesSome {
		return ErrHasResources
	}

	return ErrStateNotReadable
}

// CheckState counts the managed resources of the current state of ref. It reads
// the whole state as a stream. A state that is missing, damaged, encrypted by
// the client or of an unknown shape is a result, not an error: a delete of such
// a workspace needs the override. Each other failure is an error. It returns
// ErrNotFound if no live workspace has ref.
func (s *Service) CheckState(ctx context.Context, ref Ref) (CheckedState, error) {
	w, err := s.Get(ctx, ref)
	if err != nil {
		return CheckedState{}, fmt.Errorf("check the state of %s: %w", ref, err)
	}

	sv, err := s.states.CurrentStateVersion(ctx, w.ID)
	if errors.Is(err, ErrNoState) {
		return NewCheckedState(w.ID, "", ResourcesNone)
	}

	if err != nil {
		return CheckedState{}, fmt.Errorf("check the state of %s: %w", ref, err)
	}

	count, err := s.countVersion(ctx, w, sv)
	if err != nil {
		return CheckedState{}, fmt.Errorf("check the state of %s: %w", ref, err)
	}

	return NewCheckedState(w.ID, sv.ID, count)
}

// StateSize returns the size in bytes of the current state of ref, or 0 when the
// workspace has no state. It reads the record of the state only. It opens neither
// the content nor the outputs, so it also answers for a damaged state. It returns
// ErrNotFound if no live workspace has ref.
func (s *Service) StateSize(ctx context.Context, ref Ref) (int64, error) {
	w, err := s.Get(ctx, ref)
	if err != nil {
		return 0, fmt.Errorf("read the size of the state of %s: %w", ref, err)
	}

	sv, err := s.states.CurrentStateVersion(ctx, w.ID)
	if errors.Is(err, ErrNoState) {
		return 0, nil
	}

	if err != nil {
		return 0, fmt.Errorf("read the size of the state of %s: %w", ref, err)
	}

	return sv.Size, nil
}

// countVersion counts the managed resources of the state version sv of w.
func (s *Service) countVersion(ctx context.Context, w Workspace, sv StateVersion) (ResourceCount, error) {
	// Defense in depth: the store keeps the version of a workspace under that
	// workspace. This check stays so that the count never reads another state.
	if sv.Workspace != w.ID {
		return 0, fmt.Errorf("%w: state version %s", ErrStateVersionNotFound, sv.ID)
	}

	content, err := s.Open(ctx, sv)
	if err != nil {
		return notReadable(err)
	}

	count, err := countResources(content)

	// The count ended, so a failed close changes nothing.
	if closeErr := content.Close(); closeErr != nil {
		s.logger.WarnContext(ctx, "close a counted state",
			slog.String("workspace", w.ID.String()), slog.String("error", closeErr.Error()))
	}

	if err != nil {
		return notReadable(err)
	}

	return count, nil
}

// notReadable returns ResourcesNotReadable for a state whose content is missing
// or damaged. Each other error stays an error, for example a store that does not
// answer: the state can be good, and the next try can read it.
func notReadable(err error) (ResourceCount, error) {
	for _, damaged := range []error{blob.ErrNotFound, ErrSealedContent, ErrStoredContentMismatch} {
		if errors.Is(err, damaged) {
			return ResourcesNotReadable, nil
		}
	}

	return 0, err
}

// SafeDelete soft-deletes the workspace ref when it manages no resources and has
// no followers. It returns ErrHasResources, ErrStateNotReadable or
// dependency.ErrHasDependents, for each caller, and then changes nothing. Its
// other results are those of ForceDelete.
func (s *Service) SafeDelete(ctx context.Context, ref Ref, e audit.Entry) error {
	checked, err := s.CheckState(ctx, ref)
	if err != nil {
		return fmt.Errorf("delete workspace %s: %w", ref, err)
	}

	if refused := checked.refuseSafe(); refused != nil {
		return fmt.Errorf("delete workspace %s: %w", ref, refused)
	}

	return s.remove(ctx, ref, DeleteGuard{State: checked, Mode: DeleteSafe}, e)
}

// ForceDelete soft-deletes the workspace ref, whose state checked describes. It
// also deletes a workspace with followers, and records their number. A workspace
// that manages resources, or whose state the server cannot read, needs an audit
// entry with the action unit:delete-forced: else it returns ErrDeleteOverride. It
// returns ErrStateChanged when another state is current than the one that was
// counted, and ErrInvalid for a zero checked. For another action, the service
// counts the resources again, and compares the state before the permission.
//
// The delete moves the workspace out of every list and keeps it for the
// retention period. It first sweeps the expired pending versions of the
// workspace with their attempted content, as a declare does, so only a pending
// version that has not expired blocks the delete. The sweep runs before the lock
// check, the pending check and the not-found check, so a refused delete still
// removes expired pending rows. It returns ErrLocked while the workspace is
// locked, ErrPendingState while it has a pending state version, and ErrNotFound
// if no live workspace has ref. The write is fenced on the failover version of
// the namespace and only allowed in its primary installation. The delete and the
// audit entry e, stamped with the time of the delete, commit together or not at
// all.
func (s *Service) ForceDelete(ctx context.Context, ref Ref, checked CheckedState, e audit.Entry) error {
	if err := checked.Validate(); err != nil {
		return fmt.Errorf("delete workspace %s: %w", ref, err)
	}

	// Defense in depth: the handler checks unit:delete-forced before it calls
	// ForceDelete, and names it in e. This check stays so that a caller that
	// skips the authorization still cannot delete a workspace with resources. It
	// counts again, because checked is only what the caller says.
	if e.Action != string(identity.ActionUnitDeleteForced) {
		own, err := s.CheckState(ctx, ref)
		if err != nil {
			return fmt.Errorf("delete workspace %s: %w", ref, err)
		}

		// The state can change between the two counts. That is no missing
		// permission, so the caller must count again.
		if own.workspace != checked.workspace || own.current != checked.current {
			return fmt.Errorf("delete workspace %s: %w", ref, ErrStateChanged)
		}

		if own.NeedsOverride() || checked.NeedsOverride() {
			return fmt.Errorf("delete workspace %s: %w", ref, ErrDeleteOverride)
		}
	}

	return s.remove(ctx, ref, DeleteGuard{State: checked, Mode: DeleteForced}, e)
}

// remove soft-deletes the workspace ref after the checks of its caller.
func (s *Service) remove(ctx context.Context, ref Ref, guard DeleteGuard, e audit.Entry) error {
	fence, err := s.fence(ctx, ref.Namespace)
	if err != nil {
		return err
	}

	// A manual lock stops the delete of the workspace. The workspace must exist
	// to be covered: a missing one falls through to the not-found answer of the
	// store. Any other read error refuses the delete (fail closed).
	w, getErr := s.Get(ctx, ref)
	if getErr != nil && !errors.Is(getErr, ErrNotFound) {
		return fmt.Errorf("delete workspace %s: %w", ref, getErr)
	}

	if getErr == nil {
		if lockErr := s.refuseManualLock(ctx, w, ""); lockErr != nil {
			return fmt.Errorf("delete workspace %s: %w", ref, lockErr)
		}

		if sweepErr := s.sweepExpiredRows(ctx, w); sweepErr != nil {
			s.logger.WarnContext(
				ctx,
				"sweep expired state",
				slog.String("workspace", w.ID.String()),
				slog.String("error", sweepErr.Error()),
			)
		}
	}

	e.At = s.clock()
	err = s.workspaces.DeleteWorkspace(
		ctx,
		ref,
		guard,
		fence,
		inventory.Deletion{Entry: e, PurgeAfter: e.At.Add(s.retention)},
	)
	if err != nil {
		return fmt.Errorf("delete workspace %s: %w", ref, err)
	}

	return nil
}
