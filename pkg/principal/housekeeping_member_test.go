package principal_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// housekeepingMemberCause is the cause of the denied entry of a refused
// membership of a housekeeping principal.
const housekeepingMemberCause = "a housekeeping principal holds no membership"

// refusingStore is a store whose AddMember returns the refusal of a
// housekeeping member, as the store does in its transaction, so that a test
// reaches the store refusal of a principal that the service let through.
type refusingStore struct {
	*sqlite.Store

	adds atomic.Int32
}

func (s *refusingStore) AddMember(
	_ context.Context, m principal.Membership, _ audit.Entry, _ principal.MemberCheck, _ principal.MemberAudit,
) error {
	s.adds.Add(1)

	return principal.RefuseHousekeepingMember("prn-housekeeping-"+m.PrincipalID, "")
}

func newHousekeepingMemberService(t *testing.T, st principal.Store) *principal.Service {
	t.Helper()

	svc, err := principal.NewService(principal.Config{
		TempAdmins: nil,
		Store:      st,
		Guard:      principal.AdminOnlyGuard{},
		Namespaces: nil,
		Tokens:     nil,
		GroupReach: nil,
		Now:        nil,
		NewID:      nil,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	return svc
}

// wantHousekeepingMemberDenied fails unless err is the refusal of a
// housekeeping member and the log holds exactly one denied entry with the
// object and the cause of that refusal.
func wantHousekeepingMemberDenied(t *testing.T, st *sqlite.Store, err error, groupID, principalID string) {
	t.Helper()

	if !errors.Is(err, principal.ErrHousekeepingMember) || !errors.Is(err, principal.ErrReservedSubject) {
		t.Fatalf("add = %v, want ErrHousekeepingMember and ErrReservedSubject", err)
	}

	got := deniedEntries(t, st)
	if len(got) != 1 {
		t.Fatalf("denied entries = %d, want 1", len(got))
	}

	e := got[0]
	if e.Action != testEntry().Action || e.Subject != "admin" || e.Object != principal.MemberRef(groupID, principalID) {
		t.Fatalf("denied entry = %+v, want the action, the subject and the object of the refusal", e)
	}

	if len(e.Changes) != 1 || e.Changes[0].Key != "cause" || e.Changes[0].New != housekeepingMemberCause {
		t.Fatalf("denied entry changes = %+v, want the cause %q", e.Changes, housekeepingMemberCause)
	}
}

// wantNoMembers fails unless the group has no member.
func wantNoMembers(t *testing.T, svc *principal.Service, groupID string) {
	t.Helper()

	page, err := svc.ListMembers(t.Context(), groupID, principal.PageRequest{Prefix: "", Cursor: "", Limit: 0})
	if err != nil {
		t.Fatalf("list the members: %v", err)
	}

	if len(page.Items) != 0 || page.Total != 0 {
		t.Fatalf("members after a refused add = %+v, want none", page)
	}
}

// TestServiceRefusesHousekeepingMember proves that the service refuses each
// housekeeping principal, and an ID that looks like one, before the store
// write, and writes one denied entry.
func TestServiceRefusesHousekeepingMember(t *testing.T) {
	t.Parallel()

	purposes := principal.HousekeepingPurposes()
	ids := make([]string, 0, len(purposes)+2)
	ids = append(ids, "PRN-HOUSEKEEPING-token-sweep", "prn-housekeeping-unknown")

	for _, purpose := range purposes {
		ids = append(ids, purpose.ID())
	}

	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			t.Parallel()

			st := &memberAddSpy{Store: openStore(t), adds: atomic.Int32{}}
			svc := newHousekeepingMemberService(t, st)

			group, err := svc.CreateGroup(t.Context(), testEntry(), principal.GroupInput{Name: "ops", Description: ""})
			if err != nil {
				t.Fatalf("create the group: %v", err)
			}

			_, addErr := svc.AddMember(t.Context(), testEntry(), adminCaller(), group.ID, id)

			raw, ok := st.Store.(*sqlite.Store)
			if !ok {
				t.Fatal("the store is not a SQLite store")
			}

			wantHousekeepingMemberDenied(t, raw, addErr, group.ID, id)
			wantNoMembers(t, svc, group.ID)

			if n := st.adds.Load(); n != 0 {
				t.Fatalf("member writes = %d, want 0: the service refuses by itself", n)
			}
		})
	}
}

// TestServiceAuditsStoreRefusalOfHousekeepingMember proves that the service
// writes the denied entry when the store refuses a membership as the
// membership of a housekeeping principal.
func TestServiceAuditsStoreRefusalOfHousekeepingMember(t *testing.T) {
	t.Parallel()

	st := &refusingStore{Store: openStore(t), adds: atomic.Int32{}}
	svc := newHousekeepingMemberService(t, st)

	group, err := svc.CreateGroup(t.Context(), testEntry(), principal.GroupInput{Name: "ops", Description: ""})
	if err != nil {
		t.Fatalf("create the group: %v", err)
	}

	person, err := svc.CreatePrincipal(t.Context(), testEntry(), principal.Input{
		Subject: "alice@example.com", DisplayName: "", Kind: principal.KindPerson,
	})
	if err != nil {
		t.Fatalf("create the person: %v", err)
	}

	_, addErr := svc.AddMember(t.Context(), testEntry(), adminCaller(), group.ID, person.ID)

	if n := st.adds.Load(); n != 1 {
		t.Fatalf("member writes = %d, want 1: the store refuses the write", n)
	}

	wantHousekeepingMemberDenied(t, st.Store, addErr, group.ID, person.ID)
	wantNoMembers(t, svc, group.ID)
}

// TestRefuseHousekeepingMember proves the rule on each form of a
// housekeeping ID and subject, and that an ordinary principal passes.
func TestRefuseHousekeepingMember(t *testing.T) {
	t.Parallel()

	cases := []struct {
		id, subject string
		refused     bool
	}{
		{id: "prn-housekeeping-token-sweep", subject: "housekeeping:token-sweep", refused: true},
		{id: "prn-housekeeping-token-sweep", subject: "", refused: true},
		{id: "Prn-Housekeeping-x", subject: "ordinary", refused: true},
		{id: "prn-other", subject: "HOUSEKEEPING:token-sweep", refused: true},
		{id: "prn-other", subject: "housekeeping:", refused: true},
		{id: "prn-housekeeping", subject: "ordinary", refused: false},
		{id: "prn-alice", subject: "alice", refused: false},
		{id: "prn-alice", subject: "x-housekeeping:token-sweep", refused: false},
	}

	for _, tc := range cases {
		err := principal.RefuseHousekeepingMember(tc.id, tc.subject)
		if got := err != nil; got != tc.refused {
			t.Fatalf("RefuseHousekeepingMember(%q, %q) = %v, want refused %v", tc.id, tc.subject, err, tc.refused)
		}

		bothSentinels := errors.Is(err, principal.ErrHousekeepingMember) && errors.Is(err, principal.ErrReservedSubject)
		if tc.refused && !bothSentinels {
			t.Fatalf("RefuseHousekeepingMember(%q, %q) = %v, want both sentinels", tc.id, tc.subject, err)
		}
	}
}
