package postgres

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// failingMemberCountDB fails the count of the break-glass members of a group
// and sends each other statement as it is.
type failingMemberCountDB struct {
	db.DBTX
}

// QueryRow fails the member count.
func (f failingMemberCountDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if strings.HasPrefix(query, "-- name: CountActiveBreakGlassMembers :") {
		return failingRow{}
	}

	return f.DBTX.QueryRow(ctx, query, args...)
}

// TestGuardBreakGlassGroupFailsClosedWhenTheGrantReadFails proves that the
// floor guard of a group write does not run the change when it cannot read
// the grants of the group. The guard must return an error that matches
// principal.ErrBreakGlassUnavailable and must not run the change.
func TestGuardBreakGlassGroupFailsClosedWhenTheGrantReadFails(t *testing.T) {
	t.Parallel()

	s := new(Store)
	ran := false

	guarded := s.guardBreakGlassGroup(t.Context(), "grp-any", func(serverAuditTx) error {
		ran = true

		return nil
	})

	got := guarded(serverAuditTx{q: db.New(failingDBTX{}), open: auditlock.Open{}})
	if got == nil {
		t.Fatal("guard on unreadable grants = nil, want an error")
	}

	if !errors.Is(got, principal.ErrBreakGlassUnavailable) {
		t.Fatalf("guard on unreadable grants = %v, want an error that matches %v",
			got, principal.ErrBreakGlassUnavailable)
	}

	if ran {
		t.Fatal("the change ran although the grants could not be read: the guard failed open")
	}
}

// TestGuardBreakGlassGroupFailsClosedWhenTheMemberCountFails proves the same
// for the count of the break-glass members: the grants read works, the count
// fails, and the change must not run. Skips without a PostgreSQL database.
func TestGuardBreakGlassGroupFailsClosedWhenTheMemberCountFails(t *testing.T) {
	t.Parallel()

	base := os.Getenv(agentChecksURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL group guard check", agentChecksURL)
	}

	s, err := Open(t.Context(), pgtest.MigratedURL(t, base))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(s.Close)

	ctx := t.Context()
	at := time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)

	group := principal.Group{
		CreatedAt: at, UpdatedAt: at, ID: "grp-fail", Name: "grp-fail", Description: "",
		Source: principal.SourceLocal, MemberCount: 0, ClosedToIdentityProvider: false,
	}
	if createErr := s.CreateGroup(ctx, group, storetest.ServerChange(at, "group:grp-fail")); createErr != nil {
		t.Fatalf("create group: %v", createErr)
	}

	grant := access.Grant{
		ExpiresAt: nil,
		CreatedAt: at, Condition: nil, Object: identity.ServerObject(), ID: "grt-grp-fail",
		Role: access.RoleSiteAdministrator, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectGroup, ID: "grp-fail"},
	}

	err = s.CreateGrant(ctx, grant, namespace.Fence{Namespace: "", FailoverVersion: 0},
		storetest.ServerChange(at, "grant:grt-grp-fail"), nil)
	if err != nil {
		t.Fatalf("create grant: %v", err)
	}

	ran := false

	guarded := s.guardBreakGlassGroup(ctx, "grp-fail", func(serverAuditTx) error {
		ran = true

		return nil
	})

	got := guarded(serverAuditTx{q: db.New(failingMemberCountDB{DBTX: s.pool}), open: auditlock.Open{}})
	if got == nil {
		t.Fatal("guard with a failing member count = nil, want an error")
	}

	if !errors.Is(got, principal.ErrBreakGlassUnavailable) {
		t.Fatalf("guard with a failing member count = %v, want an error that matches %v",
			got, principal.ErrBreakGlassUnavailable)
	}

	if errors.Is(got, pgx.ErrNoRows) {
		t.Fatalf("guard error = %v, want a read error", got)
	}

	if ran {
		t.Fatal("the change ran although the member count failed: the guard failed open")
	}
}
