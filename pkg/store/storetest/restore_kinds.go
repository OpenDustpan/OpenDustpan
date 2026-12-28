package storetest

import (
	"context"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
)

// RestoreKind is one kind of restore.
type RestoreKind struct {
	Name string
	// KeepAccess is true for the restore that keeps the live access tables,
	// which is the default restore.
	KeepAccess bool
}

// RestoreKinds returns each kind of restore. A case of what a restore does to
// the data that is not in the access tables runs for each of them.
func RestoreKinds() []RestoreKind {
	return []RestoreKind{
		{Name: "a restore that keeps the access tables", KeepAccess: true},
		{Name: "a restore that replaces the access tables", KeepAccess: false},
	}
}

// ApplyStagedAs applies the staged backup of s as kind.
func ApplyStagedAs(t *testing.T, s backup.Applier, kind RestoreKind) {
	t.Helper()

	if !kind.KeepAccess {
		if err := s.ApplyStaging(t.Context()); err != nil {
			t.Fatalf("apply the staged backup: %v", err)
		}

		return
	}

	keeper, ok := s.(backup.AccessKeepingApplier)
	if !ok {
		t.Fatal("the store cannot keep the access tables in a restore")
	}

	if _, err := keeper.ApplyStagingKeepingAccess(t.Context()); err != nil {
		t.Fatalf("apply the staged backup and keep the access tables: %v", err)
	}
}

// forEachRestoreKind runs test for each kind of restore.
func forEachRestoreKind(t *testing.T, test func(t *testing.T, kind RestoreKind)) {
	t.Helper()

	for _, kind := range RestoreKinds() {
		t.Run(kind.Name, func(t *testing.T) {
			t.Parallel()
			test(t, kind)
		})
	}
}

// TableDumper is a RestoreStore capability of the store tests: it reads each
// table of the schema, also a table that no port reads.
type TableDumper interface {
	// DumpTable returns the rows of table as text, one string for each row, in
	// the order of the text.
	DumpTable(ctx context.Context, table string) ([]string, error)
}

// auditTables are the tables whose rows differ between the kinds of restore:
// the two swaps write different entries.
func auditTables() []string {
	return []string{"audit_entries"}
}

// testRestoreKindsLeaveTheSameData proves that each kind of restore does every
// step of the swap: it restores one backup into two equal installations, as
// each kind, and compares the tables. The lists of pkg/backup decide what a
// table must hold, and the coverage case fails for a table in no list. So a
// step that one kind skips fails here, also a step of a later table:
//
//   - a table of the backup that is not an access table is equal in both,
//   - a derived table is equal in both and holds rows,
//   - an emptied table is empty in both,
//   - a control table holds the rows from before the swap in both,
//   - the audit chain state is equal in both.
func testRestoreKindsLeaveTheSameData(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	src := newStore(t)
	if _, ok := src.(TableDumper); !ok {
		t.Skip("the store reads no table by name")
	}

	seedBackupStore(t, src)

	from := portableRestoreStores(t, src, newStore(t)).src
	sink, sum, files := exportPortable(t, from)

	kinds := RestoreKinds()
	after := make([]tableDump, 0, len(kinds))

	for _, kind := range kinds {
		s := portableRestoreStores(t, src, newStore(t)).dst

		chain, ok := s.(audit.ChainStore)
		if !ok {
			t.Fatal("the store has no audit chain store")
		}

		saveChainRecord(t, chain, audit.ChainRecord{
			ChangedAt: chainAt(), ChangedBy: "target", State: audit.ChainStateOff, Pending: false,
			EnteredMaintenance: false, MigratingAt: chainAt(), LogReplaced: false,
		})

		if _, err := s.StagePortable(t.Context(), sink.read, sum, files, StageAs(t, s)); err != nil {
			t.Fatalf("stage the backup: %v", err)
		}

		before := dumpTables(t, s, backup.ControlTables)

		ApplyStagedAs(t, s, kind)
		checkRestoredTables(t, s, kind, before)

		after = append(after, dumpTables(t, s, sameInEachKind()))
	}

	for _, table := range sameInEachKind() {
		if !slices.Equal(after[0][table], after[1][table]) {
			t.Errorf("table %s differs between the kinds of restore:\n%s: %q\n%s: %q", table,
				kinds[0].Name, after[0][table], kinds[1].Name, after[1][table])
		}
	}
}

// sameInEachKind lists the tables whose rows do not depend on the kind of the
// restore: the tables of the backup that are not access tables, the derived
// tables and the audit chain state.
func sameInEachKind() []string {
	out := []string{"audit_chain_state"}

	for _, table := range append(backup.TablesCopy(), backup.DerivedTables()...) {
		if !slices.Contains(backup.AccessTables, table) && !slices.Contains(auditTables(), table) {
			out = append(out, table)
		}
	}

	return out
}

// tableDump holds the rows of each table.
type tableDump map[string][]string

// dumpTables reads tables of s.
func dumpTables(t *testing.T, s any, tables []string) tableDump {
	t.Helper()

	dumper, ok := s.(TableDumper)
	if !ok {
		t.Fatal("the store reads no table by name")
	}

	out := make(tableDump, len(tables))

	for _, table := range tables {
		rows, err := dumper.DumpTable(t.Context(), table)
		if err != nil {
			t.Fatalf("read table %s: %v", table, err)
		}

		out[table] = rows
	}

	return out
}

// checkRestoredTables checks the derived, the emptied and the control tables of
// s after a restore of kind. before holds the control tables from before the
// swap.
func checkRestoredTables(t *testing.T, s RestoreStore, kind RestoreKind, before tableDump) {
	t.Helper()

	for table, rows := range dumpTables(t, s, backup.DerivedTables()) {
		if len(rows) == 0 {
			t.Errorf("%s: derived table %s is empty: the restore did not fill it", kind.Name, table)
		}
	}

	for table, rows := range dumpTables(t, s, backup.EmptiedTables) {
		if len(rows) != 0 {
			t.Errorf("%s: emptied table %s = %q, want no row", kind.Name, table, rows)
		}
	}

	for table, rows := range dumpTables(t, s, backup.ControlTables) {
		if !slices.Equal(rows, before[table]) {
			t.Errorf("%s: control table %s = %q, want the rows from before the swap %q",
				kind.Name, table, rows, before[table])
		}
	}
}
