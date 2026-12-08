package dustpan

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// noApplierStore keeps the principal records and the session generations that
// the sign-in service needs, and gives no group claim applier.
type noApplierStore struct {
	principal.RecordStore
	session.PrincipalStateStore
}

// TestNewSignInServiceNeedsGroupApplier proves that a store with no group
// claim applier fails the build of the sign-in service. The service never
// runs with a nil applier in silence.
func TestNewSignInServiceNeedsGroupApplier(t *testing.T) {
	t.Parallel()

	_, err := newSignInService(signInServiceInputs{
		principals: nil, store: noApplierStore{RecordStore: nil, PrincipalStateStore: nil}, sessions: nil, audit: nil,
		logger: nil, onAuditFailure: nil, removals: nil, reach: access.ReachConfig{
			Grants: nil, Roles: nil, Callers: nil, Principals: nil, Collections: nil, Units: nil, Settings: nil,
		},
	})
	if !errors.Is(err, errSignInStore) {
		t.Fatalf("newSignInService with no applier = %v, want %v", err, errSignInStore)
	}
}

// TestProtectedGroupsOfFailsClosed proves that a failed protection check
// reports every group of the list as protected, and no error. A reach config
// with no settings port makes the check fail.
func TestProtectedGroupsOfFailsClosed(t *testing.T) {
	t.Parallel()

	ids := []string{"grp-a", "grp-b"}

	got, err := protectedGroupsOf(access.ReachConfig{
		Grants: nil, Roles: nil, Callers: nil, Principals: nil, Collections: nil, Units: nil, Settings: nil,
	})(t.Context(), ids)
	if err != nil {
		t.Fatalf("protected check = %v, want no error", err)
	}

	for _, id := range ids {
		if !got[id] {
			t.Errorf("group %s = %v, want protected after a failed check", id, got[id])
		}
	}
}
