package postgres

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
)

// callerGroupRow returns a caller-grants row of a grant to a group, read
// through the membership of the caller with the source source.
func callerGroupRow(source string) db.CallerGrantsRow {
	return db.CallerGrantsRow{
		ID:          "grt-1",
		Subject:     "group:grp-1",
		SubjectKind: "group",
		SubjectID:   "grp-1",
		Role:        "viewer",
		Object:      "acme",
		Target:      "acme",
		Condition:   pgtype.Text{String: "", Valid: false},
		CreatedAtMs: 1_700_000_000_000,
		CreatedBy:   "al",
		RevokedAtMs: pgtype.Int8{Int64: 0, Valid: false},
		RevokedBy:   "",
		ExpiresAtMs: pgtype.Int8{
			Int64: 0,
			Valid: false,
		},
		MemberAddedAtMs:   1_700_000_000_000,
		MemberRemovedAtMs: pgtype.Int8{Int64: 0, Valid: false},
		MemberID:          "prn-me",
		MemberSubject:     "me",
		MemberSource:      source,
		MemberSourceID:    "",
		MemberSuspended:   0,
		SubjectName:       "ops",
		MemberCount:       1,
	}
}

// TestCallerGrantRowsRefuseUnknownSource sends hostile membership sources
// straight to the row mapping of the caller-grants page and of the export
// page, as if the write path had not checked them.
func TestCallerGrantRowsRefuseUnknownSource(t *testing.T) {
	t.Parallel()

	for _, source := range []string{"", "bogus", "LOCAL", "local\n", " local", "scim\x00", "local,scim"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()

			rows := []db.CallerGrantsRow{callerGroupRow(source)}
			if _, err := callerGrantRows(rows); !errors.Is(err, access.ErrStoredSource) {
				t.Errorf("callerGrantRows(source %q) = %v, want ErrStoredSource", source, err)
			}

			review := []db.ReviewGrantsRow{db.ReviewGrantsRow(callerGroupRow(source))}
			if _, err := reviewRows(review); !errors.Is(err, access.ErrStoredSource) {
				t.Errorf("reviewRows(source %q) = %v, want ErrStoredSource", source, err)
			}
		})
	}
}

// TestCallerGrantRowsMapInPlace checks that a caller-grants row keeps every
// membership field through the mapping in place.
func TestCallerGrantRowsMapInPlace(t *testing.T) {
	t.Parallel()

	row := callerGroupRow("scim")
	row.MemberSourceID = "scim-token-1"
	row.MemberSuspended = 1

	got, err := callerGrantRows([]db.CallerGrantsRow{row})
	if err != nil || len(got) != 1 || got[0].Via == nil {
		t.Fatalf("callerGrantRows = %+v, %v; want one row through a membership", got, err)
	}

	via := got[0].Via
	if via.Source != "scim" || via.SourceID != "scim-token-1" || !via.Suspended || via.PrincipalID != "prn-me" {
		t.Errorf("via = %+v, want source scim, source ID scim-token-1, suspended, principal prn-me", via)
	}

	if got[0].MemberCount == nil || *got[0].MemberCount != 1 {
		t.Errorf("member count = %v, want 1", got[0].MemberCount)
	}
}
