package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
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

// QueryRowContext fails the member count.
func (f failingMemberCountDB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if strings.HasPrefix(query, "-- name: CountActiveBreakGlassMembers :") {
		return f.DBTX.QueryRowContext(ctx, "SELECT COUNT(*) FROM no_such_table_for_the_test WHERE ?1 = ?1", args...)
	}

	return f.DBTX.QueryRowContext(ctx, query, args...)
}

// TestGuardBreakGlassGroupFailsClosedWhenTheGrantReadFails proves that the
// floor guard of a group write does not run the change when it cannot read
// the grants of the group. The queries run on a closed database. The error
// matches principal.ErrBreakGlassUnavailable, so a caller can tell a failed
// read from a refusal of the floor.
func TestGuardBreakGlassGroupFailsClosedWhenTheGrantReadFails(t *testing.T) {
	t.Parallel()

	s := openSeededKeepStore(t)

	closed, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	if err := closed.Close(); err != nil {
		t.Fatalf("close database: %v", err)
	}

	ran := false

	guarded := s.guardBreakGlassGroup(t.Context(), "grp-any", func(*db.Queries) error {
		ran = true

		return nil
	})

	got := guarded(db.New(closed))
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
// fails, and the change must not run.
func TestGuardBreakGlassGroupFailsClosedWhenTheMemberCountFails(t *testing.T) {
	t.Parallel()

	s := openSeededKeepStore(t)
	ctx := t.Context()
	at := time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)

	group := principal.Group{
		CreatedAt: at, UpdatedAt: at, ID: "grp-fail", Name: "grp-fail", Description: "",
		Source: principal.SourceLocal, MemberCount: 0, ClosedToIdentityProvider: false,
	}
	if err := s.CreateGroup(ctx, group, storetest.ServerChange(at, "group:grp-fail")); err != nil {
		t.Fatalf("create group: %v", err)
	}

	grant := access.Grant{
		ExpiresAt: nil,
		CreatedAt: at, Condition: nil, Object: identity.ServerObject(), ID: "grt-grp-fail",
		Role: access.RoleSiteAdministrator, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectGroup, ID: "grp-fail"},
	}

	err := s.CreateGrant(ctx, grant, namespace.Fence{Namespace: "", FailoverVersion: 0},
		storetest.ServerChange(at, "grant:grt-grp-fail"), nil)
	if err != nil {
		t.Fatalf("create grant: %v", err)
	}

	ran := false

	guarded := s.guardBreakGlassGroup(ctx, "grp-fail", func(*db.Queries) error {
		ran = true

		return nil
	})

	got := guarded(db.New(failingMemberCountDB{DBTX: s.conn}))
	if got == nil {
		t.Fatal("guard with a failing member count = nil, want an error")
	}

	if !errors.Is(got, principal.ErrBreakGlassUnavailable) {
		t.Fatalf("guard with a failing member count = %v, want an error that matches %v",
			got, principal.ErrBreakGlassUnavailable)
	}

	if ran {
		t.Fatal("the change ran although the member count failed: the guard failed open")
	}
}
