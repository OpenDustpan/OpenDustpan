package changeholdsvc

import (
	"context"
	"slices"
	"sync/atomic"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// CommitStore publishes the release under the namespace and unit locks.
// The store must consume the authorization before attempting any write.
type CommitStore interface {
	CommitStackHolds(ctx context.Context, grant *Authorization) error
	CommitWorkspaceHolds(ctx context.Context, grant *Authorization, fence *WorkspaceFence) error
}

// WorkspaceFence pairs the observed acquisition with its proposed release.
type WorkspaceFence struct {
	Before, After workspace.Workspace
	Candidate     workspace.StateVersion
	Expect        workspace.StateVersionID
}

// Authorization gives the store the one request the service checked.
// Copies share the same single use. A zero value grants nothing.
type Authorization struct {
	request *atomic.Pointer[changehold.Release]
	writer  *stack.UpdatesConfig
}

// Take consumes the authorization, even when the subsequent write fails.
func (a *Authorization) Take() (*changehold.Release, error) {
	if a == nil || a.request == nil {
		return nil, identity.ErrDenied
	}
	in := a.request.Swap(nil)
	if in == nil {
		return nil, identity.ErrDenied
	}
	return in, nil
}

// TakeStack consumes the same single use as Take. The caller cannot
// supply a different writer when it presents a grant.
func (a *Authorization) TakeStack() (*changehold.Release, *stack.UpdatesConfig, error) {
	in, err := a.Take()
	if err != nil {
		return nil, nil, err
	}
	if in.Unit.Tool() != stack.InventoryTool {
		return nil, nil, identity.ErrDenied
	}
	if a.writer == nil {
		return in, nil, nil
	}
	writer := *a.writer
	return in, &writer, nil
}

// AuthorizedService exposes only the checked entry point.
type AuthorizedService struct{ service Service }

// NewReleaseService builds a service for stores that support atomic release.
// Its transaction adapter is private. It can only receive the validated
// snapshot from Service.Release after the person and permission checks.
func NewReleaseService(guard ReleaseGuard, cfg *workspace.Config, store CommitStore) *AuthorizedService {
	return NewReleaseServiceWithJournal(guard, cfg, store, nil)
}

// NewReleaseServiceWithJournal adds a trusted writer for held stacks with
// pending journal batches. A nil writer keeps those releases blocked.
func NewReleaseServiceWithJournal(
	guard ReleaseGuard,
	cfg *workspace.Config,
	store CommitStore,
	writer *stack.UpdatesConfig,
) *AuthorizedService {
	if cfg == nil || store == nil {
		return nil
	}
	tx := &transactions{cfg: *cfg, store: store, writer: nil}
	if writer != nil {
		snapshot := *writer
		tx.writer = &snapshot
	}
	return &AuthorizedService{service: Service{Guard: guard, Releaser: tx}}
}

// Release checks a resolved unit before opening its transaction.
func (s *AuthorizedService) Release(ctx context.Context, in *changehold.Release) error {
	if s == nil {
		return ErrMissingDependency
	}
	return s.service.Release(ctx, in)
}

type transactions struct {
	cfg    workspace.Config
	writer *stack.UpdatesConfig
	store  CommitStore
}

func (t *transactions) ReleaseChangeHolds(ctx context.Context, in *changehold.Release) error {
	var request atomic.Pointer[changehold.Release]
	request.Store(in)
	defer request.Store(nil)
	grant := &Authorization{request: &request, writer: nil}
	switch in.Unit.Tool() {
	case stack.InventoryTool:
		grant.writer = t.writer
		return t.store.CommitStackHolds(ctx, grant)
	case workspace.InventoryTool:
		if t.cfg.States == nil {
			return ErrMissingDependency
		}
		cfg := t.cfg
		// Only this short-lived workspace service can see the authorization.
		// The server's ordinary state store never accepts an asserted principal.
		cfg.States = &authorizedStates{
			StateStore: cfg.States,
			store:      t.store,
			grant:      grant,
			issued:     atomic.Bool{},
			committed:  atomic.Bool{},
		}
		svc, err := workspace.NewService(cfg)
		if err != nil {
			return err
		}
		return svc.FenceHeldUnit(ctx, &workspace.HoldRelease{
			Unit: in.Unit, Fence: in.Fence, Principal: in.Principal, By: in.By,
			Jobs: slices.Clone(in.Request.Jobs), Reason: in.Request.Reason,
		})
	default:
		return identity.ErrInvalidObject
	}
}

type authorizedStates struct {
	workspace.StateStore

	store     CommitStore
	grant     *Authorization
	issued    atomic.Bool
	committed atomic.Bool
}

func (s *authorizedStates) AuthorizeHoldRelease(ctx context.Context, input *workspace.HoldRelease) (func(
	ctx context.Context, before, after workspace.Workspace, candidate workspace.StateVersion, expect workspace.StateVersionID,
) (refused bool, err error), error,
) {
	in := s.grant.request.Load()
	if in == nil || input == nil || workspace.JobFrom(ctx) != "" || !sameRequest(in, input) ||
		!s.issued.CompareAndSwap(false, true) {
		return nil, identity.ErrDenied
	}
	return s.commit, nil
}

func sameRequest(in *changehold.Release, input *workspace.HoldRelease) bool {
	return input.Unit == in.Unit && input.Fence == in.Fence && input.Principal == in.Principal &&
		input.Reason == in.Request.Reason && slices.Equal(input.Jobs, in.Request.Jobs) &&
		input.By.RequestID == in.By.RequestID && input.By.SourceIP == in.By.SourceIP &&
		input.By.UserAgent == in.By.UserAgent && input.By.Channel == in.By.Channel && sameOrigin(in, input)
}

func sameOrigin(in *changehold.Release, input *workspace.HoldRelease) bool {
	a, b := in.By.Origin, input.By.Origin
	return a == b || (a != nil && b != nil && *a == *b)
}

func (s *authorizedStates) commit(
	ctx context.Context,
	before, after workspace.Workspace,
	sv workspace.StateVersion,
	expect workspace.StateVersionID,
) (bool, error) {
	if !s.issued.Load() || !s.committed.CompareAndSwap(false, true) {
		return true, identity.ErrDenied
	}
	f := WorkspaceFence{Before: before, After: after, Candidate: sv, Expect: expect}
	err := s.store.CommitWorkspaceHolds(ctx, s.grant, &f)
	// Deleted workspaces cannot start a live write to sweep a failed
	// attempt. Use the store's proof that it never attempted COMMIT.
	if deleted, ok := s.store.(*deletedStates); ok {
		return deleted.refused, err
	}
	// Preserve staged content on ambiguous errors. A sweep can reclaim an
	// abandoned pending version, but cannot repair a missing current blob.
	return err != nil && refusalReason(err) != "", err
}
