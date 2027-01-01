// Package endedrecords holds the table of every kind of record of a backup that
// can end after it, with the rule of a restore for that end. The conformance
// suite of the stores compares the table with the schema, so a migration that
// adds such a record cannot forget the restore.
package endedrecords

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/backup"
)

// ErrDiffers reports that All and the live schema differ: a
// table or a column for an end has no row, or a row names one that the schema
// does not hold.
var ErrDiffers = errors.New("the table of ended records and the schema differ")

// Rule says what a restore does with a record that ended after the backup.
// A backup holds such a record from before its end.
type Rule string

// The rules of Record.
const (
	// EndCarried is a record that ends again: a step of the swap carries the end
	// over. Record.Carry names the step.
	EndCarried Rule = "carried"
	// EndGuide is a record that works again after the restore. The restore guide
	// tells the operator how to end it again.
	EndGuide Rule = "guide"
	// EndEmptied is a record that no backup holds. A restore leaves its table
	// empty.
	EndEmptied Rule = "emptied"
	// EndLive is a record whose live rows stay across the swap.
	EndLive Rule = "live"
	// EndAccess is a record of backup.AccessTables. Only a restore by a holder of
	// server:restore-access takes it from the backup, and it works again then.
	EndAccess Rule = "access"
	// EndBackup is a record that comes back as the backup holds it. It is no
	// credential, it gives nobody access that a person had ended, and it starts
	// nothing that a person had ended. No column of it holds a setting that a
	// person can make stricter or turn off.
	EndBackup Rule = "backup"
	// EndOpen is a known gap: the record works again after a restore, or a limit
	// from after the backup is gone, and no step of the swap changes that. The
	// restore guide can name the record, but a person must find what ended.
	EndOpen Rule = "open"
)

// Step names a step of the swap that carries ends over. One step can serve
// several tables.
type Step string

// The steps that carry ends over. A conformance case proves each step.
const (
	// CarryRunners ends the runners and the join tokens that ended after the
	// backup, and keeps the runner key of the live data.
	CarryRunners Step = "runners"
	// CarryNotifications skips the deliveries that waited in the backup and moves
	// the cursor of the dispatcher.
	CarryNotifications Step = "notifications"
	// CarrySessions ends every console session.
	CarrySessions Step = "sessions"
	// CarryTOTPLocks keeps the live lock and the live disable of the TOTP factor
	// of a person.
	CarryTOTPLocks Step = "totp-locks"
	// CarryIssuerKeys keeps the signing key state of the installation.
	CarryIssuerKeys Step = "issuer-keys"
	// CarryRetractions keeps matching profile revisions retracted.
	CarryRetractions Step = "profile-retractions"
	// CarryShreds applies purges and redactions to restored content.
	CarryShreds Step = "shreds"
	// CarryHolds keeps the end of each hold from the live installation.
	CarryHolds Step = "change-holds"
)

// Steps returns every step that carries ends over.
func Steps() []Step {
	return []Step{
		CarryRunners,
		CarryNotifications,
		CarrySessions,
		CarryTOTPLocks,
		CarryIssuerKeys,
		CarryRetractions,
		CarryShreds,
		CarryHolds,
	}
}

// Record is one kind of record that can end, and its rule.
type Record struct {
	// Table is the table of the record.
	Table string
	// Rule says what a restore does with an end from after the backup.
	Rule Rule
	// Carry is the step of the swap for EndCarried, and empty for each other
	// rule.
	Carry Step
	// Reason says in one sentence why the rule is right, or what is open.
	Reason string
	// Columns are the columns that hold the end, or a setting that a person can
	// make stricter. It is empty when the end is a delete of the row.
	Columns []string
}

// All returns the table of every kind of record that can end, with
// its rule. Each table of Tables has one row or more. The rows of EmptiedTables
// and backup.ControlTables come from these lists, so they cannot disagree with them.
//
// A migration that adds a table to Tables, or a column for an end, needs a row
// here. The store suite reads the schema and fails without it.
func All() []Record {
	return slices.Concat(
		namespaceEndings(), unitEndings(), jobEndings(), secretEndings(), noticeEndings(), accessEndings(),
		listEndings(backup.EmptiedTables, EndEmptied, "A backup leaves the table out and a restore leaves it empty."),
		listEndings(backup.ControlTables, EndLive, "A backup leaves the table out and the live rows stay."),
	)
}

// listEndings returns one row for each table of tables, with no column: the
// rule holds for the table as a whole.
func listEndings(tables []string, rule Rule, reason string) []Record {
	out := make([]Record, 0, len(tables))
	for _, table := range tables {
		out = append(out, ended(table, rule, reason))
	}

	return out
}

// ended returns a row whose end is in columns, or is a delete when columns is
// empty.
func ended(table string, rule Rule, reason string, columns ...string) Record {
	return Record{Table: table, Rule: rule, Carry: "", Reason: reason, Columns: columns}
}

// carried returns a row whose end the step carry carries over.
func carried(table string, carry Step, reason string, columns ...string) Record {
	return Record{Table: table, Rule: EndCarried, Carry: carry, Reason: reason, Columns: columns}
}

// endWords are the words in the name of a column that holds an end.
//
// The check has two limits. It does not see a new end whose name has none of
// these words. It does not see a setting that a person can make stricter, such
// as allow_forced_writes, because no name says that. The author of a migration
// must find these and add them to the row.
func endWords() []string {
	return []string{
		"revoked", "retired", "disabled", "deleted", "used", "consumed", "ended", "shredded", "enabled",
		"suspended", "redacted", "retracted", "draining", "removed", "closed", "ends",
	}
}

// IsEndColumn reports whether the name of column says that it holds an end:
// one of its words is a word for an end, or its last word is "state".
func IsEndColumn(column string) bool {
	words := strings.Split(column, "_")
	if words[len(words)-1] == "state" {
		return true
	}

	return slices.ContainsFunc(words, func(word string) bool { return slices.Contains(endWords(), word) })
}

// Check compares records with the schema. columns holds the live
// columns of each table. It fails with ErrDiffers and names each table of
// Tables with no row, each column for an end with no row, and each row that
// names a table or a column that the schema does not hold.
func Check(records []Record, columns map[string][]string) error {
	covered := make(map[string][]string, len(columns))
	whole := make(map[string]bool, len(columns))

	var problems []error

	for _, r := range records {
		live, ok := columns[r.Table]
		if !ok {
			problems = append(problems, fmt.Errorf("the row of table %q names no table: %w", r.Table, ErrDiffers))
		}

		for _, column := range r.Columns {
			if ok && !slices.Contains(live, column) {
				problems = append(problems,
					fmt.Errorf("the row of table %q names no column %q: %w", r.Table, column, ErrDiffers))
			}
		}

		covered[r.Table] = append(covered[r.Table], r.Columns...)
		whole[r.Table] = whole[r.Table] || r.Rule == EndEmptied || r.Rule == EndLive
	}

	for _, table := range backup.Tables {
		if _, ok := covered[table]; !ok {
			problems = append(problems, fmt.Errorf("table %q has no row: %w", table, ErrDiffers))
		}
	}

	return errors.Join(append(problems, uncoveredColumns(columns, covered, whole)...)...)
}

// uncoveredColumns returns one error for each column for an end that covered
// does not hold. A table in whole needs no column: its rule holds for all rows.
func uncoveredColumns(columns, covered map[string][]string, whole map[string]bool) []error {
	var problems []error

	for table, live := range columns {
		if whole[table] {
			continue
		}

		for _, column := range live {
			if IsEndColumn(column) && !slices.Contains(covered[table], column) {
				problems = append(problems,
					fmt.Errorf("column %q of table %q has no row: %w", column, table, ErrDiffers))
			}
		}
	}

	return problems
}
