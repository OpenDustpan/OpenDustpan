package postgres

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// classificationTamper is one statement that makes a stored row fail the
// checks of a stored row.
type classificationTamper struct {
	name string
	stmt string
}

// uncheckedTampers are the bad rows that no constraint of the tables refuses.
func uncheckedTampers() []classificationTamper {
	return []classificationTamper{
		{name: "a glob that matches all", stmt: `UPDATE service_classification_rules SET matcher = '{"text":"*"}'`},
		{
			name: "a rule of a namespace with no row",
			stmt: `UPDATE service_classification_rules SET namespace_id = 'nsp-gone' WHERE namespace_id IS NOT NULL`,
		},
		{name: "a rule with no creator", stmt: `UPDATE service_classification_rules SET created_by = ''`},
		{
			name: "an external ID with a space",
			stmt: `UPDATE external_principals SET external_id = 'a b' WHERE external_id <> ''`,
		},
		{
			name: "a source with no kind",
			stmt: `UPDATE external_principals SET external_source = 'corp' WHERE external_id <> ''`,
		},
		{
			name: "an owner that is no ID",
			stmt: `UPDATE external_principals SET owner_id = 'alice' WHERE external_id <> ''`,
		},
		{
			name: "an account of a principal with no row",
			stmt: `UPDATE external_principals SET principal_id = 'prn-gone'`,
		},
		{name: "a classified person", stmt: `UPDATE principals SET kind = 'person' WHERE id = 'prn-ext'`},
		{
			name: "a classified break-glass account",
			stmt: `UPDATE principals SET break_glass = true WHERE id = 'prn-ext'`,
		},
		{
			name: "a rule ID of another form",
			stmt: `UPDATE external_principals SET classification_rule_id = 'x' WHERE classification_rule_id <> ''`,
		},
	}
}

// checkedTampers are the bad rows that a constraint of the tables refuses too.
func checkedTampers() []classificationTamper {
	return []classificationTamper{
		{
			name: "an external ID with no source",
			stmt: `UPDATE external_principals SET external_source = '' WHERE external_id <> ''`,
		},
		{
			name: "an account with no username",
			stmt: `UPDATE external_principals SET external_username = '' WHERE external_id <> ''`,
		},
		{
			name: "a classification with no time",
			stmt: `UPDATE external_principals SET classified_at_ms = 0 WHERE classification_rule_id <> ''`,
		},
		{
			name: "a classification with no actor",
			stmt: `UPDATE external_principals SET classified_by = '' WHERE classification_rule_id <> ''`,
		},
		{name: "a rule with an unknown kind", stmt: `UPDATE service_classification_rules SET kind = 'regex'`},
		{
			name: "a rule with an unknown choice",
			stmt: `UPDATE service_classification_rules SET existing_principals = 'force'`,
		},
		{name: "a rule with revision 0", stmt: `UPDATE service_classification_rules SET revision = 0`},
	}
}

// dropClassificationConstraints returns the statements that remove the
// constraints of the classification columns, as a hostile backup has none.
func dropClassificationConstraints() []string {
	return []string{
		`ALTER TABLE service_classification_rules DROP CONSTRAINT service_classification_rules_namespace_id_fkey`,
		`ALTER TABLE service_classification_rules DROP CONSTRAINT service_classification_rules_kind_check`,
		`ALTER TABLE service_classification_rules
			DROP CONSTRAINT service_classification_rules_existing_principals_check`,
		`ALTER TABLE service_classification_rules DROP CONSTRAINT service_classification_rules_revision_check`,
		`ALTER TABLE external_principals DROP CONSTRAINT external_principals_principal_id_fkey`,
		`ALTER TABLE external_principals DROP CONSTRAINT external_principals_account_check`,
		`ALTER TABLE external_principals DROP CONSTRAINT external_principals_classification_check`,
	}
}

// seedClassifications stores one rule of the installation, one rule of a
// namespace and one classified principal.
func seedClassifications(t *testing.T, s *Store) {
	t.Helper()

	fence, _ := seedStagedTrustNamespace(t, s, "acme")
	acme, err := principal.NamespaceScope("acme")
	if err != nil {
		t.Fatalf("scope: %v", err)
	}

	glob, err := principal.GlobMatcher("svc-*")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}

	at := time.UnixMilli(1_700_000_000_000).UTC()
	server := principal.ClassificationWrite{
		Fence: namespace.Fence{Namespace: "", FailoverVersion: 0}, Entry: stagedTrustEntry(audit.ServerScope),
	}

	writes := map[principal.ClassificationScope]principal.ClassificationWrite{
		principal.InstallationScope(): server,
		acme:                          {Fence: fence, Entry: stagedTrustEntry("acme")},
	}

	for scope := range writes {
		w := writes[scope]

		r, ruleErr := principal.NewClassificationRule(principal.ClassificationRuleFields{
			CreatedAt: at, UpdatedAt: at, Matcher: glob, Scope: scope, ID: principal.NewClassificationRuleID(),
			OwnerID: "", CreatedBy: "ana", Existing: principal.ExistingRefuse, Revision: 1,
		})
		if ruleErr != nil {
			t.Fatalf("rule: %v", ruleErr)
		}

		if _, ruleErr = s.CreateClassificationRule(t.Context(), r, "", w); ruleErr != nil {
			t.Fatalf("create the rule: %v", ruleErr)
		}
	}

	key, err := principal.NewExternalKey("gitlab:gitlab.example.com", "42")
	if err != nil {
		t.Fatalf("key: %v", err)
	}

	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-ext", Subject: "gitlab:42", DisplayName: "",
		Kind: principal.KindPerson, Source: principal.SourceOIDC, Namespace: "", GroupCount: 0, BreakGlass: false,
	}
	a := principal.ExternalAccount{
		Claims: nil, DirectoryGroups: nil, DirectoryUnits: nil, Username: "svc-a", Key: key,
	}

	if _, err = s.CreateExternalPrincipal(t.Context(), p, a, server); err != nil {
		t.Fatalf("create the principal: %v", err)
	}
}

// TestCheckStagedClassifications proves the restore check: the rows that the
// store wrote pass, and each hostile row is refused with backup.ErrCorrupt.
func TestCheckStagedClassifications(t *testing.T) {
	t.Parallel()

	t.Run("rows that the store wrote pass", func(t *testing.T) {
		t.Parallel()

		s := openForSavedViews(t)
		seedClassifications(t, s)

		if err := checkStagedClassifications(t.Context(), s.pool, currentSchema(t, s)); err != nil {
			t.Fatalf("check = %v, want nil", err)
		}
	})

	for _, tc := range append(uncheckedTampers(), checkedTampers()...) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openForSavedViews(t)
			seedClassifications(t, s)
			tamperStagedTrust(t, s, append(dropClassificationConstraints(), tc.stmt))

			err := checkStagedClassifications(
				t.Context(),
				s.pool,
				currentSchema(t, s),
			)
			if !errors.Is(
				err,
				backup.ErrCorrupt,
			) {
				t.Fatalf("check = %v, want ErrCorrupt", err)
			}
		})
	}
}

// TestClassificationConstraints sends hostile rows straight to the tables,
// with no check of the server before them.
func TestClassificationConstraints(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	seedClassifications(t, s)

	for _, tc := range checkedTampers() {
		if _, err := s.pool.Exec(t.Context(), tc.stmt); err == nil {
			t.Errorf("%s: the table took the row", tc.name)
		}
	}
}

// TestClassifyStatementsRefuse sends each classify statement straight to the
// database, with no check of the server before it. A statement changes no
// break-glass account, no deleted principal and no principal without an
// external account.
func TestClassifyStatementsRefuse(t *testing.T) {
	t.Parallel()

	const (
		unclassify = `UPDATE external_principals
			SET classification_rule_id = '', classified_at_ms = 0, classified_by = ''`
		asPerson = `UPDATE principals SET kind = 'person' WHERE id = 'prn-ext'`
	)

	for _, tc := range []struct {
		name  string
		stmt  string
		wantN int64
	}{
		{name: "a live person", stmt: asPerson, wantN: 1},
		{
			name:  "a break-glass account",
			stmt:  `UPDATE principals SET break_glass = true WHERE id = 'prn-ext'`,
			wantN: 0,
		},
		{name: "a deleted principal", stmt: `UPDATE principals SET deleted_at_ms = 1 WHERE id = 'prn-ext'`, wantN: 0},
		{name: "no external account", stmt: `DELETE FROM external_principals`, wantN: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openForSavedViews(t)
			seedClassifications(t, s)

			for _, stmt := range []string{unclassify, asPerson, tc.stmt} {
				if _, err := s.pool.Exec(t.Context(), stmt); err != nil {
					t.Fatalf("prepare: %v", err)
				}
			}

			classifyStraight(t, db.New(s.pool), tc.wantN)
		})
	}
}

// classifyStraight sends both classify statements for the seeded principal and
// wants wantN changed rows of each.
func classifyStraight(t *testing.T, q *db.Queries, wantN int64) {
	t.Helper()

	n, err := q.SetPrincipalClassification(t.Context(), db.SetPrincipalClassificationParams{
		RuleID: "scr-x", AtMs: 1, ClassifiedBy: "ana", ID: "prn-ext",
	})
	if err != nil || n != wantN {
		t.Errorf("classify = %d, %v; want %d rows", n, err, wantN)
	}

	n, err = q.SetExternalPrincipalKind(t.Context(), db.SetExternalPrincipalKindParams{
		Kind: "service", UpdatedAtMs: 1, ID: "prn-ext",
	})
	if err != nil || n != wantN {
		t.Errorf("set the kind = %d, %v; want %d rows", n, err, wantN)
	}
}
