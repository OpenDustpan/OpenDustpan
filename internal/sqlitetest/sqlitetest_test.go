package sqlitetest_test

import (
	"database/sql"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	_ "github.com/ncruces/go-sqlite3/driver"

	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
)

// openAndClose opens the store at path, as a test does, and closes it.
func openAndClose(t *testing.T, path string) {
	t.Helper()

	st, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	if err = st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
}

func openFile(t *testing.T, path string) *sql.DB {
	t.Helper()

	conn, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatalf("open file: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close file: %v", closeErr)
		}
	})

	return conn
}

// schemaOf returns the SQL of each object of the schema, and countsOf the
// number of rows of each table.
func schemaOf(t *testing.T, conn *sql.DB) map[string]string {
	t.Helper()

	rows, err := conn.QueryContext(t.Context(), `SELECT type, name, COALESCE(sql, '') FROM sqlite_master`)
	if err != nil {
		t.Fatalf("read schema: %v", err)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			t.Errorf("close rows: %v", closeErr)
		}
	}()

	out := map[string]string{}

	for rows.Next() {
		var kind, name, text string

		if err = rows.Scan(&kind, &name, &text); err != nil {
			t.Fatalf("scan schema: %v", err)
		}

		out[kind+" "+name] = text
	}

	if err = rows.Err(); err != nil {
		t.Fatalf("read schema: %v", err)
	}

	return out
}

func countsOf(t *testing.T, conn *sql.DB, schema map[string]string) map[string]int {
	t.Helper()

	out := map[string]int{}

	for _, key := range slices.Sorted(maps.Keys(schema)) {
		name, isTable := strings.CutPrefix(key, "table ")
		if !isTable {
			continue
		}

		var count int

		query := `SELECT COUNT(*) FROM "` + name + `"`
		if err := conn.QueryRowContext(t.Context(), query).Scan(&count); err != nil {
			t.Fatalf("count rows of %s: %v", name, err)
		}

		out[name] = count
	}

	return out
}

// TestPathGivesTheDatabaseOfAFirstOpen proves that a copy that the store opened
// has the schema and the number of rows of a new database that the store opened.
func TestPathGivesTheDatabaseOfAFirstOpen(t *testing.T) {
	t.Parallel()

	fresh, copied := filepath.Join(t.TempDir(), "fresh.db"), sqlitetest.Path(t)
	openAndClose(t, fresh)
	openAndClose(t, copied)

	freshFile, copiedFile := openFile(t, fresh), openFile(t, copied)

	want, got := schemaOf(t, freshFile), schemaOf(t, copiedFile)
	if len(want) == 0 || !maps.Equal(want, got) {
		t.Fatalf("the copy has %d schema objects, the new database has %d, or their SQL differs", len(got), len(want))
	}

	if wantRows, gotRows := countsOf(t, freshFile, want), countsOf(t, copiedFile, got); !maps.Equal(wantRows, gotRows) {
		t.Fatalf("rows of the copy = %v, want %v", gotRows, wantRows)
	}
}

// writer is a Runner that writes to a file of the template directory, or to
// none if name is empty.
type writer struct {
	name string
	code int
}

func (w writer) Run() int {
	if w.name == "" {
		return w.code
	}

	root, err := os.OpenRoot(os.Getenv(sqlitetest.TemplateEnv))
	if err != nil {
		return -1
	}

	// A test that removes the file first gets past its read-only mode.
	err = errors.Join(root.Remove(w.name), root.WriteFile(w.name, []byte("changed"), 0o600), root.Close())
	if err != nil {
		return -1
	}

	return w.code
}

// TestMainFailsAfterAChangeOfTheTemplate proves that a run fails if a test
// changed the template, and that Main keeps the exit code of the tests.
func TestMainFailsAfterAChangeOfTheTemplate(t *testing.T) {
	for _, tc := range []struct {
		name  string
		tests writer
		want  int
	}{
		{name: "tests pass", tests: writer{name: "", code: 0}, want: 0},
		{name: "tests fail", tests: writer{name: "", code: 3}, want: 3},
		{name: "template changed", tests: writer{name: "template.db", code: 0}, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(sqlitetest.TemplateEnv, "")

			if got := (sqlitetest.Main{Tests: tc.tests}).Run(); got != tc.want {
				t.Fatalf("exit code = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestPathGivesSeparateDatabases proves that a write to one copy is not in the
// next copy.
func TestPathGivesSeparateDatabases(t *testing.T) {
	t.Parallel()

	first := openFile(t, sqlitetest.Path(t))
	if _, err := first.ExecContext(t.Context(), `CREATE TABLE only_in_first (id INTEGER)`); err != nil {
		t.Fatalf("write to the first copy: %v", err)
	}

	if _, found := schemaOf(t, openFile(t, sqlitetest.Path(t)))["table only_in_first"]; found {
		t.Fatal("the second copy has the table of the first copy")
	}
}
