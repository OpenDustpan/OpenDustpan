package changeholdsvc

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// Service checks a release before asking for the fenced transaction.
type Service struct {
	Guard    ReleaseGuard
	Releaser changehold.Releaser
}

// Release requires a resolved unit visible to the caller. The caller must
// already have checked read access, hiding an unreadable unit as missing.
// Authorization refusals are recorded by the guard. The transaction alone
// records success, together with the actual jobs it released.
func (s Service) Release(ctx context.Context, input *changehold.Release) error {
	if s.Releaser == nil {
		return ErrMissingDependency
	}
	if input == nil {
		return changehold.ErrInvalidRelease
	}

	in := *input
	if err := s.Guard.checkActor(ctx, &in); err != nil {
		return err
	}

	in.Request.Jobs = slices.Clone(in.Request.Jobs)
	if err := checkRequest(in.Request); err != nil {
		return s.Guard.deny(ctx, &in, "invalid change hold release request", err)
	}

	// Keep the verified actor and fence for the denial even if the
	// transaction adapter stamps its own copy of the input.
	tx := in
	err := s.Releaser.ReleaseChangeHolds(ctx, &tx)
	if err == nil {
		return nil
	}
	if reason := refusalReason(err); reason != "" {
		return s.Guard.deny(ctx, &in, reason, err)
	}

	return fmt.Errorf("release change holds: %w", err)
}

func checkRequest(req changehold.ReleaseRequest) error {
	for _, id := range req.Jobs {
		if !job.ValidID(job.ID(id)) {
			return fmt.Errorf("%w: invalid job ID", changehold.ErrInvalidRelease)
		}
	}

	return req.Validate()
}

func missingTarget(err error) bool {
	return errors.Is(err, inventory.ErrUnitNotFound) || errors.Is(err, namespace.ErrNotFound) ||
		errors.Is(err, stack.ErrNotFound) || errors.Is(err, workspace.ErrNotFound)
}

// Record only definite refusals. An unknown commit outcome must not leave
// both a success and a denial for the same transaction.
func refusalReason(err error) string {
	switch {
	case errors.Is(err, identity.ErrDenied):
		return "change hold release denied by policy"
	case missingTarget(err):
		return "change hold target not found"
	case errors.Is(err, changehold.ErrInvalid):
		return "invalid stored change hold"
	case errors.Is(err, changehold.ErrInvalidRelease):
		return "invalid change hold release request"
	case errors.Is(err, changehold.ErrNone):
		return changehold.ErrNone.Error()
	case errors.Is(err, changehold.ErrOpeningPending):
		return "the change hold opening is pending"
	case errors.Is(err, changehold.ErrChanged):
		return changehold.ErrChanged.Error()
	case errors.Is(err, changehold.ErrJobRuns):
		return changehold.ErrJobRuns.Error()
	case errors.Is(err, changehold.ErrInUse), errors.Is(err, workspace.ErrLockedByOther):
		return changehold.ErrInUse.Error()
	default:
		return stateRefusalReason(err)
	}
}

func stateRefusalReason(err error) string {
	switch {
	case errors.Is(err, stack.ErrUpdateConflict):
		return "running update ownership not confirmed"
	case errors.Is(err, workspace.ErrConcurrentModification):
		return "workspace changed during release"
	case errors.Is(err, workspace.ErrClientEncrypted):
		return "the client encrypted the workspace state"
	default:
		return ""
	}
}
