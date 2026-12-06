package devstrip_test

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/devstrip"
)

// recordingQuerier keeps the text of each statement that it gets. Each count
// query gets one row with the count 1 and each other query gets no row, so the
// strip reaches each step that it can.
type recordingQuerier struct {
	texts []string
}

func (q *recordingQuerier) Run(_ context.Context, s devstrip.Statement, _ ...any) (int64, error) {
	q.texts = append(q.texts, s.Text())

	return 1, nil
}

//nolint:ireturn // The Querier port returns the Rows interface.
func (q *recordingQuerier) Read(_ context.Context, s devstrip.Statement, _ ...any) (devstrip.Rows, error) {
	q.texts = append(q.texts, s.Text())

	return &countRows{remaining: strings.Count(s.Text(), "COUNT(*)")}, nil
}

// countRows is a cursor of at most one row that sets each count to 1.
type countRows struct {
	remaining int
}

func (r *countRows) Next() bool {
	if r.remaining > 0 {
		r.remaining--

		return true
	}

	return false
}

func (r *countRows) Scan(dest ...any) error {
	for _, d := range dest {
		switch p := d.(type) {
		case *int64:
			*p = 1
		case *string:
			*p = "dev:someone"
		default:
		}
	}

	return nil
}

func (r *countRows) Err() error   { return nil }
func (r *countRows) Close() error { return nil }

// allowedTables returns the closed list of tables that the strip names. A table
// of a statement comes from the code of the package, never from the staged file
// or a request. A new table needs a new line here.
func allowedTables() []string {
	return []string{
		"access_tokens", "agent_record", "agent_sponsor", "forge_account_links", "forge_link_requests",
		"gate_objects", "group_members", "grants", "job_tokens", "local_users", "oidc_providers", "passkeys",
		"person_preferences", "principal_session_generations", "principals", "sessions", "sign_in_providers",
		"sign_in_requests", "temp_admins", "trust_rules",
	}
}

// TestStatementsNameOnlyFixedTables runs the strip against a querier that keeps
// each statement, and checks that each statement has the shape of a statement of
// the strip (no semicolon, no comment, no double quote, no backslash) and names
// only the tables of the closed list.
func TestStatementsNameOnlyFixedTables(t *testing.T) {
	t.Parallel()

	q := &recordingQuerier{texts: nil}

	tablePattern := regexp.MustCompile(`(?:FROM|UPDATE|INTO)\s+([A-Za-z0-9_]+)`)
	shapePattern := regexp.MustCompile(`^[A-Za-z0-9_ \n,.()=<>'*?%|:+\-]+$`)

	dialect := devstrip.Dialect{
		Lower: func(expr string) string { return "lower(" + expr + ")" },
		Left4: func(expr string) string { return "substr(" + expr + ", 1, 4)" },
	}

	// The report of a strip that finds dev data runs every step. The result is
	// not the subject of the test: the texts are.
	if _, err := devstrip.Run(t.Context(), q, dialect); err != nil {
		t.Logf("Run = %v (the texts that it ran are still checked)", err)
	}

	if len(q.texts) < 20 {
		t.Fatalf("the strip ran %d statements, want at least 20", len(q.texts))
	}

	for _, text := range q.texts {
		if !shapePattern.MatchString(text) || strings.Contains(text, "--") || strings.Contains(text, "/*") {
			t.Errorf("statement %q has a character or a comment that no statement of the strip has", text)
		}

		for _, m := range tablePattern.FindAllStringSubmatch(text, -1) {
			if !slices.Contains(allowedTables(), m[1]) {
				t.Errorf("statement %q names the table %q, which is not in the list of the strip", text, m[1])
			}
		}
	}
}
