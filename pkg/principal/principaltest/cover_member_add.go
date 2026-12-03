package principaltest

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// errCoverRefused is the refusal of the cover check of the conformance
// cases.
var errCoverRefused = errors.New("the cover check refused the add")

// errCoverNoActs reports a group with no grant that acts as a principal.
var errCoverNoActs = errors.New("a group with no grant acts as no principal")

// coverQuery lists every member of a group.
func coverQuery() principal.Query {
	return principal.Query{After: "", Low: "", High: "", Limit: 10, InstallationOnly: false}
}

// RunCoverMemberAdd proves the port contract of a member add: the store runs
// the MemberAudit of a write in the transaction of the write, it passes the
// reads of that transaction, and an error from it refuses the write.
func RunCoverMemberAdd(t *testing.T, open func(t *testing.T) principal.Store) {
	t.Helper()

	t.Run("a cover check that refuses writes no membership", func(t *testing.T) {
		t.Parallel()
		runRefusingCover(t, open(t))
	})

	t.Run("a cover check reads the group in the write", func(t *testing.T) {
		t.Parallel()
		runReadingCover(t, open(t))
	})
}

// runRefusingCover adds a member with a cover check that refuses, and checks
// that the check ran and the store wrote no membership.
func runRefusingCover(t *testing.T, s principal.Store) {
	t.Helper()

	mustCreatePrincipal(t, s, newPrincipal("prn-cover-1", "cover-1", principal.KindPerson))
	mustCreateGroup(t, s, newGroup("grp-cover-1", "cover-1"))

	called := false

	err := s.AddMember(t.Context(), membershipOf("grp-cover-1", "prn-cover-1"), entry(), func(
		context.Context, principal.GroupReads,
	) ([]audit.Change, error) {
		called = true

		return nil, errCoverRefused
	})
	if !errors.Is(err, errCoverRefused) {
		t.Fatalf("add member = %v, want the refusal of the cover check", err)
	}

	if !called {
		t.Fatal("the cover check did not run")
	}

	_, total, err := s.ListMembers(t.Context(), "grp-cover-1", coverQuery())
	if err != nil {
		t.Fatalf("list members: %v", err)
	}

	if total != 0 {
		t.Fatalf("members = %d, want none after the refusal", total)
	}
}

// runReadingCover adds a member with a cover check that reads the group in
// the transaction, and checks that the membership is stored.
func runReadingCover(t *testing.T, s principal.Store) {
	t.Helper()

	mustCreatePrincipal(t, s, newPrincipal("prn-cover-2", "cover-2", principal.KindPerson))
	mustCreateGroup(t, s, newGroup("grp-cover-2", "cover-2"))

	err := s.AddMember(t.Context(), membershipOf("grp-cover-2", "prn-cover-2"), entry(), func(
		ctx context.Context, r principal.GroupReads,
	) ([]audit.Change, error) {
		actsAs, err := r.ActsAs(ctx, "grp-cover-2")
		if err != nil {
			return nil, err
		}

		if len(actsAs) != 0 {
			return nil, errCoverNoActs
		}

		return []audit.Change{{Key: "covered", Old: nil, New: "yes", Layer: "", TakesEffect: ""}}, nil
	})
	if err != nil {
		t.Fatalf("add member: %v", err)
	}

	_, total, err := s.ListMembers(t.Context(), "grp-cover-2", coverQuery())
	if err != nil {
		t.Fatalf("list members: %v", err)
	}

	if total != 1 {
		t.Fatalf("members = %d, want 1", total)
	}
}

// membershipOf returns an active local membership of principalID in
// groupID.
func membershipOf(groupID, principalID string) principal.Membership {
	return principal.Membership{
		AddedAt:     at(1),
		SuspendedAt: time.Time{},
		GroupID:     groupID,
		PrincipalID: principalID,
		Source:      principal.MembershipSourceLocal,
		SourceID:    "",
		State:       principal.MembershipStateActive,
		Pinned:      false,
	}
}
