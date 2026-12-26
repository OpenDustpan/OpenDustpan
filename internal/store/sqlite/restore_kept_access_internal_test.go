package sqlite

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/keptaccess/keptaccesstest"
	"opendustpan.org/opendustpan/pkg/backup"
)

// TestKeptAccessColumnsMatchTheSchema fails when a kept table or a column of
// one has no decision in the list of the check.
func TestKeptAccessColumnsMatchTheSchema(t *testing.T) {
	t.Parallel()

	s := openSeededKeepStore(t)

	keptaccesstest.Run(t, keptaccesstest.Schema{
		Columns: func(t *testing.T, table string) []string {
			t.Helper()

			return keptPairs(t, s, `SELECT name, '' FROM pragma_table_info(?)`, table, func(name, _ string) string {
				return name
			})
		},
		ForeignKeys: func(t *testing.T, table string) []keptaccesstest.ForeignKey {
			t.Helper()

			return keptPairs(t, s, `SELECT "from", "table" FROM pragma_foreign_key_list(?)`, table,
				func(column, parent string) keptaccesstest.ForeignKey {
					return keptaccesstest.ForeignKey{Column: column, Parent: parent}
				})
		},
	})
}

// keptPairs reads two text columns of query for table, each row through fn.
func keptPairs[T any](t *testing.T, s *Store, query, table string, fn func(a, b string) T) []T {
	t.Helper()

	rows, err := s.conn.QueryContext(t.Context(), query, table)
	if err != nil {
		t.Fatalf("read the schema of %s: %v", table, err)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			t.Errorf("close the schema of %s: %v", table, closeErr)
		}
	}()

	var out []T

	for rows.Next() {
		var a, b string
		if scanErr := rows.Scan(&a, &b); scanErr != nil {
			t.Fatalf("scan the schema of %s: %v", table, scanErr)
		}

		out = append(out, fn(a, b))
	}

	if err := rows.Err(); err != nil {
		t.Fatalf("read the schema of %s: %v", table, err)
	}

	return out
}

// TestKeepAccessRefusesTrustOfAnotherNamespace proves that a kept trust bundle
// and a kept trust rule refuse the swap when the namespace with their name has
// another ID in the backup, and when the backup does not hold it. No foreign
// key covers these names.
func TestKeepAccessRefusesTrustOfAnotherNamespace(t *testing.T) {
	t.Parallel()

	const (
		principalRow = `INSERT INTO principals (id, subject, kind, created_at_ms, updated_at_ms)
VALUES ('prn-ci', 'ci', 'service', 1, 1)`
		bundleRow = `INSERT INTO trust_bundles (id, namespace, active_version, revision, created_at_ms)
VALUES ('tb-1', 'acme', 1, 1, 1)`
		ruleRow = `INSERT INTO trust_rules (id, namespace, name, issuer, audience, key_source, static_keys,
conditions_json, principal_id, created_by, created_at_ms, revision, spiffe_id_pattern)
VALUES ('tr-1', 'acme', 'ci', 'https://issuer.example', 'aud', 'discovery', '', '[]', 'prn-ci', 'ana', 1, 1, '')`
		otherID = `UPDATE namespaces SET id = 'ns-live' WHERE name = 'acme'`
		gone    = `DELETE FROM namespaces WHERE name = 'acme'`
	)

	cases := []struct {
		name  string
		stmts []string
		want  string
	}{
		{name: "bundle, same ID", stmts: []string{bundleRow}, want: ""},
		{name: "rule, same ID", stmts: []string{principalRow, ruleRow}, want: ""},
		{name: "bundle, other ID", stmts: []string{otherID, bundleRow}, want: `the live ID "ns-live"`},
		{name: "rule, other ID", stmts: []string{otherID, principalRow, ruleRow}, want: `the live ID "ns-live"`},
		{name: "bundle, no live namespace", stmts: []string{gone, bundleRow}, want: "has no live ID"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openSeededKeepStore(t)

			mustPrepareLive(t, s, tc.stmts)

			_, err := s.ApplyStagingKeepingAccess(t.Context())

			got := ""
			if errors.Is(err, backup.ErrRestoreAccessMismatch) {
				got = err.Error()
			} else if err != nil {
				t.Fatalf("apply = %v, want nil or ErrRestoreAccessMismatch", err)
			}

			if (got == "") != (tc.want == "") || !strings.Contains(got, tc.want) {
				t.Fatalf("refusal = %q, want %q", got, tc.want)
			}
		})
	}
}

// mustPrepareLive runs stmts on the live data.
func mustPrepareLive(t *testing.T, s *Store, stmts []string) {
	t.Helper()

	for _, stmt := range stmts {
		if _, err := s.conn.ExecContext(t.Context(), stmt); err != nil {
			t.Fatalf("prepare the live data: %v", err)
		}
	}
}
