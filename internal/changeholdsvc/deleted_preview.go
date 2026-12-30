package changeholdsvc

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// DeletedPreviewStore has no fallback to the live inventory reader.
type DeletedPreviewStore interface {
	DeletedReleaseOpenings(ctx context.Context, target DeletedPreviewTarget) ([]ReleaseOpening, error)
}

// DeletedPreviewTarget is a single-use read grant. It cannot authorize a
// release, a live lookup or a second deletion of the same stable ID.
type DeletedPreviewTarget struct {
	pending *atomic.Pointer[DeletedPreview]
}

// DeletedPreview identifies the exact tombstone checked by the authorizer.
type DeletedPreview struct {
	Unit      identity.Object
	Owner     namespace.ID
	Fence     namespace.Fence
	DeletedAt time.Time
}

// Take consumes the read grant, including any copies of it.
func (t DeletedPreviewTarget) Take() (*DeletedPreview, error) {
	if t.pending == nil {
		return nil, identity.ErrDenied
	}
	snapshot := t.pending.Swap(nil)
	if snapshot == nil {
		return nil, identity.ErrDenied
	}
	return snapshot, nil
}

// Preview requires the namespace incarnation and timestamp observed during
// deleted inventory resolution. The store binds both in the same statement
// as the job lookup, so an undelete or a reused name yields a hidden miss.
func (s *DeletedService) Preview(
	ctx context.Context,
	owner namespace.ID,
	deletedAt time.Time,
	input *changehold.Release,
) ([]ReleaseOpening, error) {
	if s == nil || s.guard.Authorizer == nil || s.guard.Audit == nil {
		return nil, ErrMissingDependency
	}
	store, ok := s.store.(DeletedPreviewStore)
	if !ok {
		return nil, ErrMissingDependency
	}
	if input == nil {
		return nil, identity.ErrInvalidObject
	}
	in := *input
	if !validDeletedPreview(&in, owner, deletedAt) {
		return nil, identity.ErrInvalidObject
	}
	if err := s.guard.checkPreviewReads(ctx, &in); err != nil {
		return nil, err
	}
	if jobContext(ctx) {
		return nil, identity.ErrDenied
	}
	if err := s.guard.checkActor(ctx, &in); err != nil {
		return nil, err
	}
	var pending atomic.Pointer[DeletedPreview]
	pending.Store(&DeletedPreview{Unit: in.Unit, Owner: owner, Fence: in.Fence, DeletedAt: deletedAt})
	defer pending.Store(nil)
	rows, err := store.DeletedReleaseOpenings(ctx, DeletedPreviewTarget{pending: &pending})
	if err != nil {
		return nil, fmt.Errorf("read deleted held jobs: %w", err)
	}
	return checkedOpenings(rows)
}

func validDeletedPreview(in *changehold.Release, owner namespace.ID, at time.Time) bool {
	_, err := namespace.ParseID(owner.String())
	return err == nil && resolvedUnit(in.Unit, in.Fence) && in.Fence.FailoverVersion > 0 &&
		!at.IsZero() && at.Equal(time.UnixMilli(at.UnixMilli()))
}
