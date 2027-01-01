package postgres

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// hostileGroupTime is the time of the records of the hostile entry tests.
func hostileGroupTime() time.Time {
	return time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)
}

// hostileGroupEntries returns the hostile entries of a group write, each
// with the name of its case.
func hostileGroupEntries() []struct {
	name  string
	entry audit.Entry
} {
	base := func() audit.Entry {
		return storetest.ServerChange(hostileGroupTime(), "group:grp-hostile#member:prn-bg-1")
	}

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

// openHostileGroupStore opens a migrated store with the group grp-hostile and
// two working break-glass members. It skips without a PostgreSQL database.
func openHostileGroupStore(t *testing.T) *Store {
	t.Helper()

	base := os.Getenv(agentChecksURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL hostile group entry check", agentChecksURL)
	}

	s, err := Open(t.Context(), pgtest.MigratedURL(t, base))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(s.Close)

	at := hostileGroupTime()

	seedGroupFloorAdministrator(t, s, at)
	seedGroupFloorGroup(t, s, at, "grp-hostile")
	seedGroupFloorSiteGrant(t, s, at, "grt-hostile", "grp-hostile")
	seedGroupFloorInstallMember(t, s, at, "grp-hostile", "prn-bg-1")
	seedGroupFloorInstallMember(t, s, at, "grp-hostile", "prn-bg-2")

	return s
}

// namespaceEntriesPG counts the entries of the audit scope ns.
func namespaceEntriesPG(t *testing.T, s *Store, ns namespace.Name) int {
	t.Helper()

	listing, err := s.List(t.Context(), ns, audit.Page{Size: 200, Before: 0})
	if err != nil {
		t.Fatalf("list %s entries: %v", ns, err)
	}

	return len(listing.Entries)
}

// removeHostileMember ends the membership of prn-bg-1 in grp-hostile.
func removeHostileMember(t *testing.T, q *db.Queries) error {
	t.Helper()

	_, err := q.RemoveGroupMember(t.Context(), db.RemoveGroupMemberParams{
		RemovedAtMs: nullMillis(codec.Millis(hostileGroupTime())),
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

	if got := countServerAuditEntriesPG(t, s); got != server {
		t.Fatalf("server entries after the hostile entry = %d, want %d", got, server)
	}

	if got := namespaceEntriesPG(t, s, "team-a"); got != teamA {
		t.Fatalf("team-a entries after the hostile entry = %d, want %d", got, teamA)
	}

	requireGroupUnchanged(t, s, "grp-hostile")
}

// TestAppendGroupRefusalRefusesHostileEntries sends hostile entries directly
// to appendGroupRefusal, in a transaction that has already ended a
// membership. Each case returns audit.ErrInvalidEntry, the transaction rolls
// back, and no row and no entry change. Skips without a PostgreSQL database.
func TestAppendGroupRefusalRefusesHostileEntries(t *testing.T) {
	t.Parallel()

	for _, tc := range hostileGroupEntries() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openHostileGroupStore(t)
			server, teamA := countServerAuditEntriesPG(t, s), namespaceEntriesPG(t, s, "team-a")

			err := s.inServerAuditTxHandle(t.Context(), func(_ pgx.Tx, stx serverAuditTx) error {
				if err := removeHostileMember(t, stx.q); err != nil {
					return err
				}

				return appendGroupRefusal(t.Context(), stx, tc.entry)
			})

			requireHostileRefused(t, s, err, server, teamA)
		})
	}
}

// TestInBreakGlassGroupTxRefusesHostileEntries sends hostile entries directly
// to inBreakGlassGroupTx with a write that ends a membership. Each case
// returns audit.ErrInvalidEntry, and no row and no entry change. Skips
// without a PostgreSQL database.
func TestInBreakGlassGroupTxRefusesHostileEntries(t *testing.T) {
	t.Parallel()

	for _, tc := range hostileGroupEntries() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openHostileGroupStore(t)
			server, teamA := countServerAuditEntriesPG(t, s), namespaceEntriesPG(t, s, "team-a")

			err := s.inBreakGlassGroupTx(t.Context(), tc.entry, func(tx serverAuditTx) error {
				t.Error("fn ran for a hostile entry")

				return removeHostileMember(t, tx.q)
			})

			requireHostileRefused(t, s, err, server, teamA)
		})
	}
}
