package storetest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// HoldServiceStore exposes the atomic store only to the internal SQL suite.
type HoldServiceStore interface {
	StackHoldStore
	changeholdsvc.CommitStore
}

// CheckHoldService checks the service and transaction together on a resolved stack.
func CheckHoldService(t *testing.T, s HoldServiceStore, seed func(string, ...any)) {
	t.Helper()
	in := SeedIdleStack(t, seed)
	ctx := t.Context()
	var cfg workspace.Config
	service := changeholdsvc.NewReleaseService(
		changeholdsvc.ReleaseGuard{Authorizer: identity.AdminOnly{}, Audit: s},
		&cfg,
		s,
	)
	if err := s.CommitStackHolds(ctx, new(changeholdsvc.Authorization)); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("empty authorization: %v", err)
	}
	if err := s.CommitWorkspaceHolds(ctx, nil, nil); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("missing authorization: %v", err)
	}
	in.Principal.Admin = false
	if err := service.Release(ctx, in); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("missing permission: %v", err)
	}
	const seededHolds = 3
	assertVisibleHolds(t, s, seededHolds)
	in.Principal.Admin = true
	if err := service.Release(ctx, in); err != nil {
		t.Fatalf("authorized release: %v", err)
	}
	assertVisibleHolds(t, s, 0)
	if err := service.Release(ctx, in); !errors.Is(err, changehold.ErrNone) {
		t.Fatalf("second release: %v", err)
	}
}

func assertVisibleHolds(t *testing.T, s StackHoldStore, want int) {
	t.Helper()
	rows, err := s.OpenUnitHolds(t.Context(), releaseNS, []string{idleStackID})
	if err != nil || len(rows) != want {
		t.Fatalf("open holds: %d, %v; want %d", len(rows), err, want)
	}
}
