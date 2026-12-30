package changeholdsvc

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// DeletedCommitStore reads and commits against deleted inventory only.
// The store must consume the grant and recheck the deletion under lock.
type DeletedCommitStore interface {
	GetNamespace(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
	GetDeletedUnit(ctx context.Context, ns namespace.Name, tool, unitID string) (inventory.DeletedEntry, error)
	CommitDeletedHolds(ctx context.Context, grant *DeletedAuthorization) error
}

// DeletedService requires explicit selection and a resolved deleted object.
// Neither this service nor the ordinary release retries the other on a miss.
type DeletedService struct {
	guard ReleaseGuard
	store DeletedCommitStore
	cfg   *workspace.Config
}

// NewDeletedReleaseService requires the full authorizer, including deleted
// unit gate facts. A grant on a replacement by name cannot identify the unit.
func NewDeletedReleaseService(guard ReleaseGuard, store DeletedCommitStore) *DeletedService {
	return &DeletedService{guard: guard, store: store, cfg: nil}
}

// Release re-resolves the stable ID and binds the transaction to the exact
// owner and deletion seen here. Hidden units are indistinguishable from misses.
func (s *DeletedService) Release(ctx context.Context, input *changehold.Release) error {
	if s == nil || s.store == nil || s.guard.Authorizer == nil || s.guard.Audit == nil {
		return ErrMissingDependency
	}
	if input == nil {
		return changehold.ErrInvalidRelease
	}

	in := *input
	if strings.TrimSpace(in.Principal.Subject) == "" {
		return identity.ErrUnauthenticated
	}
	if !resolvedUnit(in.Unit, in.Fence) || in.Fence.FailoverVersion < 1 {
		return identity.ErrInvalidObject
	}
	in.By = releaseFacts(ctx, &input.By)
	if in.By.Origin != nil {
		origin := *in.By.Origin
		in.By.Origin = &origin
	}
	in.Request.Jobs = slices.Clone(in.Request.Jobs)
	return s.authorizeDeleted(ctx, &in)
}

func (s *DeletedService) authorizeDeleted(ctx context.Context, in *changehold.Release) error {
	ns, err := s.store.GetNamespace(ctx, in.Fence.Namespace)
	if errors.Is(err, namespace.ErrNotFound) {
		return inventory.ErrUnitNotFound
	}
	if err != nil {
		return fmt.Errorf("resolve deleted unit namespace: %w", err)
	}
	if ns.Name != in.Fence.Namespace {
		return inventory.ErrUnitNotFound
	}
	if _, parseErr := namespace.ParseID(ns.ID.String()); parseErr != nil {
		return namespace.ErrFenced
	}
	if ns.Fence() != in.Fence {
		return namespace.ErrFenced
	}

	if readErr := s.read(ctx, in, identity.ActionNamespaceRead, identity.NamespaceObject(ns.Name)); readErr != nil {
		return readErr
	}
	deleted, err := s.resolve(ctx, in)
	if err != nil {
		return err
	}
	if readErr := s.read(ctx, in, identity.ActionUnitRead, in.Unit); readErr != nil {
		return readErr
	}
	if jobContext(ctx) {
		return s.guard.deny(ctx, in, "only a person can release a change hold", identity.ErrDenied)
	}

	tx := deletedTransaction{store: s.store, owner: ns.ID, deleted: deleted, cfg: s.cfg}
	return (Service{Guard: s.guard, Releaser: &tx}).Release(ctx, in)
}

func (s *DeletedService) resolve(ctx context.Context, in *changehold.Release) (time.Time, error) {
	unit := in.Unit
	d, err := s.store.GetDeletedUnit(ctx, unit.Namespace(), unit.Tool(), unit.UnitID())
	if err != nil && !errors.Is(err, inventory.ErrNotFound) {
		return time.Time{}, fmt.Errorf("read deleted change hold target: %w", err)
	}
	if err != nil || !matchesDeletion(unit, &d) {
		return time.Time{}, s.guard.deny(ctx, in, "change hold target not found", inventory.ErrUnitNotFound)
	}
	return d.DeletedAt, nil
}

func (s *DeletedService) read(
	ctx context.Context,
	in *changehold.Release,
	action identity.Action,
	object identity.Object,
) error {
	err := s.guard.Authorizer.Authorize(ctx, in.Principal, action, object)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ipallow.ErrAddressNotAllowed):
		return s.guard.deny(ctx, in, "change hold release denied by address", err)
	case errors.Is(err, identity.ErrDenied):
		return s.guard.deny(ctx, in, "change hold target not found", inventory.ErrUnitNotFound)
	default:
		return fmt.Errorf("authorize %s for deleted release: %w", action, err)
	}
}

func matchesDeletion(unit identity.Object, d *inventory.DeletedEntry) bool {
	if d.DeletedAt.IsZero() || !d.DeletedAt.Equal(time.UnixMilli(d.DeletedAt.UnixMilli())) ||
		(d.Tool != workspace.InventoryTool && d.Tool != stack.InventoryTool) {
		return false
	}
	resolved, err := identity.UnitObject(d.Tool, d.Namespace, d.Name)
	return err == nil && resolved.WithUnitID(d.UnitID) == unit
}
