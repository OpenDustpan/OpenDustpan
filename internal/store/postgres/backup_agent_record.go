package postgres

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/backup"
)

// pgCopyAgentRecordTables holds the COPY columns of the agent record table
// and its sponsors, in the order of backup.Tables: the record before its
// sponsors.
func pgCopyAgentRecordTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: backup.TableAgentRecord,
			columns: []string{
				pgColPrincipalID, "fallback_group_id", "creator_id", pgColCreatedAtMs,
			},
			orderBy: []string{pgColPrincipalID},
		},
		{
			table: backup.TableAgentSponsor,
			columns: []string{
				pgColPrincipalID, "sponsor_id", "added_by", pgColAddedAtMs,
			},
			orderBy: []string{pgColPrincipalID, "sponsor_id"},
		},
	}
}

// Defense in depth: the foreign key between the staged agent_record and the
// staged principals catches a record without its principal at swap, but not
// until the swap. This check stays so that a staged backup that separates
// them is refused before the swap and no row changes.
//
// checkStagedAgentRecords checks the agent records and the sponsors of a
// staged backup: each record names a staged principal of the kind agent,
// each sponsor names a stored record and a staged person (a sponsor that
// the server disabled or deleted after the connect stays valid), each record holds 1 to 5 sponsors, and each staged
// agent principal has its record. A backup that would separate an agent
// from its record or its sponsors makes the backup corrupt, so a restore
// never stores a record that the server would not have made. It returns
// backup.ErrCorrupt.
//
// Defense in depth: the agent store checks the sponsors again when it
// writes them. This check stays so that a bad backup fails the restore and
// does not wait for the next connect.
func checkStagedAgentRecords(ctx context.Context, pool pgQuerier, staging string) error {
	principals := stagingTable(staging, backup.TablePrincipals)
	records := stagingTable(staging, backup.TableAgentRecord)
	sponsors := stagingTable(staging, backup.TableAgentSponsor)

	checks := []struct {
		what  string
		query string
	}{
		{
			what: "agent records without their agent principal",
			query: "SELECT COUNT(*) FROM " + records + " AS r LEFT JOIN " + principals +
				" AS p ON p.id = r.principal_id WHERE p.id IS NULL OR p.kind <> 'agent'" +
				" OR r.creator_id NOT IN (SELECT id FROM " + principals + ")",
		},
		{
			what: "agent sponsors without their record or with an invalid sponsor",
			query: "SELECT COUNT(*) FROM " + sponsors + " AS s LEFT JOIN " + records +
				" AS r ON r.principal_id = s.principal_id WHERE r.principal_id IS NULL" +
				" OR s.sponsor_id NOT IN (SELECT id FROM " + principals + " WHERE kind = 'person')" +
				" OR s.added_by NOT IN (SELECT id FROM " + principals + ")",
		},
		{
			what: "agent records that hold 0 or more than 5 sponsors",
			query: "SELECT COUNT(*) FROM " + records +
				" AS r WHERE (SELECT COUNT(*) FROM " + sponsors +
				" AS s WHERE s.principal_id = r.principal_id) NOT BETWEEN 1 AND 5",
		},
		{
			what: "agent principals without their record",
			query: "SELECT COUNT(*) FROM " + principals + " AS p LEFT JOIN " + records +
				" AS r ON r.principal_id = p.id WHERE p.kind = 'agent' AND r.principal_id IS NULL",
		},
	}

	for _, check := range checks {
		var n int64

		if err := statementOf(check.query).queryRow(ctx, pool).Scan(&n); err != nil {
			return fmt.Errorf("read staged agent records: %w", backup.ErrExportRead)
		}

		if n > 0 {
			return fmt.Errorf("staged backup holds %d %s: %w", n, check.what, backup.ErrCorrupt)
		}
	}

	return nil
}
