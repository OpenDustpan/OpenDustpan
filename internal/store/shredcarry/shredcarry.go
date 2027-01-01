// Package shredcarry holds the SQL text that a restore swap runs to keep the
// redactions and the purges of the installation. Both dialects use it.
//
// A backup from before a redaction or a purge holds the content of the item or
// of the unit. The records of the data before the swap say that a person
// removed it. So the swap keeps each of these records, and the adapter then
// removes the content from the restored rows again.
//
// A record that only the backup holds stays too. A restore into another
// installation finds no record before the swap, and the records of the backup
// then say what was removed before the backup.
package shredcarry

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/store/runnercarry"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// Schemas are the schemas of the swap, quoted for the dialect. An adapter
// takes them from its own names, never from the backup.
type Schemas struct {
	// Restored holds the rows of the backup, which the swap makes live.
	Restored string
	// Before holds the data before the swap.
	Before string
}

// tombstones is the table of the tombstones.
const (
	tombstones = "tombstones"
	redactions = "redactions"
)

// The columns of the four tables, in the order of the copy. The target columns
// have no parent column. A test of each adapter compares them with the schema,
// because the copy loses a column that they do not name.
const (
	RedactionColumns = "id, namespace_id, tool, unit_id, kind, item_id, cause, reason, actor_subject," +
		" actor_token_id, actor_job_id, item_key_id, audit_hash, blob_keys, key_blobs, redacted_at_ms"
	TombstoneColumns = "id, namespace_id, namespace_name, owner_kind, tool, unit_id, actor_subject, actor_token_id," +
		" actor_job_id, audit_hash, item_key_ids, prefixes, purged_at_ms"
	RedactionTargetColumns = "ordinal, kind, ref, state, done_at_ms, attempts, last_try_at_ms, next_try_at_ms," +
		" reason, failures, erased_count, try_id"
	TombstoneTargetColumns = "ordinal, kind, ref, state, done_at_ms, attempts, last_try_at_ms, last_error"
)

// log is one record table with its table of shred targets.
type log struct {
	records, targets string
	// columns are the columns of records, targetColumns the columns of their
	// shred targets, and parent is the column of targets that names a record.
	columns, targetColumns, parent string
	// keys is the column with the item keys of the record, and keysOf reads it.
	keys   string
	keysOf func(text string) ([]string, error)
	// same compares the subject of the record r with the one of the record b.
	same string
}

// acts returns the condition that the record alias of schema has a shred
// target. This is the one rule for every reader: a record with no target
// deletes nothing and hides nothing. Its content was not removed here, and an
// earlier swap stopped it (see dropForeign). A real purge or redaction always
// stores its targets in its own transaction.
func (l log) acts(schema, alias string) string {
	return "EXISTS (SELECT 1 FROM " + schema + "." + l.targets + " x WHERE x." + l.parent + " = " + alias + ".id)"
}

func redactionLog() log {
	return logs()[0]
}

func tombstoneLog() log {
	return logs()[1]
}

func logs() []log {
	const unit = "b.namespace_id = r.namespace_id AND b.tool = r.tool AND b.unit_id = r.unit_id"

	return []log{
		{
			records: redactions, targets: "redaction_targets", columns: RedactionColumns, parent: "redaction_id",
			targetColumns: RedactionTargetColumns,
			keys:          "item_key_id", keysOf: func(text string) ([]string, error) { return []string{text}, nil },
			same: unit + " AND b.kind = r.kind AND b.item_id = r.item_id",
		},
		{
			records: tombstones, targets: "tombstone_targets", columns: TombstoneColumns, parent: "tombstone_id",
			targetColumns: TombstoneTargetColumns,
			keys:          "item_key_ids", keysOf: decodeKeys,
			same: unit + " AND b.owner_kind = r.owner_kind",
		},
	}
}

func decodeKeys(text string) ([]string, error) {
	var keys []string
	if err := json.Unmarshal([]byte(text), &keys); err != nil {
		return nil, fmt.Errorf("decode the item keys: %w", err)
	}

	return keys, nil
}

// Keep copies each redaction, each tombstone and their shred targets from
// s.Before to s.Restored. The record before the swap wins over a record of the
// backup with the same ID or for the same item or unit: its targets are newer.
//
// The restore can copy the blobs of each record back into the live blob store.
// So the target of that store is pending again for every record. A done target
// of a backup stays done, because the restore writes no blob there.
//
// It returns each record that does nothing and that the caller must name to a
// person, in the order of the IDs. See dropForeign, beatenRecords and earlier.
func Keep(ctx context.Context, db runnercarry.Database, s Schemas) ([]Stopped, error) {
	found, err := keepRecords(ctx, db, s)
	if err != nil {
		return nil, err
	}

	if purgeErr := dropBlobPurges(ctx, db, s); purgeErr != nil {
		return nil, purgeErr
	}

	before, err := earlier(ctx, db, s)
	if err != nil {
		return nil, err
	}

	return stoppedOf(ctx, db, s, stoppedIDs{now: found.now, noTarget: append(found.noTarget, before...)})
}

// stoppedIDs holds the IDs of the records that do nothing. now holds the records
// whose targets this swap deleted, and noTarget the records that had none.
type stoppedIDs struct{ now, noTarget []string }

// dropBlobPurges deletes each blob purge of the backup whose tombstone does not
// act. The retention sweep deletes every blob of a unit with a blob purge, and
// it reads no tombstone. Each real purge stores both in one transaction.
func dropBlobPurges(ctx context.Context, db runnercarry.Database, s Schemas) error {
	err := db.Run(ctx, "DELETE FROM "+s.Restored+".blob_purges WHERE NOT EXISTS (SELECT 1 FROM "+s.Restored+
		".tombstones t WHERE t.namespace_id = blob_purges.namespace_id AND t.tool = blob_purges.tool"+
		" AND t.unit_id = blob_purges.unit_id AND "+tombstoneLog().acts(s.Restored, "t")+")")
	if err != nil {
		return fmt.Errorf("drop the blob purges of the stopped tombstones: %w", err)
	}

	return nil
}

// Stopped is one record that does nothing. Item names what the record is about.
// Its Kind and its Item are empty for the tombstone of a unit. NoTarget is true
// when the record had no shred target before this swap, so the swap did not
// compare it with the content of the installation.
type Stopped struct {
	ID       string
	Item     history.ItemRef
	NoTarget bool
}

// Entry returns the audit entry of the record for the swap of restore at the
// time at.
func (r Stopped) Entry(restore backup.RestoreID, at time.Time) audit.Entry {
	if r.NoTarget {
		return backup.ShredNoTargetEntry(restore, r.ID, r.Item, at)
	}

	return backup.ShredStoppedEntry(restore, r.ID, r.Item, at)
}

// stoppedOf reads what each record of found in s.Restored is about.
func stoppedOf(ctx context.Context, db runnercarry.Database, s Schemas, found stoppedIDs) ([]Stopped, error) {
	text := func(l log, item string) string {
		return "SELECT COALESCE(n.name, r.namespace_id), r.tool, r.unit_id, " + item + " FROM " + s.Restored + "." +
			l.records + " r LEFT JOIN " + s.Restored + ".namespaces n ON n.id = r.namespace_id WHERE r.id = ?"
	}
	texts := []string{text(redactionLog(), "r.kind, r.item_id"), text(tombstoneLog(), "'', ''")}

	ids := slices.Concat(found.now, found.noTarget)
	slices.Sort(ids)
	ids = slices.Compact(ids)

	out := make([]Stopped, 0, len(ids))

	for _, id := range ids {
		for _, text := range texts {
			err := db.Read(ctx, text, func(scan func(dest ...any) error) error {
				var ns, tool, unit, kind, item string
				if err := scan(&ns, &tool, &unit, &kind, &item); err != nil {
					return err
				}

				out = append(out, Stopped{
					ID: id, NoTarget: !slices.Contains(found.now, id),
					Item: history.ItemRef{
						Unit: history.Unit{Namespace: namespace.Name(ns), Tool: tool, ID: unit},
						Kind: secret.ItemKind(kind), Item: item,
					},
				})

				return nil
			}, id)
			if err != nil {
				return nil, fmt.Errorf("read the stopped record %s: %w", id, err)
			}
		}
	}

	return out, nil
}

// keepRecords merges the records and returns the IDs of the records that it
// stopped, and of the records of the backup that had no target already.
func keepRecords(ctx context.Context, db runnercarry.Database, s Schemas) (stoppedIDs, error) {
	var out stoppedIDs

	for _, l := range logs() {
		beaten, err := beatenRecords(ctx, db, s, l)
		if err != nil {
			return stoppedIDs{}, err
		}

		out.noTarget = append(out.noTarget, beaten...)

		old := "SELECT r.id FROM " + s.Restored + "." + l.records + " r WHERE EXISTS (SELECT 1 FROM " + s.Before + "." +
			l.records + " b WHERE b.id = r.id) OR EXISTS (SELECT 1 FROM " + s.Before + "." + l.records + " b WHERE " +
			l.same + ")"

		err = run(
			ctx, db, l,
			"DELETE FROM "+s.Restored+"."+l.targets+" WHERE "+l.parent+" IN ("+old+")",
			"DELETE FROM "+s.Restored+"."+l.records+" WHERE id IN ("+old+")",
		)
		if err != nil {
			return stoppedIDs{}, err
		}

		// Only the records that the backup alone holds are left here.
		foreign, err := dropForeign(ctx, db, s, l)
		if err != nil {
			return stoppedIDs{}, err
		}

		out.now = append(out.now, foreign.now...)
		out.noTarget = append(out.noTarget, foreign.noTarget...)

		err = run(
			ctx,
			db,
			l,
			"INSERT INTO "+s.Restored+"."+l.records+" ("+l.columns+") SELECT "+l.columns+" FROM "+s.Before+"."+l.records,
			"INSERT INTO "+s.Restored+"."+l.targets+" ("+l.parent+", "+l.targetColumns+") SELECT "+
				l.parent+", "+l.targetColumns+" FROM "+s.Before+"."+l.targets,
			"UPDATE "+s.Restored+"."+l.targets+" SET state = 'pending', done_at_ms = 0 WHERE kind = 'live' AND state = 'done'",
		)
		if err != nil {
			return stoppedIDs{}, err
		}
	}

	return out, nil
}

func run(ctx context.Context, db runnercarry.Database, l log, steps ...string) error {
	for _, text := range steps {
		if err := db.Run(ctx, text); err != nil {
			return fmt.Errorf("keep the %s of the installation: %w", l.records, err)
		}
	}

	return nil
}

// beatenRecords returns the IDs of the stopped records of s.Before that win over
// a record of the backup with targets. The record of the backup goes, so its
// content stays.
func beatenRecords(ctx context.Context, db runnercarry.Database, s Schemas, l log) ([]string, error) {
	text := "SELECT DISTINCT b.id FROM " + s.Before + "." + l.records + " b JOIN " + s.Restored + "." + l.records +
		" r ON b.id = r.id OR (" + l.same + ") WHERE NOT " + l.acts(s.Before, "b") + " AND " + l.acts(s.Restored, "r") +
		" ORDER BY b.id"

	ids, err := readIDs(ctx, db, text)
	if err != nil {
		return nil, fmt.Errorf("read the stopped %s of the installation: %w", l.records, err)
	}

	return ids, nil
}

// readIDs returns the first column of the rows of text.
func readIDs(ctx context.Context, db runnercarry.Database, text string) ([]string, error) {
	var ids []string

	err := db.Read(ctx, text, func(scan func(dest ...any) error) error {
		var id string
		if err := scan(&id); err != nil {
			return err
		}

		ids = append(ids, id)

		return nil
	})

	return ids, err
}

// dropForeign deletes the shred targets of each record of s.Restored that names
// content which this installation did not remove, or which the restored data
// does not hold: its namespace or one of its item keys is not there, or
// s.Before holds the unit or a working key of the item. The record stays, and
// nothing acts on it. It returns the IDs of these records, and of each record that
// came with no target.
//
// It runs when s.Restored holds only the records of the backup. They come from
// outside, so no blob of this installation may go on their word alone.
func dropForeign(ctx context.Context, db runnercarry.Database, s Schemas, l log) (stoppedIDs, error) {
	records, err := backupRecords(ctx, db, s, l)
	if err != nil {
		return stoppedIDs{}, err
	}

	var dropped stoppedIDs

	for _, rec := range records {
		if !rec.acts {
			dropped.noTarget = append(dropped.noTarget, rec.id)

			continue
		}

		foreign, err := isForeign(ctx, db, s, l, rec)
		if err != nil {
			return stoppedIDs{}, err
		}

		if !foreign {
			continue
		}

		text := "DELETE FROM " + s.Restored + "." + l.targets + " WHERE " + l.parent + " = ?"
		if err := db.Run(ctx, text, rec.id); err != nil {
			return stoppedIDs{}, fmt.Errorf("drop the shred targets of %s: %w", rec.id, err)
		}

		dropped.now = append(dropped.now, rec.id)
	}

	return dropped, nil
}

// backupRecord is one record that only the backup holds, with the text of its
// item keys. outside is true when the restored data does not hold its
// namespace, or when the data before the swap holds its unit or can read its
// item. acts is false for a record that has no target in the backup.
type backupRecord struct {
	id, keys      string
	outside, acts bool
}

func backupRecords(ctx context.Context, db runnercarry.Database, s Schemas, l log) ([]backupRecord, error) {
	// The unit of the redaction does not count: the item alone names the blobs.
	held := "CASE WHEN (r.namespace_id, r.kind, r.item_id) IN (SELECT k.namespace_id, k.kind, k.item FROM " + s.Before +
		".item_keys k WHERE k.shredded_at_ms = 0) THEN 1 ELSE 0 END"
	if l.records == tombstones {
		held = "CASE WHEN EXISTS (SELECT 1 FROM " + s.Before + ".stacks u WHERE u.id = r.unit_id) OR EXISTS (SELECT 1 FROM " +
			s.Before + ".workspaces u WHERE u.id = r.unit_id) THEN 1 ELSE 0 END"
	}

	text := "SELECT r.id, r." + l.keys + ", CASE WHEN n.id IS NULL THEN 1 ELSE 0 END, " + held +
		", CASE WHEN " + l.acts(s.Restored, "r") + " THEN 1 ELSE 0 END" +
		" FROM " + s.Restored + "." + l.records + " r LEFT JOIN " + s.Restored + ".namespaces n ON n.id = r.namespace_id" +
		" ORDER BY r.id"

	var records []backupRecord

	err := db.Read(ctx, text, func(scan func(dest ...any) error) error {
		var (
			rec                    backupRecord
			noNamespace, has, acts int64
		)

		if err := scan(&rec.id, &rec.keys, &noNamespace, &has, &acts); err != nil {
			return err
		}

		rec.outside, rec.acts = noNamespace != 0 || has != 0, acts != 0
		records = append(records, rec)

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the %s of the backup: %w", l.records, err)
	}

	return records, nil
}

// isForeign reports whether rec names content which the restored data does not
// hold, or which this installation can still read.
func isForeign(ctx context.Context, db runnercarry.Database, s Schemas, l log, rec backupRecord) (bool, error) {
	if rec.outside {
		return true, nil
	}

	keys, err := l.keysOf(rec.keys)
	if err != nil {
		return false, fmt.Errorf("item keys of %s %s: %w", l.records, rec.id, err)
	}

	for _, key := range keys {
		_, found, err := keyOwner(ctx, db, s.Restored, key)
		if err != nil {
			return false, err
		}

		before, works, err := keyOwner(ctx, db, s.Before, key)
		if err != nil {
			return false, err
		}

		if !found || works && !before.shredded {
			return true, nil
		}
	}

	return false, nil
}

// Purged is one restored unit that a tombstone from before the swap names.
type Purged struct {
	Tombstone history.TombstoneID
	Unit      history.Unit
	// Project is the project of a Pulumi stack, and empty for another tool.
	Project string
	// Name is the name of the row. A deleted unit has a name that no client
	// can use.
	Name string
	// Deleted is true when the backup holds the unit as deleted.
	Deleted bool
}

// PurgedUnits returns the restored units that a tombstone of s.Before names. A
// unit matches by its stable ID and by the ID of its namespace. A tombstone
// that does not act is not in the answer.
func PurgedUnits(ctx context.Context, db runnercarry.Database, s Schemas) ([]Purged, error) {
	return unitsOf(ctx, db, s, tombstoneLog().acts(s.Before, "t"))
}

// earlier returns the IDs of the records of s.Before that do not act and that
// name a unit or a readable item of the restored data. An operator who wants
// the content removed must purge or redact it.
func earlier(ctx context.Context, db runnercarry.Database, s Schemas) ([]string, error) {
	units, err := unitsOf(ctx, db, s, "NOT "+tombstoneLog().acts(s.Before, "t"))
	if err != nil {
		return nil, err
	}

	items, err := itemsOf(ctx, db, s, "NOT "+redactionLog().acts(s.Before, "b"))
	if err != nil {
		return nil, err
	}

	ids := make([]string, 0, len(units)+len(items))
	for i := range units {
		ids = append(ids, string(units[i].Tombstone))
	}

	for i := range items {
		ids = append(ids, string(items[i].ID))
	}

	return ids, nil
}

// KeepBlobPurges copies the blob purge of each unit that a tombstone of
// s.Before names. The restored data does not know a unit that was made and
// purged after the backup, so without the copy its blobs would stay for ever.
// It runs after the units are purged again: a unit that the backup holds gets a
// new blob purge there, which wins.
func KeepBlobPurges(ctx context.Context, db runnercarry.Database, s Schemas) error {
	const columns = "tool, unit_id, namespace_id, purged_at_ms"

	err := db.Run(ctx, "INSERT INTO "+s.Restored+".blob_purges ("+columns+") SELECT "+columns+" FROM "+s.Before+
		".blob_purges p WHERE EXISTS (SELECT 1 FROM "+s.Before+".tombstones t WHERE t.namespace_id = p.namespace_id"+
		" AND t.tool = p.tool AND t.unit_id = p.unit_id AND "+tombstoneLog().acts(s.Before, "t")+
		") ON CONFLICT (tool, unit_id) DO NOTHING")
	if err != nil {
		return fmt.Errorf("keep the blob purges of the installation: %w", err)
	}

	return nil
}

// unitsOf returns the restored units that a tombstone t of s.Before with the
// condition rule names.
func unitsOf(ctx context.Context, db runnercarry.Database, s Schemas, rule string) ([]Purged, error) {
	text := func(table, project string) string {
		return "SELECT t.id, n.name, t.tool, t.unit_id, " + project + ", u.name," +
			" CASE WHEN u.deleted_at_ms IS NULL THEN 0 ELSE 1 END" +
			" FROM " + s.Before + ".tombstones t" +
			" JOIN " + s.Restored + ".namespaces n ON n.id = t.namespace_id" +
			" JOIN " + s.Restored + "." + table + " u ON u.id = t.unit_id AND u.namespace = n.name" +
			" WHERE t.owner_kind = 'unit' AND t.tool = ? AND " + rule + " ORDER BY t.id"
	}

	tools := []struct{ tool, text string }{
		{tool: stack.InventoryTool, text: text("stacks", "u.project")},
		{tool: workspace.InventoryTool, text: text("workspaces", "''")},
	}

	var out []Purged

	for _, tool := range tools {
		err := db.Read(ctx, tool.text, func(scan func(dest ...any) error) error {
			var (
				p             Purged
				id, ns        string
				deletedAsInt  int64
				unit, toolKey string
			)

			if err := scan(&id, &ns, &toolKey, &unit, &p.Project, &p.Name, &deletedAsInt); err != nil {
				return err
			}

			p.Tombstone, p.Deleted = history.TombstoneID(id), deletedAsInt != 0
			p.Unit = history.Unit{Namespace: namespace.Name(ns), Tool: toolKey, ID: unit}
			out = append(out, p)

			return nil
		}, tool.tool)
		if err != nil {
			return nil, fmt.Errorf("read the restored units that were purged: %w", err)
		}
	}

	return out, nil
}

// Redacted is one redaction from before the swap whose item the restored rows
// can still read.
type Redacted struct {
	ID        history.RedactionID
	Namespace namespace.Name
}

// RedactedItems returns the redactions of s.Before whose item key works in
// s.Restored. The key decides: without it nobody can read the content. A
// redaction that does not act is not in the answer.
func RedactedItems(ctx context.Context, db runnercarry.Database, s Schemas) ([]Redacted, error) {
	return itemsOf(ctx, db, s, redactionLog().acts(s.Before, "b"))
}

// itemsOf returns the redactions b of s.Before with the condition rule whose
// item key works in s.Restored.
func itemsOf(ctx context.Context, db runnercarry.Database, s Schemas, rule string) ([]Redacted, error) {
	text := "SELECT b.id, n.name FROM " + s.Before + ".redactions b" +
		" JOIN " + s.Restored + ".namespaces n ON n.id = b.namespace_id" +
		" JOIN " + s.Restored + ".item_keys k ON k.namespace_id = b.namespace_id AND k.scope_id = b.unit_id" +
		" AND k.kind = b.kind AND k.item = b.item_id" +
		" WHERE k.shredded_at_ms = 0 AND " + rule + " ORDER BY b.id"

	var out []Redacted

	err := db.Read(ctx, text, func(scan func(dest ...any) error) error {
		var id, ns string

		if err := scan(&id, &ns); err != nil {
			return err
		}

		out = append(out, Redacted{ID: history.RedactionID(id), Namespace: namespace.Name(ns)})

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the restored items that were redacted: %w", err)
	}

	return out, nil
}
