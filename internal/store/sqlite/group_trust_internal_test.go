package sqlite

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestGroupTrustOfRefusesHalfATrust proves that a stored row with a setter and
// no time, or a time and no setter, gives no trust.
func TestGroupTrustOfRefusesHalfATrust(t *testing.T) {
	t.Parallel()

	null, at := sql.NullInt64{Int64: 0, Valid: false}, sql.NullInt64{Int64: 1_700_000_000_000, Valid: true}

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

	s := openInternalTemplated(t)

	insert := `INSERT INTO principal_groups
		(id, name, name_key, description, source, created_at_ms, updated_at_ms, trusted_by, trusted_at_ms)
		VALUES ('grp-half', 'half', 'half', '', 'local', 1, 1, `

	for _, values := range []string{`'ann', NULL)`, `'', 2)`} {
		if err := s.ExecForTest(t.Context(), insert+values); err == nil {
			t.Fatalf("insert of the trust (%s: got nil, want a check failure", values)
		}
	}

	if err := s.ExecForTest(t.Context(), insert+`'ann', 2)`); err != nil {
		t.Fatalf("insert of a whole trust: %v", err)
	}
}

// TestGroupWithHalfATrustGivesNoTrust proves the check of the claim read alone,
// as if the schema held a row with a setter and no time: the group is not
// trusted for the identity provider.
func TestGroupWithHalfATrustGivesNoTrust(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)
	tamperTrustStage(t, s, `INSERT INTO principal_groups
		(id, name, name_key, description, source, created_at_ms, updated_at_ms, trusted_by, trusted_at_ms)
		VALUES ('grp-half', 'half', 'half', '', 'local', 1, 1, 'ann', NULL)`)

	tx := claimTx{q: s.queries, facts: signinpath.NewFacts(nil, nil)}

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

	s := openInternalTemplated(t)
	tx := claimTx{q: s.queries, facts: signinpath.NewFacts(nil, nil)}

	for _, value := range []string{"true", "false", "", "TRUE", "1", "true ", "on"} {
		want := value == "true"

		if err := s.ExecForTest(t.Context(), `DELETE FROM settings`); err != nil {
			t.Fatalf("clear the row: %v", err)
		}

		err := s.ExecForTest(t.Context(), `INSERT INTO settings (scope_id, key, value, updated_at_ms)
			VALUES ('`+serverScopeID+`', 'principal.fullSync', '`+value+`', 1)`)
		if err != nil {
			t.Fatalf("store the row %q: %v", value, err)
		}

		if got, err := tx.FullSync(t.Context()); err != nil || got != want {
			t.Fatalf("full sync of the row %q = %t, %v; want %t", value, got, err, want)
		}
	}
}
