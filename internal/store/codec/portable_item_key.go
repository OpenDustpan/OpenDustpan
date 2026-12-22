package codec

import (
	"context"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// colWrapperID is the column of the wrapper ID in each table of keys.
const colWrapperID = "wrapper_id"

// portableRow is one decoded row of a table file, with the index of each
// column.
type portableRow struct {
	columns map[string]int
	values  []any
}

// value returns the value of column.
func (r portableRow) value(column string) any {
	return r.values[r.columns[column]]
}

// firstPortableRow returns the first row of file, a file of the table name,
// that match accepts, and whether there is one. It reads the file to its end,
// so its descriptor is checked too.
func firstPortableRow(
	ctx context.Context, open backup.PortableOpener, file backup.PortableFile, name string,
	match func(row portableRow) bool,
) (portableRow, bool, error) {
	var none portableRow

	table, ok := portableTableSpec(name)
	if !ok {
		return none, false, fmt.Errorf("portable spec holds no %s table: %w", name, backup.ErrCoverage)
	}

	columns := make(map[string]int, len(table.Columns))
	for i, column := range table.Columns {
		columns[column.Name] = i
	}

	first, found := none, false

	err := backup.ReadPortableTable(ctx, open, file, table, func(values []any) error {
		row := portableRow{columns: columns, values: values}
		if !found && match(row) {
			first, found = portableRow{columns: columns, values: slices.Clone(values)}, true
		}

		return nil
	})
	if err != nil {
		return none, false, fmt.Errorf("read backup data key: %w", err)
	}

	return first, found, nil
}

// PeekPortableItemKey returns the first item key record of wrapperID in the
// item_keys file of a portable backup that is not shredded, and the ID of its
// namespace, without loading any store. The name of the namespace comes from
// the namespaces file. It returns backup.ErrNoDataKey when no row matches,
// and backup.ErrCorrupt for a row that is not valid.
func PeekPortableItemKey(
	ctx context.Context, open backup.PortableOpener, files []backup.PortableFile, wrapperID string,
) (namespace.ID, secret.ItemKey, error) {
	var none secret.ItemKey

	key, found, err := firstRowOf(ctx, open, files, "item_keys", func(row portableRow) bool {
		return row.value(colWrapperID) == wrapperID && row.value("shredded_at_ms") == int64(0)
	})
	if err != nil {
		return "", none, err
	}

	if !found {
		return "", none, fmt.Errorf("item_keys of the backup holds no item key of wrapper %q: %w",
			wrapperID, backup.ErrNoDataKey)
	}

	id := key.value("namespace_id")

	ns, found, err := firstRowOf(ctx, open, files, "namespaces", func(row portableRow) bool {
		return row.value("id") == id
	})
	if err != nil {
		return "", none, err
	}

	if !found {
		return "", none, fmt.Errorf("item key of the backup has no namespace: %w", backup.ErrCorrupt)
	}

	return itemKeyFromPortable(key, ns)
}

// firstRowOf is firstPortableRow for the file of table in files. The list
// comes from the backup: a list with no such file, also an empty one, is
// backup.ErrCorrupt.
func firstRowOf(
	ctx context.Context, open backup.PortableOpener, files []backup.PortableFile, table string,
	match func(row portableRow) bool,
) (portableRow, bool, error) {
	for _, file := range files {
		if file.Table == table {
			return firstPortableRow(ctx, open, file, table, match)
		}
	}

	var none portableRow

	return none, false, fmt.Errorf("the SQL part holds no %s file: %w", table, backup.ErrCorrupt)
}

// itemKeyFromPortable converts one decoded row of item_keys, and the row of
// its namespace, to its record. A value of an unexpected Go type and a record
// that is not valid are a corrupt file.
func itemKeyFromPortable(key, ns portableRow) (namespace.ID, secret.ItemKey, error) {
	var (
		row  ItemKeyRow
		nsID string
	)

	valid := slices.Index([]bool{
		setValue(&nsID, ns.value("id")),
		setValue(&row.Namespace, ns.value("name")),
		setValue(&row.ID, key.value("id")),
		setValue(&row.ScopeID, key.value("scope_id")),
		setValue(&row.Kind, key.value("kind")),
		setValue(&row.Item, key.value("item")),
		setValue(&row.WrapperID, key.value(colWrapperID)),
		setValue(&row.CreatedAtMs, key.value("created_at_ms")),
		setValue(&row.ShreddedAtMs, key.value("shredded_at_ms")),
		setValue(&row.BlobVersion, key.value("blob_version")),
		setValue(&row.BlobSize, key.value("blob_size")),
		setValue(&row.BlobMd5, key.value("blob_md5")),
		setValue(&row.BlobAttempt, key.value("blob_attempt")),
	}, false) < 0
	if !valid {
		return "", secret.ItemKey{}, fmt.Errorf("item key row of the backup is malformed: %w", backup.ErrCorrupt)
	}

	record, err := FromItemKeyRow(row)
	if err != nil {
		return "", secret.ItemKey{}, fmt.Errorf("item key row of the backup: %w: %w", err, backup.ErrCorrupt)
	}

	return namespace.ID(nsID), record, nil
}

// setValue sets field to value and reports whether value has its type.
func setValue[T any](field *T, value any) bool {
	v, ok := value.(T)
	*field = v

	return ok
}
