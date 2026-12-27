package dustpan_test

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/session"
)

// databaseRows returns the text of the rows of each table of the database.
func databaseRows(t *testing.T, database *sql.DB) map[string]string {
	t.Helper()

	var names []string

	readRows(t, database, "SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name", func(row []any) {
		names = append(names, fmt.Sprint(row[0]))
	})

	tables := make(map[string]string, len(names))

	for _, name := range names {
		var (
			columns []string
			text    strings.Builder
		)

		readRows(t, database, "SELECT name FROM pragma_table_info('"+name+"')", func(row []any) {
			columns = append(columns, `"`+fmt.Sprint(row[0])+`"`)
		})

		query := "SELECT " + strings.Join(columns, ", ") + ` FROM "` + name + `"`
		readRows(t, database, query, func(row []any) { fmt.Fprintf(&text, "%v\n", row) })

		tables[name] = text.String()
	}

	return tables
}

// readRows calls read with the values of each row of query.
func readRows(t *testing.T, database *sql.DB, query string, read func(row []any)) {
	t.Helper()

	rows, err := database.QueryContext(t.Context(), query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			t.Errorf("close the rows: %v", closeErr)
		}
	}()

	columns, err := rows.Columns()
	if err != nil {
		t.Fatalf("columns: %v", err)
	}

	for rows.Next() {
		values, targets := make([]any, len(columns)), make([]any, len(columns))
		for i := range values {
			targets[i] = &values[i]
		}

		if err := rows.Scan(targets...); err != nil {
			t.Fatalf("scan: %v", err)
		}

		read(values)
	}

	if err := rows.Err(); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// changedTables returns the names of the tables whose rows are not the same.
func changedTables(before, after map[string]string) []string {
	var changed []string

	for _, name := range slices.Sorted(maps.Keys(after)) {
		if before[name] != after[name] {
			changed = append(changed, name)
		}
	}

	return changed
}

// corpIssuer returns the console sign-in of the provider corp at issuer.
func corpIssuer(issuer string) []dustpan.Option {
	provider := oidcProvider("corp")
	provider.Issuer = issuer

	return []dustpan.Option{dustpan.WithPublicURL("https://dustpan.example"), dustpan.WithOIDCProvider(provider)}
}

// TestRefusedComparisonChangesNothing starts an instance whose tokens do not
// agree, with another setting that is wrong too. The refused start may write
// only its denied entry. Before the first comparison existed, the issuer stayed
// and blocked the correct instance, and the chain setting put the installation
// in maintenance mode.
func TestRefusedComparisonChangesNothing(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		wrong   func() []dustpan.Option
		correct func() []dustpan.Option
		name    string
	}{
		{
			name:    "issuer of a sign-in provider",
			wrong:   func() []dustpan.Option { return corpIssuer("https://wrong.example") },
			correct: func() []dustpan.Option { return corpIssuer("https://idp.example") },
		},
		{
			name:    "audit chain off",
			wrong:   func() []dustpan.Option { return []dustpan.Option{dustpan.WithAuditChain(audit.ChainOff)} },
			correct: func() []dustpan.Option { return []dustpan.Option{dustpan.WithAuditChain(audit.ChainOn)} },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkRefusedComparison(t, tc.wrong(), tc.correct())
		})
	}
}

// checkRefusedComparison starts an instance, then one with other tokens and the
// options wrong, and then one with the first tokens and the options correct.
func checkRefusedComparison(t *testing.T, wrong, correct []dustpan.Option) {
	t.Helper()

	st, database := openAgreementDatabase(t)
	blobs := openCheckpointBlobs(t)
	chainOn := []dustpan.Option{dustpan.WithAuditChain(audit.ChainOn)}
	tokens := tokenOptions(t, st, firstAdminToken, secondAdminToken)

	if _, err := startAgreement(t, st, blobs, slices.Concat(chainOn, tokens)...); err != nil {
		t.Fatalf("first start: %v", err)
	}

	before := databaseRows(t, database)
	moved := tokenOptions(t, st, secondAdminToken, firstAdminToken)
	srv, err := startAgreement(t, st, blobs, slices.Concat(chainOn, moved, wrong)...)

	changed := changedTables(before, databaseRows(t, database))
	if !slices.Equal(changed, []string{"audit_entries"}) {
		t.Errorf("the refused start changed the tables %v, want only the audit log", changed)
	}

	requireRefusedStart(t, st, srv, err, "DUSTPAN_ADMIN_TOKEN")

	if _, err = startAgreement(t, st, blobs, slices.Concat(chainOn, tokens, correct)...); err != nil {
		t.Errorf("start of the correct instance: %v", err)
	}

	state, err := st.GetState(t.Context())
	if err != nil || state != maintenance.StateNormal {
		t.Errorf("installation state = %q, %v, want normal", state, err)
	}

	record, err := st.ChainRecord(t.Context())
	if err != nil || record.Pending || record.State != audit.ChainStateOn {
		t.Errorf("chain record = %+v, %v, want the state on and no pending change", record, err)
	}
}

// TestStartRefusedByIssuerLeavesNoRecord starts with a new signing key, a new
// token and a changed issuer, so the last step before the second comparison
// refuses. The key and the token must not stay in the record.
func TestStartRefusedByIssuerLeavesNoRecord(t *testing.T) {
	t.Parallel()

	st := openChainStore(t)
	blobs := openCheckpointBlobs(t)
	unchanged := slices.Concat(
		signingOptions(st, signerOf(t, 1)), tokenOptions(t, st, firstAdminToken), corpIssuer("https://idp.example"),
	)

	if _, err := startAgreement(t, st, blobs, unchanged...); err != nil {
		t.Fatalf("first start: %v", err)
	}

	_, err := startAgreement(t, st, blobs, slices.Concat(
		signingOptions(st, signerOf(t, 2, 1)), tokenOptions(t, st, secondAdminToken),
		corpIssuer("https://other.example"),
	)...)
	if !errors.Is(err, session.ErrIssuerChanged) {
		t.Fatalf("start with a changed issuer = %v, want ErrIssuerChanged", err)
	}

	requireRecordedSeeds(t, st, 1)

	if rows, err := st.ListBootstrapTokens(t.Context()); err != nil || len(rows) != 1 {
		t.Errorf("recorded tokens = %+v, %v, want the first one only", rows, err)
	}

	if _, err := startAgreement(t, st, blobs, unchanged...); err != nil {
		t.Errorf("restart of the unchanged instance: %v", err)
	}
}

// TestRunWithBadCertificateChangesNothing runs a server that cannot load its TLS
// files. It must not record its signing key and its token.
func TestRunWithBadCertificateChangesNothing(t *testing.T) {
	t.Parallel()

	st, database := openAgreementDatabase(t)
	missing := filepath.Join(t.TempDir(), "missing.pem")

	srv, _ := newCheckpointServer(t, st, openCheckpointBlobs(t), slices.Concat(
		signingOptions(st, signerOf(t, 1)), tokenOptions(t, st, firstAdminToken),
		[]dustpan.Option{dustpan.WithTLS(missing, missing)},
	)...)

	before := databaseRows(t, database)

	if err := srv.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "TLS") {
		t.Fatalf("Run with a missing certificate = %v, want an error that names TLS", err)
	}

	if changed := changedTables(before, databaseRows(t, database)); len(changed) != 0 {
		t.Errorf("Run changed the tables %v, want none", changed)
	}

	requireRecordedSeeds(t, st)
}
