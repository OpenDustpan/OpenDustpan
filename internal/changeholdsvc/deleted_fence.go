package changeholdsvc

import (
	"context"
	"sync/atomic"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// WithWorkspaceState opts a copy into sealing a new lineage. The config
// must use the same store and keys as the ordinary workspace service.
func (s *DeletedService) WithWorkspaceState(cfg workspace.Config) *DeletedService {
	out := *s
	out.cfg = &cfg
	return &out
}

// DeletedFence is the transaction adapter for one authorized tombstone. Its
// methods recheck the deletion, parent, locks, claims and holds under lock.
// No transaction stays open across a blob read or write.
type DeletedFence interface {
	Stage(ctx context.Context, sv workspace.StateVersion) error
	// Publish reports refused only when COMMIT was never attempted.
	Publish(ctx context.Context, f *WorkspaceFence) (refused bool, err error)
}

// Fence stages only plaintext state on the exact workspace the grant names.
// The temporary service can open and seal its content by ID. The normal
// workspace service and its live inventory lookups remain unchanged.
func (d *DeletedSnapshot) Fence(
	ctx context.Context,
	w workspace.Workspace,
	parent workspace.StateVersionID,
	tx DeletedFence,
) error {
	if d.config == nil {
		return workspace.ErrNotFound
	}
	binding := d.config.Swap(nil)
	if binding == nil {
		return workspace.ErrNotFound
	}
	if tx == nil || binding.States == nil || binding.Workspaces == nil {
		return ErrMissingDependency
	}
	in := d.Release
	if jobContext(ctx) || !d.matchesWorkspace(w) || parent == "" {
		return identity.ErrDenied
	}
	cfg := *binding
	cfg.Workspaces = &deletedWorkspace{Store: cfg.Workspaces, w: w}
	adapter := &deletedStates{
		StateStore: cfg.States,
		w:          w,
		parent:     parent,
		fence:      in.Fence,
		tx:         tx,
		staged:     atomic.Bool{}, refused: false,
	}
	cfg.States = adapter
	t := transactions{cfg: cfg, writer: nil, store: adapter}
	return t.ReleaseChangeHolds(ctx, in)
}

func (d *DeletedSnapshot) matchesWorkspace(w workspace.Workspace) bool {
	in := d.Release
	return in != nil && w.ID.String() == in.Unit.UnitID() && w.NamespaceID == d.Owner &&
		w.Ref.Namespace == in.Unit.Namespace() && w.Ref.Name.String() == in.Unit.UnitName() && !w.Lock.Locked()
}

type deletedWorkspace struct {
	workspace.Store

	w workspace.Workspace
}

func (s *deletedWorkspace) GetWorkspaceByID(_ context.Context, id workspace.ID) (workspace.Workspace, error) {
	if id != s.w.ID {
		return workspace.Workspace{}, workspace.ErrNotFound
	}
	return s.w, nil
}

type deletedStates struct {
	workspace.StateStore

	w       workspace.Workspace
	parent  workspace.StateVersionID
	fence   namespace.Fence
	tx      DeletedFence
	staged  atomic.Bool
	refused bool
}

func (s *deletedStates) CurrentStateVersion(ctx context.Context, id workspace.ID) (workspace.StateVersion, error) {
	cur, err := s.StateStore.CurrentStateVersion(ctx, id)
	if err != nil {
		return workspace.StateVersion{}, err
	}
	if id != s.w.ID || cur.ID != s.parent || cur.Workspace != id || cur.ClientEncrypted != workspace.ClientEncryptedNo {
		return workspace.StateVersion{}, workspace.ErrConcurrentModification
	}
	return cur, nil
}

func (s *deletedStates) CreateStateVersion(
	ctx context.Context,
	sv workspace.StateVersion,
	fence namespace.Fence,
	_ int,
) error {
	if sv.Workspace != s.w.ID || fence != s.fence || !s.staged.CompareAndSwap(false, true) {
		return identity.ErrDenied
	}
	return s.tx.Stage(ctx, sv)
}

func (s *deletedStates) CommitWorkspaceHolds(ctx context.Context, grant *Authorization, f *WorkspaceFence) error {
	in, err := grant.Take()
	if err != nil {
		return err
	}
	if f == nil || !s.staged.Load() || f.Before != s.w || f.After != s.w || f.Expect != s.parent ||
		f.Candidate.ID == "" ||
		f.Candidate.FenceBy != in.Principal.Subject {
		return identity.ErrDenied
	}
	s.refused, err = s.tx.Publish(ctx, f)
	return err
}

func (*deletedStates) CommitStackHolds(context.Context, *Authorization) error {
	return identity.ErrDenied
}
