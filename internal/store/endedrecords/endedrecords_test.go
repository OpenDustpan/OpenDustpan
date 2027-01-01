package endedrecords_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/endedrecords"
	"opendustpan.org/opendustpan/pkg/backup"
)

// endedSchema returns columns that agree with endedrecords.All.
func endedSchema() map[string][]string {
	out := make(map[string][]string)

	for _, table := range slices.Concat(
		backup.Tables, backup.ControlTables, backup.EmptiedTables, backup.DerivedTables(),
	) {
		out[table] = []string{"id"}
	}

	for _, r := range endedrecords.All() {
		out[r.Table] = append(out[r.Table], r.Columns...)
	}

	return out
}

// TestCheckEndedRecords proves that the check fails for each way in which the
// table of ended records and the schema can differ.
func TestCheckEndedRecords(t *testing.T) {
	t.Parallel()

	without := func(table string) []endedrecords.Record {
		return slices.DeleteFunc(endedrecords.All(), func(r endedrecords.Record) bool { return r.Table == table })
	}

	tests := []struct {
		name    string
		columns func(map[string][]string)
		records []endedrecords.Record
		want    []string
	}{
		{name: "the same columns pass", columns: nil, records: endedrecords.All(), want: nil},
		{
			name:    "a new column for an end has no row",
			columns: func(c map[string][]string) { c["runner_pools"] = append(c["runner_pools"], "retired_at_ms") },
			records: endedrecords.All(), want: []string{`"runner_pools"`, `"retired_at_ms"`},
		},
		{
			name:    "a new column for an end of a derived table has no row",
			columns: func(c map[string][]string) { c["unit_state"] = append(c["unit_state"], "deleted_at_ms") },
			records: endedrecords.All(), want: []string{`"unit_state"`, `"deleted_at_ms"`},
		},
		{
			name:    "a new column for an end of an emptied table needs no row",
			columns: func(c map[string][]string) { c["job_tokens"] = append(c["job_tokens"], "revoked_at_ms") },
			records: endedrecords.All(), want: nil,
		},
		{
			name: "a table of a backup has no row", columns: nil, records: without("registry_keys"),
			want: []string{`"registry_keys"`, "no row"},
		},
		{
			name:    "a row names a column that the schema does not hold",
			columns: func(c map[string][]string) { c["runners"] = []string{"id"} },
			records: endedrecords.All(), want: []string{`"runners"`, `"retired_at_ms"`},
		},
		{
			name:    "a row names a table that the schema does not hold",
			columns: func(c map[string][]string) { delete(c, "triggers") },
			records: endedrecords.All(), want: []string{`"triggers"`, "no table"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			columns := endedSchema()
			if tt.columns != nil {
				tt.columns(columns)
			}

			checkDifference(t, endedrecords.Check(tt.records, columns), tt.want)
		})
	}
}

// checkDifference wants ErrDiffers with each text of want in err, or no error
// when want is empty.
func checkDifference(t *testing.T, err error, want []string) {
	t.Helper()

	if len(want) == 0 {
		if err != nil {
			t.Fatalf("Check = %v, want nil", err)
		}

		return
	}

	if !errors.Is(err, endedrecords.ErrDiffers) {
		t.Fatalf("Check = %v, want ErrDiffers", err)
	}

	for _, text := range want {
		if !strings.Contains(err.Error(), text) {
			t.Errorf("Check = %v, want the text %s", err, text)
		}
	}
}

// TestIsEndColumn proves which column names say that a column holds an end.
func TestIsEndColumn(t *testing.T) {
	t.Parallel()

	tests := map[string]bool{
		"revoked_at_ms": true, "retired": true, "used_by": true, "release_state": true, "enabled": true,
		"shredded_at_ms": true, "suspended_at_ms": true, "state": true,
		"removed_at_ms": true, "closed_by_id": true, "ends_at_ms": true, "allow_forced_writes": false,
		"state_changed_at_ms": false, "current_state_version_id": false, "caused_by": false, "statement": false,
		"id": false, "": false,
	}

	for column, want := range tests {
		if got := endedrecords.IsEndColumn(column); got != want {
			t.Errorf("IsEndColumn(%q) = %t, want %t", column, got, want)
		}
	}
}

// TestEndedRecordsAgreeWithTheTableLists proves that each row has a reason, a
// rule that its table list allows, and a step only for the rule "carried".
func TestEndedRecordsAgreeWithTheTableLists(t *testing.T) {
	t.Parallel()

	var carries []endedrecords.Step

	for _, r := range endedrecords.All() {
		if problem := wrongRow(r); problem != "" {
			t.Errorf("table %s has a row with the rule %q and the step %q: %s", r.Table, r.Rule, r.Carry, problem)
		}

		if r.Carry != "" {
			carries = append(carries, r.Carry)
		}
	}

	slices.Sort(carries)

	want := endedrecords.Steps()
	slices.Sort(want)

	if got := slices.Compact(carries); !slices.Equal(got, want) {
		t.Errorf("steps that a row names = %q, want %q", got, want)
	}
}

// wrongRow says what is wrong with r, or "" for a right row.
func wrongRow(r endedrecords.Record) string {
	access := backup.IsAccessTable(r.Table)

	switch {
	case r.Reason == "":
		return "no reason"
	case (r.Rule == endedrecords.EndEmptied) != slices.Contains(backup.EmptiedTables, r.Table):
		return "the rule and EmptiedTables differ"
	case (r.Rule == endedrecords.EndLive) != slices.Contains(backup.ControlTables, r.Table):
		return "the rule and ControlTables differ"
	case r.Rule == endedrecords.EndAccess && !access:
		return "the table is not in AccessTables"
	case access && r.Rule != endedrecords.EndAccess && r.Rule != endedrecords.EndCarried:
		return "the table is in AccessTables"
	case (r.Rule == endedrecords.EndCarried) != (r.Carry != ""):
		return "only the rule carried has a step"
	default:
		return ""
	}
}
