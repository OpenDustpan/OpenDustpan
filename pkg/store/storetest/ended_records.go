package storetest

import (
	"context"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/store/endedrecords"
	"opendustpan.org/opendustpan/pkg/backup"
)

// TableColumner is a RestoreStore capability of the store tests: it reads the
// columns of each table of the schema.
type TableColumner interface {
	// TableColumns returns the names of the columns of table.
	TableColumns(ctx context.Context, table string) ([]string, error)
}

// carryCase is a conformance case that proves one step of the swap that carries
// ends over.
type carryCase struct {
	test func(t *testing.T, newStore RestoreFactory)
	name string
}

// carryCases returns the cases of each step that this suite proves.
func carryCases() map[endedrecords.Step][]carryCase {
	return map[endedrecords.Step][]carryCase{
		endedrecords.CarryRunners: {{
			name: "a restore keeps retired runners, ended join tokens and replaced runner keys ended",
			test: testRestoreKeepsRunnersEnded,
		}},
		endedrecords.CarryRetractions: {{
			name: "a restore keeps the profile revisions retracted that were retracted after the backup",
			test: testRestoreKeepsRevisionsRetracted,
		}},
		endedrecords.CarryNotifications: {
			{name: "a restore ends the notifications that waited", test: testRestoreEndsWaitingNotifications},
			{name: "a restore ends a claimed and a failed delivery", test: testRestoreEndsStartedDeliveries},
		},
		endedrecords.CarrySessions: {
			{
				name: "a restore that replaces the access tables ends every session",
				test: testReplaceRestoreEndsSessions,
			},
			{
				name: "a restore that keeps the access tables ends every session",
				test: testKeepRestoreEndsSessions,
			},
		},
	}
}

// CarriedEnds names the steps proved by RunRestore, RunRestoreShreds,
// RunChangeHoldRestore and RunRestoreIssuerKeys.
func CarriedEnds() []string {
	out := make([]string, 0, len(carryCases()))
	for step := range carryCases() {
		out = append(out, string(step))
	}

	if len(issuerRestoreCases()) > 0 {
		out = append(out, string(endedrecords.CarryIssuerKeys))
	}

	if len(shredRestoreCases()) > 0 {
		out = append(out, string(endedrecords.CarryShreds))
	}

	if len(holdRestoreCases()) > 0 {
		out = append(out, string(endedrecords.CarryHolds))
	}

	slices.Sort(out)

	return out
}

// runEndedRecords runs the case of the schema, the case of a known gap and the
// cases of each step that carries ends over.
func runEndedRecords(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	t.Run("each table and each column for an end has a rule", func(t *testing.T) {
		t.Parallel()
		testEndedRecordsCoverSchema(t, newStore)
	})

	t.Run("a restore turns a disabled and a deleted sweep target on again", func(t *testing.T) {
		t.Parallel()
		testRestoreTurnsSweepTargetsOn(t, newStore)
	})

	for _, tc := range settingGapCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newStore)
		})
	}

	for _, cases := range carryCases() {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tc.test(t, newStore)
			})
		}
	}
}

// testEndedRecordsCoverSchema proves that endedrecords.All names each table
// of a backup and each column of the live schema that holds an end.
func testEndedRecordsCoverSchema(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)

	reader, ok := s.(TableColumner)
	if !ok {
		skipPartialStore(t, s)
		t.Fatal("the store reads no columns by name")
	}

	tables := slices.Concat(backup.Tables, backup.ControlTables, backup.EmptiedTables, backup.DerivedTables())
	columns := make(map[string][]string, len(tables))

	for _, table := range tables {
		live, err := reader.TableColumns(t.Context(), table)
		if err != nil {
			t.Fatalf("read the columns of %s: %v", table, err)
		}

		if len(live) == 0 {
			t.Fatalf("table %s has no column, want its columns", table)
		}

		columns[table] = live
	}

	if err := endedrecords.Check(endedrecords.All(), columns); err != nil {
		t.Fatalf("check the ended records: %v", err)
	}
}
