package changeholdsvc

import (
	"context"
	"sync/atomic"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// DeletedAuthorization is distinct from a live grant. Copies share one use
// and lose that use when the store callback returns, even on failure.
type DeletedAuthorization struct {
	pending *atomic.Pointer[DeletedSnapshot]
}

// DeletedSnapshot binds the checked request to its owner and tombstone.
type DeletedSnapshot struct {
	Release *changehold.Release
	Owner   namespace.ID
	Deleted time.Time
	config  *atomic.Pointer[workspace.Config]
}

// Take consumes all checked facts together. No caller-supplied identity or
// timestamp accompanies the grant at the store boundary.
func (a *DeletedAuthorization) Take(ctx context.Context) (*DeletedSnapshot, error) {
	if a == nil || a.pending == nil {
		return nil, identity.ErrDenied
	}
	snapshot := a.pending.Swap(nil)
	if snapshot == nil || jobContext(ctx) {
		return nil, identity.ErrDenied
	}

	return snapshot, nil
}

func jobContext(ctx context.Context) bool {
	return workspace.JobFrom(ctx) != "" || stack.JobFrom(ctx) != ""
}

type deletedTransaction struct {
	store   DeletedCommitStore
	owner   namespace.ID
	deleted time.Time
	cfg     *workspace.Config
}

func (t *deletedTransaction) ReleaseChangeHolds(ctx context.Context, in *changehold.Release) error {
	var pending atomic.Pointer[DeletedSnapshot]
	var config atomic.Pointer[workspace.Config]
	config.Store(t.cfg)
	defer config.Store(nil)
	pending.Store(&DeletedSnapshot{Release: in, Owner: t.owner, Deleted: t.deleted, config: &config})
	defer pending.Store(nil)

	return t.store.CommitDeletedHolds(ctx, &DeletedAuthorization{pending: &pending})
}
