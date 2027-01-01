package shredcarry

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/runnercarry"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// ErrForeign says that a record of a backup names content that is not its own.
var ErrForeign = errors.New("the record names content of another item or unit")

// ErrReadable says that a record of a backup calls an item redacted whose key
// still works in the backup.
var ErrReadable = errors.New("the backup holds a working key of an item that the record calls redacted")

// ErrTooLong says that a value of a record of a backup is too long.
var ErrTooLong = errors.New("the value is too long")

// unitOwner is the only owner kind of a tombstone that this version knows.
const unitOwner = "unit"

// errRead distinguishes a failed query from an invalid record.
var errRead = errors.New("read staged purges and redactions")

// stagedDatabase separates failures of the query from invalid values in
// a row, including those read when checking sizes and item key ownership.
type stagedDatabase struct {
	runnercarry.Database
}

// Read reports a failed conversion of a staged column as corrupt data.
// Query, iteration and cancellation errors leave the backup unclassified.
func (d stagedDatabase) Read(
	ctx context.Context, text string, row func(scan func(dest ...any) error) error, args ...any,
) error {
	return d.Database.Read(ctx, text, func(scan func(dest ...any) error) error {
		return row(func(dest ...any) error {
			err := scan(dest...)
			if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return err
			}

			return fmt.Errorf("%w: %w", err, backup.ErrCorrupt)
		})
	}, args...)
}

// CheckStaged checks each redaction and each tombstone of schema, which holds
// the rows of a backup before the swap. A backup is untrusted, and these
// records name blobs to delete. It returns the first problem and names the
// record.
//
// A tombstone whose unit the backup does not hold is right: the purge deleted
// the unit. A tombstone of a unit that the backup holds is not.
//
// Defense in depth: the store checks a record before it writes it, and Keep
// drops the targets of a record that names content which the restored data does
// not hold. This check stays so that neither of them has to trust a row of a
// file.
//
// A record with no shred target deletes nothing (see log.acts). So it can name
// content that the backup holds: an earlier restore stopped it.
func CheckStaged(ctx context.Context, db runnercarry.Database, schema string) error {
	for _, check := range []func(context.Context, runnercarry.Database, string) error{
		checkSizes, checkTargets, checkRedactions, checkTombstones,
	} {
		if err := check(ctx, stagedDatabase{Database: db}, schema); err != nil {
			if errors.Is(err, errRead) {
				return shortError{err: err}
			}

			return fmt.Errorf("%w: %w", shortError{err: err}, backup.ErrCorrupt)
		}
	}

	return nil
}

// maxErrorText is the longest text of an error of a check, in bytes. The text
// quotes values of the backup.
const maxErrorText = 400

// shortError cuts the text of err.
type shortError struct{ err error }

func (e shortError) Error() string {
	text := e.err.Error()
	if len(text) <= maxErrorText {
		return text
	}

	return strings.ToValidUTF8(text[:maxErrorText], "") + "... (cut)"
}

func (e shortError) Unwrap() error { return e.err }

// The most bytes of the lists of one record. A log has 65 536 chunks at most, so
// its list of blob keys needs less. A tombstone names one prefix.
const (
	maxBlobKeysSize  = 32 << 20
	maxTombstoneList = 1 << 20
)

// checkSizes refuses a value that is too long, before a check reads it.
func checkSizes(ctx context.Context, db runnercarry.Database, schema string) error {
	limits := []struct {
		table, id, column string
		most              int
	}{
		{table: redactions, id: "id", column: "blob_keys", most: maxBlobKeysSize},
		{table: redactions, id: "id", column: "key_blobs", most: maxBlobKeysSize},
		{table: tombstones, id: "id", column: "item_key_ids", most: maxTombstoneList},
		{table: tombstones, id: "id", column: "prefixes", most: maxTombstoneList},
		{
			table: tombstoneLog().targets, id: tombstoneLog().parent, column: "last_error",
			most: jobstore.MaxShredErrorLength,
		},
	}
	for _, l := range limits {
		text := "SELECT v." + l.id + " FROM " + schema + "." + l.table + " v WHERE OCTET_LENGTH(v." + l.column +
			") > " + strconv.Itoa(l.most) + " ORDER BY v." + l.id + " LIMIT 1"

		ids, err := readIDs(ctx, db, text)
		if err != nil {
			return fmt.Errorf("%w: sizes of %s: %w", errRead, l.table, err)
		}

		if len(ids) > 0 {
			return fmt.Errorf("%s %q of the backup: %s is longer than %d bytes: %w", l.table, ids[0], l.column, l.most,
				ErrTooLong)
		}
	}

	return nil
}

// checkTargets checks each shred target: a name goes to an operator and to the
// store that deletes from it. A redaction target carries the fields of the
// shred operation of historyshredsvc; a tombstone target carries the text of
// its last error.
func checkTargets(ctx context.Context, db runnercarry.Database, schema string) error {
	for _, l := range logs() {
		if l.records == tombstones {
			if err := checkTombstoneTargets(ctx, db, schema, l); err != nil {
				return err
			}

			continue
		}

		if err := checkRedactionTargets(ctx, db, schema, l); err != nil {
			return err
		}
	}

	return nil
}

// checkRedactionTargets checks each shred target of the redactions of schema.
func checkRedactionTargets(ctx context.Context, db runnercarry.Database, schema string, l log) error {
	type row struct {
		jobstore.RedactionTargetRow

		parent, kind string
		known        int64
	}

	var rows []row

	text := "SELECT x." + l.parent + ", CASE WHEN r.id IS NULL THEN 0 ELSE 1 END, x.ordinal, x.kind, x.ref, x.state," +
		" x.done_at_ms, x.attempts, x.last_try_at_ms, x.next_try_at_ms, x.reason, x.failures, x.erased_count," +
		" x.try_id FROM " + schema + "." + l.targets + " x LEFT JOIN " +
		schema + "." + l.records + " r ON r.id = x." + l.parent + " ORDER BY x." + l.parent + ", x.ordinal"

	err := db.Read(ctx, text, func(scan func(dest ...any) error) error {
		var r row

		err := scan(&r.parent, &r.known, &r.Ordinal, &r.kind, &r.Ref, &r.State, &r.DoneAtMs, &r.Attempts,
			&r.LastTryAtMs, &r.NextTryAtMs, &r.Reason, &r.Failures, &r.ErasedCount, &r.TryID)
		if err != nil {
			return err
		}

		rows = append(rows, r)

		return nil
	})
	if err != nil {
		return fmt.Errorf("%w: %s: %w", errRead, l.targets, err)
	}

	for i := range rows {
		r := &rows[i]

		err := jobstore.CheckTargetRow(r.RedactionTargetRow, r.kind)
		if r.known == 0 {
			err = fmt.Errorf("the backup does not hold its record: %w", ErrForeign)
		}

		if err != nil {
			return fmt.Errorf("target %d of %s %q of the backup: %w", r.Ordinal, l.records, r.parent, err)
		}
	}

	return nil
}

// checkTombstoneTargets checks each shred target of the tombstones of schema.
func checkTombstoneTargets(ctx context.Context, db runnercarry.Database, schema string, l log) error {
	type row struct {
		jobstore.TombstoneTargetRow

		parent, kind string
		known        int64
	}

	var rows []row

	text := "SELECT x." + l.parent + ", CASE WHEN r.id IS NULL THEN 0 ELSE 1 END, x.ordinal, x.kind, x.ref, x.state," +
		" x.done_at_ms, x.attempts, x.last_try_at_ms, x.last_error FROM " + schema + "." + l.targets +
		" x LEFT JOIN " + schema + "." + l.records + " r ON r.id = x." + l.parent +
		" ORDER BY x." + l.parent + ", x.ordinal"

	err := db.Read(ctx, text, func(scan func(dest ...any) error) error {
		var r row

		err := scan(&r.parent, &r.known, &r.Ordinal, &r.kind, &r.Ref, &r.State, &r.DoneAtMs, &r.Attempts,
			&r.LastTryAtMs, &r.LastError)
		if err != nil {
			return err
		}

		rows = append(rows, r)

		return nil
	})
	if err != nil {
		return fmt.Errorf("%w: %s: %w", errRead, l.targets, err)
	}

	for i := range rows {
		r := &rows[i]

		err := jobstore.CheckTombstoneTargetRow(r.TombstoneTargetRow, r.kind)
		if r.known == 0 {
			err = fmt.Errorf("the backup does not hold its record: %w", ErrForeign)
		}

		if err != nil {
			return fmt.Errorf("target %d of %s %q of the backup: %w", r.Ordinal, l.records, r.parent, err)
		}
	}

	return nil
}

// stagedRedaction is one redaction of a backup. acts is not 0 when it has a
// shred target.
type stagedRedaction struct {
	jobstore.RedactionRow

	namespaceID string
	acts        int64
}

func checkRedactions(ctx context.Context, db runnercarry.Database, schema string) error {
	var rows []stagedRedaction

	text := "SELECT CASE WHEN " + redactionLog().acts(schema, "r") +
		" THEN 1 ELSE 0 END, r.id, r.namespace_id, COALESCE(n.name, 'unknown'), r.tool, r.unit_id, r.kind, r.item_id, r.cause," +
		" r.reason, r.actor_subject, r.actor_token_id, r.actor_job_id, r.item_key_id, r.audit_hash, r.blob_keys," +
		" r.key_blobs, r.redacted_at_ms FROM " + schema + ".redactions r LEFT JOIN " + schema +
		".namespaces n ON n.id = r.namespace_id ORDER BY r.id"

	err := db.Read(ctx, text, func(scan func(dest ...any) error) error {
		var r stagedRedaction

		err := scan(
			&r.acts,
			&r.ID,
			&r.namespaceID,
			&r.Namespace,
			&r.Tool,
			&r.UnitID,
			&r.Kind,
			&r.ItemID,
			&r.Cause,
			&r.Reason,
			&r.ActorSubject,
			&r.ActorTokenID,
			&r.ActorJobID,
			&r.ItemKeyID,
			&r.AuditHash,
			&r.BlobKeys,
			&r.KeyBlobs,
			&r.RedactedAtMs,
		)
		if err != nil {
			return err
		}

		rows = append(rows, r)

		return nil
	})
	if err != nil {
		return fmt.Errorf("%w: redactions: %w", errRead, err)
	}

	for i := range rows {
		if err := checkRedaction(ctx, db, schema, &rows[i]); err != nil {
			return fmt.Errorf("redaction %q of the backup: %w", rows[i].ID, err)
		}
	}

	return nil
}

func checkRedaction(ctx context.Context, db runnercarry.Database, schema string, row *stagedRedaction) error {
	r, err := jobstore.FromRedactionRow(row.RedactionRow, nil)
	if err != nil {
		return err
	}

	if validErr := r.Validate(); validErr != nil {
		return validErr
	}

	owner, found, err := keyOwner(ctx, db, schema, row.ItemKeyID)
	if err != nil {
		return err
	}

	want := itemKey{
		namespaceID: row.namespaceID, scope: row.UnitID, kind: row.Kind, item: row.ItemID, shredded: owner.shredded,
	}
	if found && owner != want {
		return fmt.Errorf("item key %s: %w", row.ItemKeyID, ErrForeign)
	}

	// The restored data would show the item as readable, and the record would
	// delete its blobs.
	if row.acts != 0 && found && !owner.shredded {
		return fmt.Errorf("item key %s: %w", row.ItemKeyID, ErrReadable)
	}

	prefix, err := blob.NamespacePrefix(namespace.ID(row.namespaceID))
	if err != nil {
		return err
	}

	for _, key := range r.Blobs {
		if !blobOfItem(strings.TrimPrefix(string(key), prefix), r.Item) {
			return fmt.Errorf("blob %q: %w", key, ErrForeign)
		}
	}

	return nil
}

// blobOfItem reports whether key, inside its namespace, is a blob of the item:
// job/<job>/plan/<item>/... or job/<job>/log/<item>/... for a plan or a log
// version, and file-sets/<tool>/<unit ID>/<hash>/<attempt> for a file set.
// No code redacts an item of another kind, so no other key is right.
func blobOfItem(key string, item history.ItemRef) bool {
	const fewest = 5

	parts := strings.Split(key, "/")
	if len(parts) < fewest {
		return false
	}

	switch item.Kind {
	case secret.ItemKindPlan:
		return isJobBlob(parts, "plan", item.Item)
	case secret.ItemKindJobLog:
		return isJobBlob(parts, "log", item.Item)
	case secret.ItemKindFileSet:
		return isFileSetBlob(parts, item)
	case secret.ItemKindState, secret.ItemKindUnstoredState:
		return false
	}

	return false
}

// isJobBlob reports whether parts is a blob of the plan or log item in role.
func isJobBlob(parts []string, role, item string) bool {
	return parts[0] == "job" && parts[2] == role && parts[3] == item
}

// isFileSetBlob reports whether parts is a blob of the file-set item.
func isFileSetBlob(parts []string, item history.ItemRef) bool {
	return parts[0] == "file-sets" && parts[1] == item.Unit.Tool && parts[2] == item.Unit.ID && parts[3] == item.Item
}

func checkTombstones(ctx context.Context, db runnercarry.Database, schema string) error {
	type row struct {
		jobstore.TombstoneRow

		namespaceID, ownerKind string
		held, acts             int64
	}

	var rows []row

	text := "SELECT t.id, t.namespace_id, t.namespace_name, t.owner_kind, t.tool, t.unit_id, t.actor_subject," +
		" t.actor_token_id, t.actor_job_id, t.audit_hash, t.item_key_ids, t.prefixes, t.purged_at_ms," +
		" CASE WHEN EXISTS (SELECT 1 FROM " + schema + ".stacks u WHERE u.id = t.unit_id)" +
		" OR EXISTS (SELECT 1 FROM " + schema + ".workspaces u WHERE u.id = t.unit_id) THEN 1 ELSE 0 END," +
		" CASE WHEN " + tombstoneLog().acts(schema, "t") + " THEN 1 ELSE 0 END" +
		" FROM " + schema + ".tombstones t ORDER BY t.id"

	err := db.Read(ctx, text, func(scan func(dest ...any) error) error {
		var r row

		err := scan(&r.ID, &r.namespaceID, &r.Namespace, &r.ownerKind, &r.Tool, &r.UnitID, &r.ActorSubject,
			&r.ActorTokenID, &r.ActorJobID, &r.AuditHash, &r.ItemKeyIDs, &r.Prefixes, &r.PurgedAtMs, &r.held, &r.acts)
		if err != nil {
			return err
		}

		rows = append(rows, r)

		return nil
	})
	if err != nil {
		return fmt.Errorf("%w: tombstones: %w", errRead, err)
	}

	for i := range rows {
		r := &rows[i]

		switch {
		case r.ownerKind != unitOwner:
			err = fmt.Errorf("%w: unknown owner kind %q", history.ErrInvalidTombstone, r.ownerKind)
		case r.acts != 0 && r.held != 0:
			err = fmt.Errorf("%w: the backup holds the unit %s, which the tombstone says was purged",
				history.ErrInvalidTombstone, r.UnitID)
		default:
			err = checkTombstone(ctx, db, schema, r.TombstoneRow, r.namespaceID)
		}

		if err != nil {
			return fmt.Errorf("tombstone %q of the backup: %w", r.ID, err)
		}
	}

	return nil
}

func checkTombstone(
	ctx context.Context, db runnercarry.Database, schema string, row jobstore.TombstoneRow, namespaceID string,
) error {
	t, err := jobstore.FromTombstoneRow(row, nil)
	if err != nil {
		return err
	}

	prefix, err := jobstore.UnitBlobPrefix(namespace.ID(namespaceID), t.Unit)
	if err != nil {
		return err
	}

	if !slices.Equal(t.Prefixes, []string{prefix}) {
		return fmt.Errorf("blob key prefixes %q: %w", t.Prefixes, ErrForeign)
	}

	for _, key := range t.ItemKeys {
		owner, found, err := keyOwner(ctx, db, schema, string(key))
		if err != nil {
			return err
		}

		if found && (owner.namespaceID != namespaceID || owner.scope != t.Unit.ID) {
			return fmt.Errorf("item key %s: %w", key, ErrForeign)
		}
	}

	return nil
}

// itemKey names the item that an item key belongs to. shredded is true when the
// key does not work any more.
type itemKey struct {
	namespaceID, scope, kind, item string
	shredded                       bool
}

// keyOwner returns the item of the item key id in schema, and false when schema
// does not hold the key.
func keyOwner(ctx context.Context, db runnercarry.Database, schema, id string) (itemKey, bool, error) {
	var (
		owner itemKey
		found bool
		at    int64
	)

	text := "SELECT k.namespace_id, k.scope_id, k.kind, k.item, k.shredded_at_ms FROM " + schema + ".item_keys k WHERE k.id = ?"

	err := db.Read(ctx, text, func(scan func(dest ...any) error) error {
		found = true

		return scan(&owner.namespaceID, &owner.scope, &owner.kind, &owner.item, &at)
	}, id)
	if err != nil {
		return itemKey{}, false, fmt.Errorf("%w: item key %s: %w", errRead, id, err)
	}

	owner.shredded = at != 0

	return owner, found, nil
}
