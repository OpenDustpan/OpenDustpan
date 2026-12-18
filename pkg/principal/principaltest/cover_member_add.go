package principaltest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// errMemberCheck is the error that a refusing check of these cases returns.
var errMemberCheck = errors.New("principaltest: member check refuses")

// coverAllowCheck is the check of these cases that allows each write: a
// case that does not test the check passes it.
func coverAllowCheck(context.Context, principal.GroupReads) error { return nil }

// coverMembership returns an active local membership of principalID in groupID.
func coverMembership(groupID, principalID string) principal.Membership {
	return principal.Membership{
		AddedAt: at(1), SuspendedAt: time.Time{}, GroupID: groupID, PrincipalID: principalID,
		Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive, Pinned: false,
	}
}

// coverSeed stores the principal prn-1 and the group grp-1.
func coverSeed(t *testing.T, s principal.Store) {
	t.Helper()

	mustCreatePrincipal(t, s, newPrincipal("prn-1", "alice", principal.KindPerson))
	mustCreateGroup(t, s, newGroup("grp-1", "ops"))
}

// coverMemberCount returns the number of members of grp-1.
func coverMemberCount(t *testing.T, s principal.Store) int {
	t.Helper()

	members, _, err := s.ListMembers(t.Context(), "grp-1", all())
	if err != nil {
		t.Fatalf("list members: %v", err)
	}

	return len(members)
}

// coverAuditCount returns the number of entries in @server, or -1 when the
// store keeps no audit log to read.
func coverAuditCount(t *testing.T, s principal.Store) int {
	t.Helper()

	l, ok := s.(auditLister)
	if !ok {
		return -1
	}

	listing, err := l.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list entries: %v", err)
	}

	return len(listing.Entries)
}

// coverNothingWritten fails when the member list or the audit log changed.
func coverNothingWritten(t *testing.T, s principal.Store, members, entries int) {
	t.Helper()

	if got := coverMemberCount(t, s); got != members {
		t.Fatalf("members = %d, want %d", got, members)
	}

	if got := coverAuditCount(t, s); got != entries {
		t.Fatalf("audit entries = %d, want %d", got, entries)
	}
}

// testMemberAddNilCheck proves that a nil check is ErrInvalid and writes nothing.
func testMemberAddNilCheck(t *testing.T, s principal.Store) {
	t.Helper()
	coverSeed(t, s)

	entries := coverAuditCount(t, s)
	called := false
	more := principal.MemberAudit(func(context.Context, principal.GroupReads) ([]audit.Change, error) {
		called = true

		return nil, nil
	})

	err := s.AddMember(t.Context(), coverMembership("grp-1", "prn-1"), entry(), nil, more)
	wantErr(t, "add with a nil check", err, principal.ErrInvalid)

	if called {
		t.Fatal("more ran after a nil check")
	}

	coverNothingWritten(t, s, 0, entries)
}

// testMemberAddCheckError proves that an error of the check refuses the write.
func testMemberAddCheckError(t *testing.T, s principal.Store) {
	t.Helper()
	coverSeed(t, s)

	entries := coverAuditCount(t, s)
	moreCalled := false
	more := principal.MemberAudit(func(context.Context, principal.GroupReads) ([]audit.Change, error) {
		moreCalled = true

		return nil, nil
	})
	check := principal.MemberCheck(func(context.Context, principal.GroupReads) error { return errMemberCheck })

	err := s.AddMember(t.Context(), coverMembership("grp-1", "prn-1"), entry(), check, more)
	wantErr(t, "add with a refusing check", err, errMemberCheck)

	if moreCalled {
		t.Fatal("more ran after a refusing check")
	}

	coverNothingWritten(t, s, 0, entries)
}

// testMemberAddMissingSkipsCheck proves that a missing group or principal is
// ErrNotFound and that the check does not run.
func testMemberAddMissingSkipsCheck(t *testing.T, s principal.Store) {
	t.Helper()
	coverSeed(t, s)

	entries := coverAuditCount(t, s)
	called := false
	check := principal.MemberCheck(func(context.Context, principal.GroupReads) error {
		called = true

		return nil
	})

	cases := []struct {
		name        string
		groupID     string
		principalID string
	}{
		{"a missing group", "grp-missing", "prn-1"},
		{"a missing principal", "grp-1", "prn-missing"},
	}
	for _, tc := range cases {
		err := s.AddMember(t.Context(), coverMembership(tc.groupID, tc.principalID), entry(), check, nil)
		wantErr(t, "add with "+tc.name, err, principal.ErrNotFound)
	}

	if called {
		t.Fatal("the check ran for a missing group or principal")
	}

	coverNothingWritten(t, s, 0, entries)
}

// testMemberAddOrder proves that the check runs before more, and more only
// after the check returns nil.
func testMemberAddOrder(t *testing.T, s principal.Store) {
	t.Helper()
	coverSeed(t, s)

	var events []string

	check := principal.MemberCheck(func(context.Context, principal.GroupReads) error {
		events = append(events, "check")

		return nil
	})
	more := principal.MemberAudit(func(context.Context, principal.GroupReads) ([]audit.Change, error) {
		events = append(events, "more")

		return nil, nil
	})

	err := s.AddMember(t.Context(), coverMembership("grp-1", "prn-1"), entry(), check, more)
	if err != nil {
		t.Fatalf("add: %v", err)
	}

	if !slices.Equal(events, []string{"check", "more"}) {
		t.Fatalf("order = %q, want check then more", events)
	}

	if got := coverMemberCount(t, s); got != 1 {
		t.Fatalf("members = %d, want 1", got)
	}
}

// testMemberAddReadsGrants proves that r of the check gives the grant reads
// of pkg/access, and that it sees a grant that committed before the call.
func testMemberAddReadsGrants(t *testing.T, s principal.Store) {
	t.Helper()

	store, ok := s.(workingBreakGlassStore)
	if !ok {
		t.Skip("the store keeps no grants")
	}

	coverSeed(t, store)

	subject := access.Subject{Kind: access.SubjectGroup, ID: "grp-1"}
	countGrant(t, store, installationGrant("grt-cover-1", subject, access.RoleSiteAdministrator))

	var seen []string

	check := principal.MemberCheck(func(ctx context.Context, r principal.GroupReads) error {
		reads, isReads := r.(access.GrantReads)
		if !isReads {
			t.Error("r does not implement access.GrantReads")

			return nil
		}

		grants, err := reads.GrantsOf(ctx, subject)
		if err != nil {
			return err
		}

		for i := range grants {
			seen = append(seen, grants[i].ID)
		}

		return nil
	})

	err := store.AddMember(t.Context(), coverMembership("grp-1", "prn-1"), entry(), check, nil)
	if err != nil {
		t.Fatalf("add: %v", err)
	}

	if !slices.Equal(seen, []string{"grt-cover-1"}) {
		t.Fatalf("grants of the group in r = %q, want grt-cover-1", seen)
	}
}

// testMemberAddAlreadyMember proves that a check that allows and a principal
// that is a member already give ErrAlreadyExists and no second row.
func testMemberAddAlreadyMember(t *testing.T, s principal.Store) {
	t.Helper()
	coverSeed(t, s)

	err := s.AddMember(t.Context(), coverMembership("grp-1", "prn-1"), entry(), coverAllowCheck, nil)
	if err != nil {
		t.Fatalf("first add: %v", err)
	}

	entries := coverAuditCount(t, s)
	checked := false
	check := principal.MemberCheck(func(context.Context, principal.GroupReads) error {
		checked = true

		return nil
	})

	err = s.AddMember(t.Context(), coverMembership("grp-1", "prn-1"), entry(), check, nil)
	wantErr(t, "add a member again", err, principal.ErrAlreadyExists)

	if !checked {
		t.Fatal("the check did not run before the insert refused the second row")
	}

	coverNothingWritten(t, s, 1, entries)
}

// testMemberAddHousekeeping proves that the store refuses a membership of
// each housekeeping principal in the transaction of the write, also when the
// check allows it, and that the refusal writes nothing. The store writes no
// entry for the refusal: the service writes the denied entry.
func testMemberAddHousekeeping(t *testing.T, s principal.Store) {
	t.Helper()
	coverSeed(t, s)

	entries := coverAuditCount(t, s)
	moreCalled := false
	more := principal.MemberAudit(func(context.Context, principal.GroupReads) ([]audit.Change, error) {
		moreCalled = true

		return nil, nil
	})

	for _, purpose := range principal.HousekeepingPurposes() {
		err := s.AddMember(t.Context(), coverMembership("grp-1", purpose.ID()), entry(), coverAllowCheck, more)
		wantErr(t, "add "+purpose.Name(), err, principal.ErrHousekeepingMember)
		wantErr(t, "add "+purpose.Name(), err, principal.ErrReservedSubject)
	}

	if moreCalled {
		t.Fatal("more ran for a housekeeping principal")
	}

	coverNothingWritten(t, s, 0, entries)

	for _, purpose := range principal.HousekeepingPurposes() {
		groups, _, err := s.ListGroupsOf(t.Context(), purpose.ID(), all())
		if err != nil {
			t.Fatalf("list the groups of %s: %v", purpose.Name(), err)
		}

		if len(groups) != 0 {
			t.Fatalf("groups of %s = %d, want 0", purpose.Name(), len(groups))
		}
	}
}
