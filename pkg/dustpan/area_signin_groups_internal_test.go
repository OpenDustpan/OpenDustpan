package dustpan

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/internal/store/groupclaims"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// noApplierStore keeps the principal records and the session generations that
// the sign-in service needs, and gives no group claim applier.
type noApplierStore struct {
	principal.RecordStore
	session.PrincipalStateStore
}

// nilApplierStore gives a group claim applier that is a nil pointer. A caller
// that stores the result in an interface would hold a non-nil interface with a
// nil pointer, and the first sign-in would panic.
type nilApplierStore struct {
	principal.RecordStore
	session.PrincipalStateStore
}

// GroupClaimApplier returns a nil applier.
func (nilApplierStore) GroupClaimApplier(
	principal.GroupMapper, groupclaims.ProtectedGroups, groupclaims.CoverCheck,
) *groupclaims.Applier {
	return nil
}

// emptyReach is a reach config with no port. The protected-group check fails
// on it.
func emptyReach() access.ReachConfig {
	return access.ReachConfig{
		Grants: nil, Roles: nil, Callers: nil, Principals: nil, Collections: nil, Units: nil, Settings: nil, Now: nil,
	}
}

// TestNewSignInServiceNeedsGroupApplier proves that a store with no group
// claim applier, and a store with a nil applier, each fail the build of the
// sign-in service. The service never runs with a nil applier in silence.
func TestNewSignInServiceNeedsGroupApplier(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		store any
		text  string
	}{
		{
			name: "no applier method", store: noApplierStore{RecordStore: nil, PrincipalStateStore: nil},
			text: "it gives no group claim applier",
		},
		{
			name: "a nil applier", store: nilApplierStore{RecordStore: nil, PrincipalStateStore: nil},
			text: "its group claim applier is nil",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := newSignInService(signInServiceInputs{
				principals: nil, store: tc.store, sessions: nil, audit: nil,
				logger: nil, onAuditFailure: nil, removals: nil, reach: emptyReach(), cover: nil,
				secondFactor: nil, nextToSSO: nil,
			})
			if !errors.Is(err, errSignInStore) || !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("newSignInService = %v, want %v with %q", err, errSignInStore, tc.text)
			}
		})
	}
}

// TestProtectedGroupsOfFailsClosed proves that a failed protection check
// reaches the applier as an error, and that the applier then refuses the add
// with the reason that the check failed. It writes no membership.
func TestProtectedGroupsOfFailsClosed(t *testing.T) {
	t.Parallel()

	st := openClaimStore(t)
	at := time.Date(2026, time.November, 1, 9, 0, 0, 0, time.UTC)

	if _, checkErr := protectedGroupsOf(emptyReach())(t.Context(), []string{"grp-a"}); checkErr == nil {
		t.Fatal("protected check = nil error, want the error of the failed check")
	}

	seedClaimWorld(t, st, at)

	res, err := st.GroupClaimApplier(nil, protectedGroupsOf(emptyReach()), nil).ApplyGroupClaims(
		t.Context(), storetest.ServerChange(at, "principal:prn-alice"),
		principal.GroupClaims{
			PrincipalID: "prn-alice", Source: principal.MembershipSourceClaim, SourceID: "oidc-1",
			Groups: []string{"team"}, Present: true,
		},
	)
	if err != nil {
		t.Fatalf("apply group claims: %v", err)
	}

	if len(res.Added) != 0 || len(res.Refused) != 1 {
		t.Fatalf("result = %+v, want no add and one refusal", res)
	}

	const want = "the group is protected (the protection check failed)"
	if got := refusalReasons(t, st); len(got) != 1 || got[0] != want {
		t.Fatalf("refusal reasons = %q, want [%q]", got, want)
	}
}

// openClaimStore opens a store on a new file and closes it with the test.
func openClaimStore(t *testing.T) *sqlite.Store {
	t.Helper()

	st, err := sqlite.Open(t.Context(), sqlitetest.Path(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	return st
}

// seedClaimWorld stores the person prn-alice, the group grp-a with the name
// team, and the mapping of the claim value team of the provider oidc-1 to it.
func seedClaimWorld(t *testing.T, st *sqlite.Store, at time.Time) {
	t.Helper()

	person := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-alice", Subject: "alice",
		DisplayName: "alice", Kind: principal.KindPerson, Source: principal.SourceLocal,
		Namespace: "", GroupCount: 0, BreakGlass: false,
	}
	group := principal.Group{
		CreatedAt: at, UpdatedAt: at, ID: "grp-a", Name: "team", Description: "", Source: principal.SourceLocal,
		MemberCount: 0, ClosedToIdentityProvider: false,
	}
	mapping := principal.GroupMapping{
		CreatedAt: at, Source: principal.MembershipSourceClaim, SourceID: "oidc-1", ClaimValue: "team",
		GroupID: group.ID, CreatedBy: "admin",
	}

	createErr := st.CreatePrincipal(t.Context(), person, storetest.ServerChange(at, "principal:"+person.ID))
	if createErr != nil {
		t.Fatalf("create person: %v", createErr)
	}

	createErr = st.CreateGroup(t.Context(), group, storetest.ServerChange(at, "group:"+group.ID))
	if createErr != nil {
		t.Fatalf("create group: %v", createErr)
	}

	mapErr := st.PutGroupMapping(t.Context(), mapping, storetest.ServerChange(at, "group-mapping:"+group.ID))
	if mapErr != nil {
		t.Fatalf("map group: %v", mapErr)
	}
}

// refusalReasons returns the reason of each refusal entry of the store.
func refusalReasons(t *testing.T, st *sqlite.Store) []string {
	t.Helper()

	list, err := st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list entries: %v", err)
	}

	var reasons []string

	for i := range list.Entries {
		e := &list.Entries[i]
		if e.Action != principal.AuditActionClaimRefuse {
			continue
		}

		for _, c := range e.Changes {
			if c.Key == "reason" {
				reasons = append(reasons, c.New)
			}
		}
	}

	return reasons
}
