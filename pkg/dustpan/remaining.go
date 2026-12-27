package dustpan

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// errUnitRenamed reports a unit whose name changed during the count.
var errUnitRenamed = errors.New("the unit got another name during the count of its resources")

// latestCheckpoint reads the latest checkpoint of a stack. *stack.Updates implements it.
type latestCheckpoint interface {
	Export(ctx context.Context, ref stack.Ref) (stack.Checkpoint, error)
}

// workspaceResources counts the managed resources in the current state of a workspace.
// *workspace.Service implements it.
type workspaceResources interface {
	RemainingResources(ctx context.Context, id workspace.ID) (int64, error)
}

// unitResources counts the resources that a destroy left in the state of its unit, with
// the reader of the tool of the unit.
type unitResources struct {
	units      job.UnitResolver
	stacks     latestCheckpoint
	workspaces workspaceResources
}

// Remaining returns the number of managed resources in the current state of unit. It
// reads the unit by its stable ID, because a person can rename the unit while its job
// runs. Each unit that it cannot count gives job.ErrStateNotCountable, never 0.
func (u unitResources) Remaining(ctx context.Context, unit identity.Object) (int64, error) {
	live, err := u.units.UnitByID(ctx, unit.Namespace(), unit.UnitID())
	if errors.Is(err, job.ErrNotFound) {
		return 0, fmt.Errorf("%w: unit %s does not exist", job.ErrStateNotCountable, unit)
	}

	if err != nil {
		return 0, fmt.Errorf("find unit %s: %w", unit, err)
	}

	// Defense in depth: the lookup uses the ID alone. An ID of a unit of another tool
	// must not select the state of that unit.
	if live.Tool() != unit.Tool() {
		return 0, fmt.Errorf("%w: unit %s is a unit of another tool", job.ErrStateNotCountable, unit)
	}

	switch live.Tool() {
	case pulumiTool:
		return u.stackResources(ctx, live)
	case opentofuTool:
		return u.workspaceResources(ctx, live)
	default:
		return 0, fmt.Errorf("%w: unit %s has a tool that the server does not know", job.ErrStateNotCountable, unit)
	}
}

// stackResources counts the resources in the latest checkpoint of a stack.
func (u unitResources) stackResources(ctx context.Context, unit identity.Object) (int64, error) {
	project, name, _ := strings.Cut(unit.UnitName(), "/")

	ref, err := stack.ParseRef(unit.Namespace().String(), project, name)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", job.ErrStateNotCountable, err)
	}

	cp, err := u.stacks.Export(ctx, ref)

	switch {
	case errors.Is(err, stack.ErrNoState):
		return 0, u.sameName(ctx, unit)
	case errors.Is(err, stack.ErrCheckpointMismatch), errors.Is(err, stack.ErrTooLarge):
		return 0, fmt.Errorf("%w: %w", job.ErrStateNotCountable, err)
	case err != nil:
		return 0, fmt.Errorf("read the state of stack %s: %w", ref, err)
	}

	if renamed := u.sameStack(ctx, unit, cp.StackID); renamed != nil {
		return 0, renamed
	}

	n, err := stack.RemainingResources(cp.Deployment)
	if errors.Is(err, stack.ErrPendingCreate) {
		return 0, fmt.Errorf("%w: stack %s", job.ErrCreateNotFinished, ref)
	}

	if err != nil {
		return 0, fmt.Errorf("%w: stack %s: %w", job.ErrStateNotCountable, ref, err)
	}

	return n, nil
}

// sameStack checks that a read by name found the stack of unit. After a rename, a new
// stack can have the name.
func (u unitResources) sameStack(ctx context.Context, unit identity.Object, found stack.ID) error {
	// The state of an update that still runs names no stack.
	if found == "" {
		return u.sameName(ctx, unit)
	}

	if string(found) != unit.UnitID() {
		return fmt.Errorf("%w: %s", errUnitRenamed, unit)
	}

	return nil
}

// sameName checks that unit still has the name of the read before. It returns an error
// that allows a new try when it does not.
func (u unitResources) sameName(ctx context.Context, unit identity.Object) error {
	now, err := u.units.UnitByID(ctx, unit.Namespace(), unit.UnitID())
	if errors.Is(err, job.ErrNotFound) {
		return fmt.Errorf("%w: unit %s does not exist now", job.ErrStateNotCountable, unit)
	}

	if err != nil {
		return fmt.Errorf("find unit %s again: %w", unit, err)
	}

	if now.UnitName() != unit.UnitName() {
		return fmt.Errorf("%w: %s", errUnitRenamed, unit)
	}

	return nil
}

// workspaceResources counts the resources in the current state of a workspace.
func (u unitResources) workspaceResources(ctx context.Context, unit identity.Object) (int64, error) {
	n, err := u.workspaces.RemainingResources(ctx, workspace.ID(unit.UnitID()))

	if encrypted, ok := errors.AsType[*workspace.EncryptedStateError](err); ok {
		return 0, fmt.Errorf("workspace %s: %w", unit, &job.EncryptedStateError{State: encrypted.Name})
	}

	switch {
	case errors.Is(err, workspace.ErrClientEncrypted):
		return 0, fmt.Errorf("%w: %w", job.ErrStateNotCountable, err)
	case errors.Is(err, workspace.ErrInvalidState), errors.Is(err, workspace.ErrTooLarge),
		errors.Is(err, workspace.ErrStoredContentMismatch),
		errors.Is(err, workspace.ErrSealedContent):
		return 0, fmt.Errorf("%w: %w", job.ErrStateNotCountable, err)
	case err != nil:
		return 0, fmt.Errorf("count the resources of workspace %s: %w", unit, err)
	}

	return n, nil
}
