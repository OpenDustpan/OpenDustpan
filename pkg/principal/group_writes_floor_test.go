package principal_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// floorRefusingStore refuses the two group writes with the floor error, as
// an adapter does when the write lowers the working count below the floor.
type floorRefusingStore struct {
	principal.Store
}

func (floorRefusingStore) DeleteGroup(context.Context, string, audit.Entry) error {
	return principal.ErrNoWorkingBreakGlass
}

func (floorRefusingStore) RemoveMember(context.Context, string, string, audit.Entry) error {
	return principal.ErrNoWorkingBreakGlass
}

// TestGroupWritesKeepBreakGlassRefusal proves that the service returns the
// floor refusal of the store for a group delete and a member removal, so that
// the handler can answer with the catalog code. A service that replaced the
// error would hide the reason from the caller and from the audit entry.
func TestGroupWritesKeepBreakGlassRefusal(t *testing.T) {
	t.Parallel()

	svc, err := principal.NewService(principal.Config{
		TempAdmins: nil, Store: floorRefusingStore{Store: openStore(t)}, Guard: principal.AdminOnlyGuard{},
		Namespaces: nil, Tokens: nil, GroupReach: nil, Now: nil, NewID: nil,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	caller := callerOf(true)

	tests := []struct {
		name string
		run  func() error
	}{
		{"delete group", func() error { return svc.DeleteGroup(t.Context(), testEntry(), caller, "grp-any") }},
		{
			"remove member",
			func() error { return svc.RemoveMember(t.Context(), testEntry(), caller, "grp-any", "prn-any") },
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := tc.run(); !errors.Is(got, principal.ErrNoWorkingBreakGlass) {
				t.Fatalf("%s = %v, want %v", tc.name, got, principal.ErrNoWorkingBreakGlass)
			}
		})
	}
}

// groupWriteSpy counts the group writes that reach the store.
type groupWriteSpy struct {
	principal.Store

	removed, deleted int
}

func (s *groupWriteSpy) RemoveMember(context.Context, string, string, audit.Entry) error {
	s.removed++

	return nil
}

func (s *groupWriteSpy) DeleteGroup(context.Context, string, audit.Entry) error {
	s.deleted++

	return nil
}

// TestGroupWritesRefuseACallerWithoutTheActionBeforeTheStore proves that the
// service refuses a caller that lacks the group action before it calls the
// store, so the write and its floor count never run. A hostile caller gets
// the denial and no change, whatever the store would answer.
func TestGroupWritesRefuseACallerWithoutTheActionBeforeTheStore(t *testing.T) {
	t.Parallel()

	spy := &groupWriteSpy{Store: openStore(t), removed: 0, deleted: 0}

	svc, err := principal.NewService(principal.Config{
		TempAdmins: nil, Store: spy, Guard: principal.AdminOnlyGuard{},
		Namespaces: nil, Tokens: nil, GroupReach: nil, Now: nil, NewID: nil,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	caller := callerOf(false)

	removeErr := svc.RemoveMember(t.Context(), testEntry(), caller, "grp-any", "prn-any")
	if !errors.Is(removeErr, identity.ErrDenied) {
		t.Fatalf("remove member without the action = %v, want %v", removeErr, identity.ErrDenied)
	}

	deleteErr := svc.DeleteGroup(t.Context(), testEntry(), caller, "grp-any")
	if !errors.Is(deleteErr, identity.ErrDenied) {
		t.Fatalf("delete group without the action = %v, want %v", deleteErr, identity.ErrDenied)
	}

	if spy.removed != 0 || spy.deleted != 0 {
		t.Fatalf("the store ran %d removals and %d deletions, want none: the service must refuse before the store",
			spy.removed, spy.deleted)
	}
}
