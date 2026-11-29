package sqlite

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/principal"
)

// workingBreakGlassQueryCase is one case of TestWorkingBreakGlassQuerySchema.
type workingBreakGlassQueryCase struct {
	name     string
	schema   breakGlassSchema
	contains []string
	excludes []string
	wantErr  bool
}

// TestWorkingBreakGlassQuerySchema proves that the count query names only the
// schema that it is given, and that a schema it does not know is unavailable.
func TestWorkingBreakGlassQuerySchema(t *testing.T) {
	t.Parallel()

	for _, tc := range []workingBreakGlassQueryCase{
		{
			name:     "main",
			schema:   breakGlassSchemaMain,
			contains: []string{"main.principals", "main.passkeys"},
			excludes: []string{"live."},
			wantErr:  false,
		},
		{
			name:     "live",
			schema:   breakGlassSchemaLive,
			contains: []string{"live.principals", "live.grants"},
			excludes: []string{"main."},
			wantErr:  false,
		},
		{
			name:     "unknown schema",
			schema:   breakGlassSchema("temp"),
			contains: nil,
			excludes: nil,
			wantErr:  true,
		},
		{
			name:     "empty schema",
			schema:   breakGlassSchema(""),
			contains: nil,
			excludes: nil,
			wantErr:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			query, err := workingBreakGlassQuery(tc.schema)
			checkWorkingBreakGlassQuery(t, tc, query, err)
		})
	}
}

// TestBreakGlassNamespaceScopesRefusesUnknownSchema proves that the namespace
// scopes of the restore check fail closed on a schema that they do not know:
// they return ErrBreakGlassUnavailable and no scope, also when the temp schema
// holds a readable principals table with a break-glass person.
func TestBreakGlassNamespaceScopesRefusesUnknownSchema(t *testing.T) {
	t.Parallel()

	for _, schema := range []breakGlassSchema{breakGlassSchema("temp"), breakGlassSchema("")} {
		t.Run(string(schema), func(t *testing.T) {
			t.Parallel()

			checkNamespaceScopesRefuseSchema(t, schema)
		})
	}
}

// checkNamespaceScopesRefuseSchema checks that breakGlassNamespaceScopes
// refuses the schema in a transaction whose temp schema holds a readable
// principals table with one break-glass person of a namespace: a query of
// that schema would succeed, so only the check of the schema can refuse it.
func checkNamespaceScopesRefuseSchema(t *testing.T, schema breakGlassSchema) {
	t.Helper()

	s := openBreakGlassStore(t)

	tx, err := s.conn.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatalf("begin the transaction: %v", err)
	}

	defer func() {
		if rbErr := tx.Rollback(); rbErr != nil {
			t.Errorf("roll back the read transaction: %v", rbErr)
		}
	}()

	_, err = tx.ExecContext(t.Context(), `CREATE TEMP TABLE principals (
  namespace TEXT, break_glass INTEGER, kind TEXT, deleted_at_ms INTEGER)`)
	if err != nil {
		t.Fatalf("create the temp principals table: %v", err)
	}

	_, err = tx.ExecContext(t.Context(),
		`INSERT INTO temp.principals VALUES ('team-temp', 1, 'person', NULL)`)
	if err != nil {
		t.Fatalf("insert the temp break-glass person: %v", err)
	}

	scopes, err := breakGlassNamespaceScopes(t.Context(), tx, schema)
	if !errors.Is(err, principal.ErrBreakGlassUnavailable) {
		t.Fatalf("namespace scopes of the schema %q = %v, %v; want ErrBreakGlassUnavailable",
			schema, scopes, err)
	}

	if len(scopes) != 0 {
		t.Fatalf("namespace scopes of the schema %q = %v, want none", schema, scopes)
	}
}

// checkWorkingBreakGlassQuery checks one result of workingBreakGlassQuery.
func checkWorkingBreakGlassQuery(t *testing.T, tc workingBreakGlassQueryCase, query string, err error) {
	t.Helper()

	if tc.wantErr {
		if !errors.Is(err, principal.ErrBreakGlassUnavailable) {
			t.Fatalf("workingBreakGlassQuery(%q) error = %v, want ErrBreakGlassUnavailable", tc.schema, err)
		}

		if query != "" {
			t.Fatalf("workingBreakGlassQuery(%q) = %q, want no text", tc.schema, query)
		}

		return
	}

	if err != nil {
		t.Fatalf("workingBreakGlassQuery(%q) error = %v, want nil", tc.schema, err)
	}

	for _, want := range tc.contains {
		if !strings.Contains(query, want) {
			t.Errorf("workingBreakGlassQuery(%q) = %q, want it to contain %q", tc.schema, query, want)
		}
	}

	for _, unwanted := range tc.excludes {
		if strings.Contains(query, unwanted) {
			t.Errorf("workingBreakGlassQuery(%q) = %q, want it not to contain %q", tc.schema, query, unwanted)
		}
	}
}
