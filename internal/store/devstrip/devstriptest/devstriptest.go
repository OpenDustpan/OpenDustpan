// Package devstriptest checks the statements that the strip of dev data runs.
// An adapter runs CheckStatements with its own Dialect, so that the SQL
// fragments of that dialect are checked too.
package devstriptest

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

func (q *recordingQuerier) Read(_ context.Context, s devstrip.Statement, _ ...any) (devstrip.Rows, error) {
	q.texts = append(q.texts, s.Text())

	remaining := strings.Count(s.Text(), "COUNT(*)")

	return devstrip.Rows{
		Next: func() bool {
			if remaining > 0 {
				remaining--

				return true
			}

			return false
		},
		Scan: func(dest ...any) error {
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
		},
		Err:   func() error { return nil },
		Close: func() error { return nil },
	}, nil
}

// allowedTables returns the closed list of tables that the strip names. A table
// of a statement comes from the code of the package, never from the staged file
// or a request. A new table needs a new line here.
func allowedTables() []string {
	return []string{
		"access_tokens",
		"agent_record",
		"agent_sponsor",
		"external_principals",
		"forge_account_links",
		"forge_link_requests",
		"gate_objects",
		"group_members",
		"grants",
		"job_tokens",
		"local_users",
		"mfa_totp_factors",
		"oidc_providers",
		"passkeys",
		"person_preferences",
		"preview_exemptions",
		"principal_session_generations",
		"principals",
		"sessions",
		"sign_in_providers",
		"sign_in_requests",
		"temp_admins",
		"trust_rules",
	}
}

// minStatements is the least number of statements that the strip runs.
const minStatements = 20

// CheckStatements runs the strip with dialect against a querier that keeps
// each statement, and checks that each statement has the shape of a statement of
// the strip (no semicolon, no comment, no double quote, no backslash) and names
// only the tables of the closed list.
func CheckStatements(t *testing.T, dialect devstrip.Dialect) {
	t.Helper()

	q := &recordingQuerier{texts: nil}

	tablePattern := regexp.MustCompile(`(?:FROM|UPDATE|INTO)\s+([A-Za-z0-9_]+)`)
	shapePattern := regexp.MustCompile(`^[A-Za-z0-9_ \n,.()=<>'*?%|:+\-]+$`)

	// The report of a strip that finds dev data runs every step. The result is
	// not the subject of the test: the texts are.
	if _, err := devstrip.Run(t.Context(), q, dialect); err != nil {
		t.Logf("Run = %v (the texts that it ran are still checked)", err)
	}

	if len(q.texts) < minStatements {
		t.Fatalf("the strip ran %d statements, want at least %d", len(q.texts), minStatements)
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
