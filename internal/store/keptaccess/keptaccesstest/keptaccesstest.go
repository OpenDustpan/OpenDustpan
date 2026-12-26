// Package keptaccesstest checks the column list of package keptaccess against
// the schema of a store. Each SQL adapter runs it with the columns that it
// reads from its own database.
package keptaccesstest

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/keptaccess"
)

// ForeignKey is one foreign key of a table: the column and the table that it
// names.
type ForeignKey struct {
	Column string
	Parent string
}

// Schema reads the schema of a migrated store.
type Schema struct {
	// Columns returns the names of the columns of a table.
	Columns func(t *testing.T, table string) []string
	// ForeignKeys returns the foreign keys of a table.
	ForeignKeys func(t *testing.T, table string) []ForeignKey
}

// Run fails when a kept table, or a column of one, is not in
// keptaccess.Columns, when the list names a column that the schema does not
// have, and when the kind of a column does not agree with its foreign key.
func Run(t *testing.T, schema Schema) {
	t.Helper()

	listed := map[string]map[string]keptaccess.Column{}

	for _, c := range keptaccess.Columns() {
		if listed[c.Table] == nil {
			listed[c.Table] = map[string]keptaccess.Column{}
		}

		if _, twice := listed[c.Table][c.Name]; twice {
			t.Errorf("%s.%s is in the list two times", c.Table, c.Name)
		}

		if c.Ref == 0 || c.Why == "" {
			t.Errorf("%s.%s has no kind or no reason", c.Table, c.Name)
		}

		listed[c.Table][c.Name] = c
	}

	keptTables := map[string]bool{}

	for _, table := range keptaccess.KeptTables() {
		keptTables[table] = true
	}

	for table := range listed {
		if !keptTables[table] {
			t.Errorf("the list names %s, which is not a kept table", table)
		}
	}

	for table := range keptTables {
		checkTable(t, schema, table, listed[table], keptTables)
	}
}

// checkTable compares one kept table with its part of the list.
func checkTable(
	t *testing.T, schema Schema, table string, listed map[string]keptaccess.Column, keptTables map[string]bool,
) {
	t.Helper()

	found := map[string]bool{}

	for _, name := range schema.Columns(t, table) {
		found[name] = true

		if _, ok := listed[name]; !ok {
			t.Errorf("the kept column %s.%s is not in keptaccess.Columns: decide how a restore checks it", table, name)
		}
	}

	if len(found) == 0 {
		t.Errorf("the schema has no kept table %s", table)
	}

	for name := range listed {
		if !found[name] {
			t.Errorf("keptaccess.Columns names %s.%s, which the schema does not have", table, name)
		}
	}

	checkForeignKeys(t, schema, table, listed, keptTables)
}

// checkForeignKeys compares the foreign keys of one kept table with the kinds
// of the list.
func checkForeignKeys(
	t *testing.T, schema Schema, table string, listed map[string]keptaccess.Column, keptTables map[string]bool,
) {
	t.Helper()

	for _, key := range schema.ForeignKeys(t, table) {
		ref := listed[key.Column].Ref

		switch {
		case key.Parent == "namespaces":
			if ref != keptaccess.NamespaceID && ref != keptaccess.NamespaceName {
				t.Errorf("%s.%s names a namespace by a foreign key, and the list does not check it", table, key.Column)
			}
		case !keptTables[key.Parent]:
			t.Errorf("%s.%s names the table %s, which a restore does not keep", table, key.Column, key.Parent)
		case ref == keptaccess.NoRef:
			// A key of two columns names the namespace of a kept row too.
			t.Errorf("%s.%s names the kept table %s, and the list says that it names nothing",
				table, key.Column, key.Parent)
		default:
		}
	}
}
