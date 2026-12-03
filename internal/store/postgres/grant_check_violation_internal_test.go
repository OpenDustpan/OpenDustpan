package postgres

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
)

// TestCreateGrantRowTranslatesACheckViolation is the hostile table of the
// translation of a CHECK failure. The Go guard of the ID is bypassed: the
// test calls createGrantRow, so the CHECK constraint of grants.id is the only
// layer that refuses the row. The error must be access.ErrInvalid and its text
// must hold no driver message and no part of the ID. The test fails when the
// translation is removed from createGrantRow.
func TestCreateGrantRowTranslatesACheckViolation(t *testing.T) {
	t.Parallel()

	s := stagedGrantStore(t, nil)
	q := db.New(s.pool)

	for _, id := range []string{"", "grt-a:b"} {
		_, err := createGrantRow(t.Context(), q, db.CreateGrantParams{
			ID:            id,
			Subject:       "principal:prn-ci-acme",
			SubjectKind:   "principal",
			SubjectID:     "prn-ci-acme",
			Role:          "viewer",
			Object:        "namespace:acme",
			Target:        "acme",
			ObjectKind:    "namespace",
			Namespace:     "acme",
			Condition:     pgtype.Text{String: "", Valid: false},
			CreatedAtMs:   1_700_000_000_000,
			CreatedBy:     "admin",
			ApprovedReach: "",
		})
		if !errors.Is(err, access.ErrInvalid) {
			t.Fatalf("createGrantRow with the ID %q = %v, want ErrInvalid", id, err)
		}

		for _, banned := range []string{"CHECK", "SQLSTATE", "constraint", "grt-a:b"} {
			if strings.Contains(err.Error(), banned) {
				t.Fatalf("the error holds %q: %q", banned, err.Error())
			}
		}
	}
}

// TestSerializableTxOptions proves that the cover-check writes pin
// SERIALIZABLE, whatever the server default.
func TestSerializableTxOptions(t *testing.T) {
	t.Parallel()

	if got := serializableTxOptions(); got.IsoLevel != pgx.Serializable ||
		got.AccessMode != pgx.ReadWrite || got.DeferrableMode != pgx.NotDeferrable {
		t.Fatalf("serializable options = %+v, want SERIALIZABLE READ WRITE NOT DEFERRABLE", got)
	}
}

// TestWriteConflict proves that a deadlock and a serialization failure
// become access.ErrSerialization, and that another error stays as it is.
func TestWriteConflict(t *testing.T) {
	t.Parallel()

	for _, code := range []string{deadlockDetected, serializationFailure} {
		pgErr := new(pgconn.PgError)
		pgErr.Code = code

		if err := writeConflict(pgErr); !errors.Is(err, access.ErrSerialization) {
			t.Fatalf("writeConflict(%q) = %v, want ErrSerialization", code, err)
		}
	}

	other := io.EOF
	if err := writeConflict(other); !errors.Is(err, other) {
		t.Fatalf("writeConflict(other) = %v, want other", err)
	}
}
