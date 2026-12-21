package postgres

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/pkg/principal"
)

// TestGroupTrustOfRefusesHalfATrust proves that a stored row with a setter and
// no time, or a time and no setter, gives no trust.
func TestGroupTrustOfRefusesHalfATrust(t *testing.T) {
	t.Parallel()

	null, at := pgtype.Int8{Int64: 0, Valid: false}, pgtype.Int8{Int64: 1_700_000_000_000, Valid: true}

	if got, err := groupTrustOf("", null); err != nil || got.Trusted() {
		t.Fatalf("no trust = %+v, %v, want not trusted", got, err)
	}

	if got, err := groupTrustOf("ann", null); !errors.Is(err, principal.ErrInvalid) || got.Trusted() {
		t.Fatalf("a setter with no time = %+v, %v, want ErrInvalid", got, err)
	}

	if got, err := groupTrustOf("", at); !errors.Is(err, principal.ErrInvalid) || got.Trusted() {
		t.Fatalf("a time with no setter = %+v, %v, want ErrInvalid", got, err)
	}

	got, err := groupTrustOf("ann", at)
	if err != nil || got.SetBy() != "ann" || !got.SetAt().Equal(time.UnixMilli(at.Int64)) {
		t.Fatalf("a trust = %+v, %v, want ann at %d", got, err, at.Int64)
	}
}

// TestSchemaRefusesHalfATrust proves that the schema refuses a row with a
// setter and no time, and one with a time and no setter. Remove the check from
// the baseline and the insert passes, so this test fails.
func TestSchemaRefusesHalfATrust(t *testing.T) {
	t.Parallel()

	s := openUnmanagedScansInternalStore(t)

	insert := `INSERT INTO principal_groups
		(id, name, name_key, description, source, created_at_ms, updated_at_ms, trusted_by, trusted_at_ms)
		VALUES ('grp-half', 'half', 'half', '', 'local', 1, 1, `

	for _, values := range []string{`'ann', NULL)`, `'', 2)`} {
		if _, err := s.pool.Exec(t.Context(), insert+values); err == nil {
			t.Fatalf("insert of the trust (%s: got nil, want a check failure", values)
		}
	}

	if _, err := s.pool.Exec(t.Context(), insert+`'ann', 2)`); err != nil {
		t.Fatalf("insert of a whole trust: %v", err)
	}
}
