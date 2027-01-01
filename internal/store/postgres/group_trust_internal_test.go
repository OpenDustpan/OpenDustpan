package postgres

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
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

// TestGroupWithHalfATrustGivesNoTrust proves the check of the claim read alone,
// as if the schema held a row with a setter and no time: the group is not
// trusted for the identity provider.
func TestGroupWithHalfATrustGivesNoTrust(t *testing.T) {
	t.Parallel()

	s := openUnmanagedScansInternalStore(t)

	for _, stmt := range []string{
		`ALTER TABLE principal_groups DROP CONSTRAINT principal_groups_trust_check`,
		`INSERT INTO principal_groups
		(id, name, name_key, description, source, created_at_ms, updated_at_ms, trusted_by, trusted_at_ms)
		VALUES ('grp-half', 'half', 'half', '', 'local', 1, 1, 'ann', NULL)`,
	} {
		if _, err := s.pool.Exec(t.Context(), stmt); err != nil {
			t.Fatalf("make the damaged row: %v", err)
		}
	}

	tx := claimTx{
		q:     s.queries,
		facts: signinpath.NewFacts(nil, nil),
		srv:   serverAuditTx{q: s.queries, open: auditlock.Open{}},
	}

	info, ok, err := tx.Group(t.Context(), "grp-half")
	if err != nil || !ok {
		t.Fatalf("read the group: found %t, %v", ok, err)
	}

	if info.TrustedBy != "" {
		t.Fatalf("trusted by %q, want no trust", info.TrustedBy)
	}
}

// TestFullSyncReadsOnlyTheExactText proves that the read of a claim sync takes
// only the text "true" as on. A person or another version can store any text.
func TestFullSyncReadsOnlyTheExactText(t *testing.T) {
	t.Parallel()

	s := openUnmanagedScansInternalStore(t)
	tx := claimTx{
		q:     s.queries,
		facts: signinpath.NewFacts(nil, nil),
		srv:   serverAuditTx{q: s.queries, open: auditlock.Open{}},
	}

	for _, value := range []string{"true", "false", "", "TRUE", "1", "true ", "on"} {
		want := value == "true"

		if _, err := s.pool.Exec(t.Context(), `DELETE FROM settings`); err != nil {
			t.Fatalf("clear the row: %v", err)
		}

		_, err := s.pool.Exec(t.Context(), `INSERT INTO settings (scope_id, key, value, updated_at_ms)
			VALUES ($1, 'principal.fullSync', $2, 1)`, serverScopeID, value)
		if err != nil {
			t.Fatalf("store the row %q: %v", value, err)
		}

		if got, err := tx.FullSync(t.Context()); err != nil || got != want {
			t.Fatalf("full sync of the row %q = %t, %v; want %t", value, got, err, want)
		}
	}
}
