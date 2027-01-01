package storetest

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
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
//   - a control table keeps its rows in both, with only the version floor raised,
//   - the audit chain state is equal in both.
func testRestoreKindsLeaveTheSameData(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	src := newStore(t)
	if _, ok := src.(TableDumper); !ok {
		skipPartialStore(t, src)
		t.Fatal("the store reads no table by name")
	}

	seed := seedBackupStore(t, src)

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

		if _, err := s.StagePortable(t.Context(), sink.read, backup.WantOf(sum), files, StageAs(t, s)); err != nil {
			t.Fatalf("stage the backup: %v", err)
		}

		want := restoredControlRows(t, s)

		ApplyStagedAs(t, s, kind)
		checkRestoredTables(t, s, kind, want)

		dump := dumpTables(t, s, sameInEachKind())
		dump[deliveryTable] = withoutEndTime(t, s, seed.acme.Name, dump[deliveryTable])

		after = append(after, dump)
	}

	for _, table := range sameInEachKind() {
		if !slices.Equal(after[0][table], after[1][table]) {
			t.Errorf("table %s differs between the kinds of restore:\n%s: %q\n%s: %q", table,
				kinds[0].Name, after[0][table], kinds[1].Name, after[1][table])
		}
	}
}

// withoutEndTime returns rows, the dump of the deliveries of s, with a fixed text
// in the place of the time at which the restore ended the seeded delivery. Each
// restore has its own time.
func withoutEndTime(t *testing.T, s RestoreStore, acme namespace.Name, rows []string) []string {
	t.Helper()

	delivery, ok := seededDelivery(t, s, acme)
	if !ok {
		return rows
	}

	if delivery.State != notify.DeliverySkipped || delivery.DeliveredAt.IsZero() {
		t.Fatalf("the restored delivery = %+v, want it skipped, with the time of the restore", delivery)
	}

	at := strconv.FormatInt(delivery.DeliveredAt.UnixMilli(), 10)
	if n := strings.Count(strings.Join(rows, "\n"), at); n != 1 {
		t.Fatalf("the deliveries hold the time of the restore %d times, want 1: %q", n, rows)
	}

	out := make([]string, 0, len(rows))

	for _, row := range rows {
		out = append(out, strings.Replace(row, at, "the time of the restore", 1))
	}

	return out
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

// restoredControlRows builds the expected rows before the swap. The fresh
// target has floor zero and the backup has namespaces at version one. Ask
// the store to render the installation row with the expected floor of two
// in its own dump format, then put the target back at zero for the test.
func restoredControlRows(t *testing.T, s RestoreStore) tableDump {
	t.Helper()

	writer, ok := s.(rawExecer)
	if !ok {
		t.Fatal("the store cannot set the test installation floor")
	}

	before := dumpTables(t, s, backup.ControlTables)
	const raiseFloor = "UPDATE installation SET failover_version_floor = 2 WHERE id = 1"
	if err := writer.ExecForTest(t.Context(), raiseFloor); err != nil {
		t.Fatalf("set the expected installation floor: %v", err)
	}

	want := dumpTables(t, s, []string{backup.TableInstallation})
	const resetFloor = "UPDATE installation SET failover_version_floor = 0 WHERE id = 1"
	if err := writer.ExecForTest(t.Context(), resetFloor); err != nil {
		t.Fatalf("reset the installation floor: %v", err)
	}

	row := want[backup.TableInstallation]
	if len(row) != 1 || slices.Equal(row, before[backup.TableInstallation]) {
		t.Fatal("expected one installation row with a different version floor")
	}

	before[backup.TableInstallation] = row

	return before
}

// checkRestoredTables checks the derived, the emptied and the control tables of
// s after a restore of kind. want holds the expected control tables.
func checkRestoredTables(t *testing.T, s RestoreStore, kind RestoreKind, want tableDump) {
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
		if !slices.Equal(rows, want[table]) {
			t.Errorf("%s: control table %s = %q, want %q",
				kind.Name, table, rows, want[table])
		}
	}
}

// SaveForRestore exports a backup of s and returns the function that restores
// it into s. A test of a service on a real store uses it.
func SaveForRestore(t *testing.T, s PortableRestoreStore) func(t *testing.T, kind RestoreKind) {
	t.Helper()

	sink, sum, files := exportPortable(t, s)

	return func(t *testing.T, kind RestoreKind) {
		t.Helper()

		if _, err := s.StagePortable(t.Context(), sink.read, backup.WantOf(sum), files, StageAs(t, s)); err != nil {
			t.Fatalf("stage portable backup: %v", err)
		}

		ApplyStagedAs(t, s, kind)
	}
}

// partialStore is a store of a test that lacks ports by design, such as the
// store in memory of the tests of this package.
type partialStore interface{ PartialStore() }

// skipPartialStore skips the test when s is a partialStore, and does nothing for
// each other store. The caller fails the test after it, so a real store that
// lacks a port cannot pass a case that it did not run.
func skipPartialStore(t *testing.T, s any) {
	t.Helper()

	if _, ok := s.(partialStore); ok {
		t.Skip("a partial store of a test lacks the port of this case")
	}
}
