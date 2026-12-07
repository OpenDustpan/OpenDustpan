package sqlite

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// hostileGroupEntries returns the hostile entries of a group write, each
// with the name of its case.
func hostileGroupEntries(t *testing.T) []struct {
	name  string
	entry audit.Entry
} {
	t.Helper()

	at := breakGlassTestTime()
	base := func() audit.Entry { return storetest.ServerChange(at, "group:grp-hostile#member:prn-bg-1") }

	crlf := base()
	crlf.Object = "g\r\nx"

	longAgent := base()
	longAgent.UserAgent = strings.Repeat("a", audit.MaxUserAgentLen+1)

	otherScope := base()
	otherScope.Namespace = "team-a"

	noSubject := base()
	noSubject.Subject = ""

	return []struct {
		name  string
		entry audit.Entry
	}{
		{name: "an object with CR and LF", entry: crlf},
		{name: "a user agent over the limit", entry: longAgent},
		{name: "a namespace other than the installation", entry: otherScope},
		{name: "an empty subject", entry: noSubject},
	}
}

// seedHostileGroup stores the group grp-hostile with two working break-glass
// members.
func seedHostileGroup(t *testing.T, s *Store) {
	t.Helper()

	at := breakGlassTestTime()

	seedGroupFloorAdministrator(t, s, at)
	seedGroupFloorGroup(t, s, at, "grp-hostile")
	seedGroupFloorSiteGrant(t, s, at, "grt-hostile", "grp-hostile")
	seedGroupFloorInstallMember(t, s, at, "grp-hostile", "prn-bg-1")
	seedGroupFloorInstallMember(t, s, at, "grp-hostile", "prn-bg-2")
}

// namespaceEntries counts the entries of the audit scope ns.
func namespaceEntries(t *testing.T, s *Store, ns namespace.Name) int {
	t.Helper()

	listing, err := s.List(t.Context(), ns, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list %s entries: %v", ns, err)
	}

	return len(listing.Entries)
}

// removeHostileMember ends the membership of prn-bg-1 in grp-hostile.
func removeHostileMember(t *testing.T, q *db.Queries) error {
	t.Helper()

	_, err := q.RemoveGroupMember(t.Context(), db.RemoveGroupMemberParams{
		RemovedAtMs: nullMillis(codec.Millis(breakGlassTestTime())),
		GroupID:     "grp-hostile",
		PrincipalID: "prn-bg-1",
	})

	return err
}

// requireHostileRefused checks that err is audit.ErrInvalidEntry and that no
// row and no entry changed.
func requireHostileRefused(t *testing.T, s *Store, err error, server, teamA int) {
	t.Helper()

	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("write with a hostile entry = %v, want audit.ErrInvalidEntry", err)
	}

	if got := serverEntries(t, s); got != server {
		t.Fatalf("server entries after the hostile entry = %d, want %d", got, server)
	}

	if got := namespaceEntries(t, s, "team-a"); got != teamA {
		t.Fatalf("team-a entries after the hostile entry = %d, want %d", got, teamA)
	}

	requireGroupUnchanged(t, s, "grp-hostile")
}

// TestAppendGroupRefusalRefusesHostileEntries sends hostile entries directly
// to appendGroupRefusal, in a transaction that has already ended a
// membership. The append of an entry does not refuse a scope, so the check in
// appendGroupRefusal is the layer that refuses the namespace case. Each case
// returns audit.ErrInvalidEntry, the transaction rolls back, and no row and
// no entry change.
func TestAppendGroupRefusalRefusesHostileEntries(t *testing.T) {
	t.Parallel()

	for _, tc := range hostileGroupEntries(t) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openBreakGlassStore(t)
			seedHostileGroup(t, s)
			server, teamA := serverEntries(t, s), namespaceEntries(t, s, "team-a")

			err := s.inTx(t.Context(), func(q *db.Queries) error {
				if err := removeHostileMember(t, q); err != nil {
					return err
				}

				return appendGroupRefusal(t.Context(), q, tc.entry)
			})

			requireHostileRefused(t, s, err, server, teamA)
		})
	}
}

// TestInBreakGlassGroupTxRefusesHostileEntries sends hostile entries directly
// to inBreakGlassGroupTx with a write that ends a membership. Each case
// returns audit.ErrInvalidEntry, and no row and no entry change.
func TestInBreakGlassGroupTxRefusesHostileEntries(t *testing.T) {
	t.Parallel()

	for _, tc := range hostileGroupEntries(t) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openBreakGlassStore(t)
			seedHostileGroup(t, s)
			server, teamA := serverEntries(t, s), namespaceEntries(t, s, "team-a")

			err := s.inBreakGlassGroupTx(t.Context(), tc.entry, func(q *db.Queries) error {
				t.Error("fn ran for a hostile entry")

				return removeHostileMember(t, q)
			})

			requireHostileRefused(t, s, err, server, teamA)
		})
	}
}
