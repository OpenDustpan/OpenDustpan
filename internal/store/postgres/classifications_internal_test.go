package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/serviceclass/serviceclasstest"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
)

// newClassificationHarness returns the harness of the suite of
// serviceclass.Store.
func newClassificationHarness(t *testing.T) serviceclasstest.Harness {
	t.Helper()

	return classificationHarness(openChangeOrderStore(t))
}

// classificationHarness returns the harness of the suite for the store s.
func classificationHarness(s *Store) serviceclasstest.Harness {
	return serviceclasstest.Harness{
		Store: s, Records: s, SetFacts: s.SetSignInFacts,
		ExecForTest: func(t *testing.T, statement string) {
			t.Helper()

			if err := s.ExecForTest(t.Context(), statement); err != nil {
				t.Fatalf("seed: %v", err)
			}
		},
		CountForTest: func(t *testing.T, query string) int64 {
			t.Helper()

			var n int64
			if err := s.pool.QueryRow(t.Context(), query).Scan(&n); err != nil {
				t.Fatalf("count: %v", err)
			}

			return n
		},
	}
}

// TestClassificationRules runs the suite of the service classification rules.
func TestClassificationRules(t *testing.T) {
	t.Parallel()

	serviceclasstest.RunRules(t, newClassificationHarness)
}

// TestClassificationConformance runs the suite of the external principals.
func TestClassificationConformance(t *testing.T) {
	t.Parallel()

	serviceclasstest.RunClassification(t, newClassificationHarness)
}

// TestClassificationTokens runs the suite of the access tokens of the external
// service principals.
func TestClassificationTokens(t *testing.T) {
	t.Parallel()

	serviceclasstest.RunTokens(t, newClassificationHarness)
}

// TestServicePrincipalNoSession runs the suite of the sessions and the factors of
// the external service principals.
func TestServicePrincipalNoSession(t *testing.T) {
	t.Parallel()

	serviceclasstest.RunNoSession(t, func(t *testing.T) (serviceclasstest.Harness, serviceclasstest.SignInRecords) {
		t.Helper()

		s := openChangeOrderStore(t)

		return classificationHarness(s), s
	})
}

// TestClassificationConstraints sends hostile rows straight to the tables, with
// no check of the server before them.
func TestClassificationConstraints(t *testing.T) {
	t.Parallel()

	s := openChangeOrderStore(t)
	serviceclasstest.SeedTamper(t, classificationHarness(s))

	for _, tc := range serviceclasstest.CheckedTampers() {
		if err := s.ExecForTest(t.Context(), tc.Statement); err == nil {
			t.Errorf("%s: the table took the row", tc.Name)
		}
	}
}

// TestClassificationStatementsRefuse sends the statements that change a kind or
// a classification straight to the database, with no check of the server before
// them. In each state, no statement changes a row.
func TestClassificationStatementsRefuse(t *testing.T) {
	t.Parallel()

	const id = "prn-person"

	ctx := t.Context()
	toService := func(q *db.Queries) (int64, error) {
		return q.MakePrincipalService(ctx, db.MakePrincipalServiceParams{AtMs: 1, ID: id})
	}
	toPerson := func(q *db.Queries) (int64, error) {
		return q.MakePrincipalPerson(ctx, db.MakePrincipalPersonParams{AtMs: 1, ID: id})
	}
	classify := func(q *db.Queries) (int64, error) {
		return q.PutExternalClassification(ctx, db.PutExternalClassificationParams{
			Username: "a", RuleID: "scr-x", AtMs: 1, ClassifiedBy: "x", ID: id,
		})
	}
	updateRule := func(q *db.Queries) (int64, error) {
		rules, err := q.ListServiceClassificationRules(ctx)
		if err != nil {
			return 0, err
		}

		return q.UpdateServiceClassificationRule(ctx, db.UpdateServiceClassificationRuleParams{
			Glob: "x", ExistingPrincipals: "skip", OwnerID: "", UpdatedAtMs: 1, Revision: 3, ID: rules[0].ID,
			StoredRevision: 1,
		})
	}
	setOwner := func(q *db.Queries) (int64, error) {
		return q.SetExternalOwner(ctx, db.SetExternalOwnerParams{OwnerID: "prn-admin", ID: id})
	}
	newRevision := `UPDATE service_classification_rules SET revision = 2`
	person := `UPDATE principals SET kind = 'person' WHERE id = 'prn-person'`
	noRule := `UPDATE external_principals
		SET classification_rule_id = '', classified_at_ms = 0, classified_by = '' WHERE principal_id = 'prn-person'`

	for _, tc := range []struct {
		run   func(q *db.Queries) (int64, error)
		name  string
		seed  []string
		wantN int64
	}{
		{name: "a classified person", run: toService, wantN: 1, seed: []string{person}},
		{name: "a person with no rule", run: toService, wantN: 0, seed: []string{person, noRule}},
		{name: "a service principal", run: toService, wantN: 0, seed: nil},
		{name: "a break-glass account", run: toService, wantN: 0, seed: []string{
			person, `UPDATE principals SET break_glass = (1 = 1) WHERE id = 'prn-person'`,
		}},
		{name: "a temporary administrator", run: toService, wantN: 0, seed: []string{
			person, `INSERT INTO temp_admins (principal_id, subject, expires_at_ms, created_at_ms, created_by, reason)
				VALUES ('prn-person', 'corp:person', 9000000000000, 1, 'host', 'recovery')`,
		}},
		{name: "a deleted person", run: toService, wantN: 0, seed: []string{
			person, `UPDATE principals SET deleted_at_ms = 1 WHERE id = 'prn-person'`,
		}},
		{name: "a principal of the server", run: toService, wantN: 0, seed: []string{
			person, `UPDATE principals SET source = 'builtin' WHERE id = 'prn-person'`,
		}},
		{name: "a person of a namespace", run: toService, wantN: 0, seed: []string{
			person, `UPDATE principals SET namespace_id = 'ns-acme' WHERE id = 'prn-person'`,
		}},
		{name: "back: a classified principal", run: toPerson, wantN: 1, seed: nil},
		{name: "back: a service principal with no rule", run: toPerson, wantN: 0, seed: []string{noRule}},
		{name: "back: a person", run: toPerson, wantN: 0, seed: []string{person}},
		{name: "back: a principal of a namespace", run: toPerson, wantN: 0, seed: []string{
			`UPDATE principals SET namespace_id = 'ns-acme', name = 'person', subject = 'namespace-principal:prn-person'
			 WHERE id = 'prn-person'`,
		}},
		{name: "back: a break-glass account", run: toPerson, wantN: 0, seed: []string{
			`UPDATE principals SET break_glass = (1 = 1) WHERE id = 'prn-person'`,
		}},
		{name: "back: a deleted principal", run: toPerson, wantN: 0, seed: []string{
			`UPDATE principals SET deleted_at_ms = 1 WHERE id = 'prn-person'`,
		}},
		{name: "an update of another revision of a rule", run: updateRule, wantN: 0, seed: []string{newRevision}},
		{name: "an update of the revision of a rule", run: updateRule, wantN: 1, seed: nil},
		{name: "an owner of a person", run: setOwner, wantN: 0, seed: []string{noRule}},
		{name: "a second classification", run: classify, wantN: 0, seed: nil},
		{name: "a first classification", run: classify, wantN: 1, seed: []string{noRule}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openChangeOrderStore(t)
			h := classificationHarness(s)
			serviceclasstest.SeedTamper(t, h)

			for _, statement := range tc.seed {
				h.ExecForTest(t, statement)
			}

			if n, err := tc.run(db.New(s.pool)); err != nil || n != tc.wantN {
				t.Errorf("changed rows = %d, %v; want %d", n, err, tc.wantN)
			}
		})
	}
}

// TestClassificationWritesTakeTheLock holds the lock of the rule writes in
// another transaction. Each write waits for it, also with no rule. A sign-in that
// changes nothing does not wait.
func TestClassificationWritesTakeTheLock(t *testing.T) {
	t.Parallel()

	s := openChangeOrderStore(t)
	serviceclasstest.RunLock(t, classificationHarness(s), func(t *testing.T) func() {
		t.Helper()

		commit, err := s.HoldForTest(context.WithoutCancel(t.Context()), `SELECT pg_advisory_xact_lock(
			hashtextextended(current_setting('search_path') || ':service classification', 0))`)
		if err != nil {
			t.Fatalf("hold the lock: %v", err)
		}

		return func() {
			if commitErr := commit(); commitErr != nil {
				t.Errorf("release the lock: %v", commitErr)
			}
		}
	})
}

// TestClassificationLockNeedsASearchPath proves that takeClassificationLock fails
// on a connection with no search path. The lock has no key there, so the
// statement takes no lock.
func TestClassificationLockNeedsASearchPath(t *testing.T) {
	t.Parallel()

	s := openChangeOrderStore(t)

	err := pgx.BeginFunc(t.Context(), s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), "SELECT set_config('search_path', '', true)"); err != nil {
			return fmt.Errorf("clear the search path: %w", err)
		}

		return takeClassificationLock(t.Context(), db.New(tx))
	})
	if !errors.Is(err, errNoClassificationLock) {
		t.Errorf("lock with no search path = %v, want errNoClassificationLock", err)
	}
}
