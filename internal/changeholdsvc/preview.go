package changeholdsvc

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ReleaseOpening includes a job ID only for the authorized release preview.
// Operation IDs, claim tokens and the reason supplied on release stay private.
type ReleaseOpening struct {
	Job      string
	Reason   changehold.OpenCode
	OpenedAt time.Time
}

// PreviewTarget binds the authorized object to the exact namespace read.
type PreviewTarget struct {
	unit  identity.Object
	owner namespace.ID
	fence namespace.Fence
}

// Resolve rejects an unissued target before the store reads any job IDs.
func (t PreviewTarget) Resolve() (identity.Object, namespace.ID, error) {
	if !resolvedUnit(t.unit, t.fence) || t.owner == "" {
		return identity.Object{}, "", identity.ErrDenied
	}
	return t.unit, t.owner, nil
}

// Fence returns the namespace version observed at authorization.
func (t PreviewTarget) Fence() namespace.Fence { return t.fence }

// PreviewStore reads all recorded openings on one live unit, without paging.
type PreviewStore interface {
	ReleaseOpenings(ctx context.Context, target PreviewTarget) ([]ReleaseOpening, error)
}

// Preview checks job visibility separately from permission to release. Ordinary
// inventory access must never reveal the job IDs. The subsequent release
// verifies the complete job set under the writer lock.
func (g ReleaseGuard) Preview(
	ctx context.Context,
	s PreviewStore,
	owner namespace.ID,
	input *changehold.Release,
) ([]ReleaseOpening, error) {
	if s == nil || g.Authorizer == nil || g.Audit == nil {
		return nil, ErrMissingDependency
	}
	if input == nil || !resolvedUnit(input.Unit, input.Fence) {
		return nil, identity.ErrInvalidObject
	}
	if _, err := namespace.ParseID(string(owner)); err != nil {
		return nil, identity.ErrInvalidObject
	}
	in := *input
	if err := g.checkPreviewReads(ctx, &in); err != nil {
		return nil, err
	}
	if err := g.checkActor(ctx, &in); err != nil {
		return nil, err
	}
	rows, err := s.ReleaseOpenings(ctx, PreviewTarget{unit: in.Unit, owner: owner, fence: in.Fence})
	if err != nil {
		return nil, fmt.Errorf("read held jobs: %w", err)
	}
	return checkedOpenings(rows)
}

func checkedOpenings(rows []ReleaseOpening) ([]ReleaseOpening, error) {
	out := make([]ReleaseOpening, len(rows))
	for i, row := range rows {
		if !job.ValidID(job.ID(row.Job)) || row.OpenedAt.IsZero() {
			return nil, changehold.ErrInvalid
		}
		// Keep opaque recovery codes out of terminals. The release transaction
		// still validates the original record and compares its exact code.
		if !row.Reason.Valid() {
			if !changehold.KnownUnitID(string(row.Reason)) {
				return nil, changehold.ErrInvalid
			}
			row.Reason = changehold.PreviewUnknown
		}
		out[i] = row
	}
	return out, nil
}

func (g ReleaseGuard) checkPreviewReads(ctx context.Context, in *changehold.Release) error {
	for _, a := range []identity.Action{identity.ActionNamespaceRead, identity.ActionUnitRead, identity.ActionJobRead} {
		obj := in.Unit
		if a == identity.ActionNamespaceRead {
			obj = identity.NamespaceObject(in.Fence.Namespace)
		}
		err := g.Authorizer.Authorize(ctx, in.Principal, a, obj)
		if errors.Is(err, identity.ErrDenied) {
			return inventory.ErrUnitNotFound
		}
		if err != nil {
			return fmt.Errorf("authorize release preview: %w", err)
		}
	}
	return nil
}
