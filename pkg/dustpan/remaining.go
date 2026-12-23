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
		return 0, nil
	case errors.Is(err, stack.ErrCheckpointMismatch), errors.Is(err, stack.ErrTooLarge):
		return 0, fmt.Errorf("%w: %w", job.ErrStateNotCountable, err)
	case err != nil:
		return 0, fmt.Errorf("read the state of stack %s: %w", ref, err)
	}

	n, err := stack.RemainingResources(cp.Deployment)
	if err != nil {
		return 0, fmt.Errorf("%w: stack %s: %w", job.ErrStateNotCountable, ref, err)
	}

	return n, nil
}

// workspaceResources counts the resources in the current state of a workspace.
func (u unitResources) workspaceResources(ctx context.Context, unit identity.Object) (int64, error) {
	n, err := u.workspaces.RemainingResources(ctx, workspace.ID(unit.UnitID()))

	switch {
	case errors.Is(err, workspace.ErrClientEncrypted), errors.Is(err, workspace.ErrInvalidState),
		errors.Is(err, workspace.ErrTooLarge):
		return 0, fmt.Errorf("%w: %w", job.ErrStateNotCountable, err)
	case err != nil:
		return 0, fmt.Errorf("count the resources of workspace %s: %w", unit, err)
	}

	return n, nil
}
