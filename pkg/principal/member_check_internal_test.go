package principal

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// This file is in package principal, not principal_test, only because it
// calls groupReachCheckForMemberAdd: the check that the service gives to the
// store is not visible to a black-box test when checkGroupReach refuses first.

// allowGuard allows each change of a group, so that only the reach check
// decides.
type allowGuard struct{ Guard }

func (allowGuard) CheckGroupGrants(context.Context, identity.Principal, string, string, GroupChange) error {
	return nil
}

// txMemberStore is a fake store that models the write transaction: AddMember
// runs the check that the service passes, and counts a write only when the
// check allows it.
type txMemberStore struct {
	Store

	writes *int
	ranRun *int
}

func (txMemberStore) GetPrincipal(_ context.Context, id string) (Principal, error) {
	return Principal{
		CreatedAt: time.Unix(0, 0), UpdatedAt: time.Unix(0, 0), DisabledAt: time.Time{}, ID: id,
		Subject: "alice", DisplayName: "", Kind: KindPerson, Source: SourceLocal,
		Namespace: "", GroupCount: 0, BreakGlass: false, name: "",
	}, nil
}

// noActs is the GroupReads of a group that gives no reach.
type noActs struct{}

func (noActs) ActsAs(context.Context, string) ([]string, error) { return nil, nil }

func (s txMemberStore) AddMember(
	ctx context.Context, _ Membership, _ audit.Entry, check MemberCheck, _ MemberAudit,
) error {
	if check != nil {
		*s.ranRun++

		if err := check(ctx, noActs{}); err != nil {
			return err
		}
	}

	*s.writes++

	return nil
}

func nonAdminCaller() identity.Principal {
	return identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Subject: "mallory", DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		Kind: "", Credential: "", JobID: "",
	}
}

func memberCheckService(t *testing.T, store Store) *Service {
	t.Helper()

	svc, err := NewService(Config{
		TempAdmins: nil, Store: store, Guard: allowGuard{Guard: nil}, Namespaces: nil, Tokens: nil,
		GroupReach: nil, Now: nil, NewID: nil,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	return svc
}

// TestAddMemberWithoutGroupReachRefusesNonAdministrator proves that, with no
// GroupReach port and a Guard that allows the change, a caller that is not an
// administrator is refused before the write, and that the check that the
// store runs in the write transaction refuses that caller too. Each layer
// stops the add alone.
func TestAddMemberWithoutGroupReachRefusesNonAdministrator(t *testing.T) {
	t.Parallel()

	t.Run("check before the write", func(t *testing.T) {
		t.Parallel()

		writes, ran := 0, 0
		svc := memberCheckService(t, txMemberStore{Store: nil, writes: &writes, ranRun: &ran})

		var e audit.Entry

		_, err := svc.AddMember(t.Context(), e, nonAdminCaller(), "grp-1", "prn-1")
		if !errors.Is(err, identity.ErrDenied) {
			t.Fatalf("add member error = %v, want identity.ErrDenied", err)
		}

		if writes != 0 || ran != 0 {
			t.Fatalf("writes = %d, checks run = %d, want 0 and 0: the check before the write must stop it", writes, ran)
		}
	})

	t.Run("check in the write transaction", func(t *testing.T) {
		t.Parallel()

		writes, ran := 0, 0
		svc := memberCheckService(t, txMemberStore{Store: nil, writes: &writes, ranRun: &ran})

		check := svc.groupReachCheckForMemberAdd(t.Context(), nonAdminCaller(), "grp-1")
		if check == nil {
			t.Fatal("groupReachCheckForMemberAdd = nil, want a check")
		}

		// The check before the write is not run here: the fake store runs the
		// check as the transaction of the write does.
		store := txMemberStore{Store: nil, writes: &writes, ranRun: &ran}

		var (
			m Membership
			e audit.Entry
		)

		err := store.AddMember(t.Context(), m, e, check, nil)
		if !errors.Is(err, identity.ErrDenied) {
			t.Fatalf("store add member error = %v, want identity.ErrDenied", err)
		}

		if writes != 0 || ran != 1 {
			t.Fatalf("writes = %d, checks run = %d, want 0 and 1", writes, ran)
		}

		admin := nonAdminCaller()
		admin.Admin = true

		if err := svc.groupReachCheckForMemberAdd(t.Context(), admin, "grp-1")(t.Context(), noActs{}); err != nil {
			t.Fatalf("check of an administrator = %v, want nil", err)
		}
	})
}
