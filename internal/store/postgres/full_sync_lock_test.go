package postgres_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/pkg/principal"
)

// TestAClaimReadsFullSyncAfterItsLock proves the order of the lock and the read
// in one claim sync. The claim starts while full sync is on and waits for the
// lock of the scope @server. The holder of the lock turns full sync off and
// commits. A claim that read the setting before it had the lock adds the
// member.
func TestAClaimReadsFullSyncAfterItsLock(t *testing.T) {
	t.Parallel()

	s, schemaURL := openClaimsStoreAt(t, conformanceInstallTime())
	at := time.Date(2026, time.October, 13, 21, 0, 0, 0, time.UTC)

	person := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-alice", Subject: "alice", DisplayName: "",
		Kind: principal.KindPerson, Source: principal.SourceOIDC, Namespace: "", GroupCount: 0, BreakGlass: false,
	}

	err := s.CreatePrincipal(t.Context(), person, groupClaimsEntry("server:manage-principals", "principal:prn-alice"))
	if err != nil {
		t.Fatalf("create the person: %v", err)
	}

	group := principal.Group{
		CreatedAt: at, UpdatedAt: at, ID: "grp-eng", Name: "eng", Description: "", Source: principal.SourceLocal,
		MemberCount: 0, ClosedToIdentityProvider: false,
	}
	if err := s.CreateGroup(t.Context(), group, groupClaimsEntry("server:manage-groups", "group:grp-eng")); err != nil {
		t.Fatalf("create the group: %v", err)
	}

	groupMapperFixture(s, schemaURL).SetMapping(t, principal.MembershipSourceClaim, "corp", "eng-team", "grp-eng")
	execRawSQL(t, schemaURL, `INSERT INTO settings (scope_id, key, value, updated_at_ms)
VALUES ('@server', 'principal.fullSync', 'true', 1)`)

	tx := holdClaimLock(t, schemaURL)

	protectAll := func(_ context.Context, _ principal.GroupReads, ids []string) (map[string]bool, error) {
		out := make(map[string]bool, len(ids))
		for _, id := range ids {
			out[id] = true
		}

		return out, nil
	}

	type answer struct {
		err error
		res principal.GroupClaimResult
	}

	done := make(chan answer, 1)

	go func() {
		res, claimErr := s.GroupClaimApplier(nil, protectAll, allowCover).ApplyGroupClaims(t.Context(),
			groupClaimsEntry(principal.AuditActionClaimAdd, "principal:prn-alice"), principal.GroupClaims{
				PrincipalID: "prn-alice", Source: principal.MembershipSourceClaim, SourceID: "corp",
				Groups: []string{"eng-team"}, Present: true, SourceCheck: nil,
			})
		done <- answer{res: res, err: claimErr}
	}()

	waitForClaimWaiter(t, tx)

	const turnOff = `UPDATE settings SET value = 'false' WHERE key = 'principal.fullSync'`
	if _, execErr := tx.Exec(t.Context(), turnOff); execErr != nil {
		t.Fatalf("turn full sync off: %v", execErr)
	}

	if commitErr := tx.Commit(t.Context()); commitErr != nil {
		t.Fatalf("commit: %v", commitErr)
	}

	got := <-done
	if got.err != nil || len(got.res.Added) != 0 || !slices.Contains(got.res.Refused, "grp-eng") {
		t.Fatalf("claim = %+v, %v; want grp-eng refused", got.res, got.err)
	}
}

// holdClaimLock starts a transaction on a new connection that holds the lock of
// the scope @server.
func holdClaimLock(t *testing.T, schemaURL string) pgx.Tx {
	t.Helper()

	conn, err := pgx.Connect(t.Context(), schemaURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(context.WithoutCancel(t.Context())); closeErr != nil {
			t.Errorf("close: %v", closeErr)
		}
	})

	// The key of the lock comes from the search path of a store.
	useStorePath(t, conn, schemaURL)

	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	if _, lockErr := tx.Exec(t.Context(), lockServerAuditScopeSQL); lockErr != nil {
		t.Fatalf("take the lock: %v", lockErr)
	}

	return tx
}

// waitForClaimWaiter returns when another connection waits for the lock that tx
// holds. Each round trip is the pause between two asks, so it reads no clock;
// the test timeout ends a wait that never comes.
func waitForClaimWaiter(t *testing.T, tx pgx.Tx) {
	t.Helper()

	const blocked = `SELECT EXISTS (
SELECT 1 FROM pg_stat_activity WHERE pg_backend_pid() = ANY (pg_blocking_pids(pid)))`

	for waits := false; !waits; {
		// The activity view is cached for the life of a transaction: drop the
		// cache, or the first answer stays.
		if _, err := tx.Exec(t.Context(), `SELECT pg_stat_clear_snapshot()`); err != nil {
			t.Fatalf("clear the activity snapshot: %v", err)
		}

		if err := tx.QueryRow(t.Context(), blocked).Scan(&waits); err != nil {
			t.Fatalf("ask for the lock waiters: %v", err)
		}
	}
}
