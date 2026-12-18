package postgres

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/groupclaims"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// This file is in the store package, not a _test package, only because it
// calls claimTx through the unexported claimRunner.

// errClaimNotAdded reports a membership of a person that the claims
// transaction did not add.
var errClaimNotAdded = errors.New("the membership of prn-alice was not added")

// claimMembership returns an active membership from a claim of the principal
// id in the group grp-team.
func claimMembership(id string) principal.Membership {
	return principal.Membership{
		AddedAt:     time.UnixMilli(1_700_000_000_000).UTC(),
		SuspendedAt: time.Time{},
		GroupID:     "grp-team",
		PrincipalID: id,
		Source:      principal.MembershipSourceClaim,
		SourceID:    "issuer",
		State:       principal.MembershipStateActive,
		Pinned:      false,
	}
}

// TestClaimAddMemberRefusesHousekeepingPrincipal proves that the member add
// of the claims transaction refuses each housekeeping principal on its own,
// without the check of the target of the run, and writes nothing. It accepts
// a person.
func TestClaimAddMemberRefusesHousekeepingPrincipal(t *testing.T) {
	t.Parallel()

	s := stagedMembershipStore(t, nil)
	runner := claimRunner{s: s}
	e := stagedGrantEntry(audit.ServerScope, principal.AuditActionClaimAdd, "group:grp-team")

	for _, purpose := range principal.HousekeepingPurposes() {
		err := runner.InTx(t.Context(), e, func(tx groupclaims.Tx) error {
			_, addErr := tx.AddMember(t.Context(), claimMembership(purpose.ID()))

			return addErr
		})
		if !errors.Is(err, principal.ErrHousekeepingMember) {
			t.Fatalf("add %s = %v, want ErrHousekeepingMember", purpose.Name(), err)
		}

		q := principal.Query{After: "", Low: "", High: "", Limit: principal.MaxLimit, InstallationOnly: false}

		groups, _, err := s.ListGroupsOf(t.Context(), purpose.ID(), q)
		if err != nil {
			t.Fatalf("list the groups of %s: %v", purpose.Name(), err)
		}

		if len(groups) != 0 {
			t.Fatalf("groups of %s = %d, want 0", purpose.Name(), len(groups))
		}
	}

	err := runner.InTx(t.Context(), e, func(tx groupclaims.Tx) error {
		added, addErr := tx.AddMember(t.Context(), claimMembership("prn-alice"))
		if addErr == nil && !added {
			return errClaimNotAdded
		}

		return addErr
	})
	if err != nil {
		t.Fatalf("add prn-alice: %v", err)
	}
}
