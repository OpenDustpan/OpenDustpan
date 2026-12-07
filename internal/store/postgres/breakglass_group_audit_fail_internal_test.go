package postgres

import (
	"errors"
	"os"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestGroupWriteAuditAppendFailsClosed proves that a failed insert of the
// denied entry of a refused group write fails the whole write: the error is
// not the refusal, no entry stays and the rows of the write do not change.
// Skips without a PostgreSQL database.
func TestGroupWriteAuditAppendFailsClosed(t *testing.T) {
	t.Parallel()

	base := os.Getenv(agentChecksURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL group audit failure check", agentChecksURL)
	}

	const groupID = "grp-audit-fail"

	at := time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)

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

			s, err := Open(t.Context(), pgtest.MigratedURL(t, base))
			if err != nil {
				t.Fatalf("open store: %v", err)
			}

			t.Cleanup(s.Close)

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

	before := countServerAuditEntriesPG(t, s)
	fault := FailStatementForTest(s, "InsertAuditEntry")

	err := call(t, s)
	if err == nil {
		t.Fatal("write with a failed refusal entry = nil, want an error")
	}

	if errors.Is(err, principal.ErrNoWorkingBreakGlass) {
		t.Fatalf("write with a failed refusal entry = %v, want a failure that is not the refusal", err)
	}

	if fault.Fired() == 0 {
		t.Fatal("the fault of the refusal entry did not fire")
	}

	fault.Restore()

	if after := countServerAuditEntriesPG(t, s); after != before {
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
