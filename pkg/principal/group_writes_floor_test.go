package principal_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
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
