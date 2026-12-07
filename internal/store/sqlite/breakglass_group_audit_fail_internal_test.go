package sqlite

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestGroupWriteAuditAppendFailsClosed proves that a failed insert of the
// denied entry of a refused group write fails the whole write: the error is
// not the refusal, no entry stays and the rows of the write do not change.
func TestGroupWriteAuditAppendFailsClosed(t *testing.T) {
	t.Parallel()

	const groupID = "grp-audit-fail"

	at := breakGlassTestTime()

	cases := []struct {
		call func(t *testing.T, s *Store) error
		name string
	}{
		{
			name: "remove a member below the floor",
			call: func(t *testing.T, s *Store) error {
				t.Helper()

				return s.RemoveMember(t.Context(), groupID, "prn-bg-1",
					storetest.ServerChange(at, "group:"+groupID+"#member:prn-bg-1"))
			},
		},
		{
			name: "delete a group below the floor",
			call: func(t *testing.T, s *Store) error {
				t.Helper()

				return s.DeleteGroup(t.Context(), groupID, storetest.ServerChange(at, "group:"+groupID))
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openBreakGlassStore(t)
			seedGroupFloorAdministrator(t, s, at)
			seedGroupFloorGroup(t, s, at, groupID)
			seedGroupFloorSiteGrant(t, s, at, "grt-"+groupID, groupID)
			seedGroupFloorInstallMember(t, s, at, groupID, "prn-bg-1")
			seedGroupFloorInstallMember(t, s, at, groupID, "prn-bg-2")

			requireFailedRefusal(t, s, groupID, tc.call)
		})
	}
}

// requireFailedRefusal runs call with a failing insert of the audit entry and
// checks that the write fails closed.
func requireFailedRefusal(t *testing.T, s *Store, groupID string, call func(t *testing.T, s *Store) error) {
	t.Helper()

	before := serverEntries(t, s)
	failAuditInserts(t, s)

	err := call(t, s)
	if err == nil {
		t.Fatal("write with a failed refusal entry = nil, want an error")
	}

	if errors.Is(err, principal.ErrNoWorkingBreakGlass) {
		t.Fatalf("write with a failed refusal entry = %v, want a failure that is not the refusal", err)
	}

	if after := serverEntries(t, s); after != before {
		t.Fatalf("server entries after the failed refusal entry = %d, want %d", after, before)
	}

	requireGroupUnchanged(t, s, groupID)
}

// requireGroupUnchanged fails the test when the group lost a member or the
// group itself.
func requireGroupUnchanged(t *testing.T, s *Store, groupID string) {
	t.Helper()

	query := principal.Query{After: "", Low: "", High: "", Limit: 1, InstallationOnly: false}

	_, total, err := s.ListMembers(t.Context(), groupID, query)
	if err != nil || total != 2 {
		t.Fatalf("members after the failed refusal entry = %d, %v, want 2, nil", total, err)
	}

	if _, err := s.GetGroup(t.Context(), groupID); err != nil {
		t.Fatalf("group after the failed refusal entry: %v, want the group to stay", err)
	}
}
