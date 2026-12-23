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
	var first portableRow

	found := false

	err := eachPortableRow(ctx, open, file, name, func(row portableRow) error {
		if !found && match(row) {
			first, found = portableRow{columns: row.columns, values: slices.Clone(row.values)}, true
		}

		return nil
	})

	return first, found, err
}

// eachPortableRow calls visit for each row of file, a file of the table name.
// The values of a row are valid only during the call.
func eachPortableRow(
	ctx context.Context, open backup.PortableOpener, file backup.PortableFile, name string,
	visit func(row portableRow) error,
) error {
	table, ok := portableTableSpec(name)
	if !ok {
		return fmt.Errorf("portable spec holds no %s table: %w", name, backup.ErrCoverage)
	}

	columns := make(map[string]int, len(table.Columns))
	for i, column := range table.Columns {
		columns[column.Name] = i
	}

	err := backup.ReadPortableTable(ctx, open, file, table, func(values []any) error {
		return visit(portableRow{columns: columns, values: values})
	})
	if err != nil {
		return fmt.Errorf("read backup data key: %w", err)
	}

	return nil
}

// VisitPortableItemKeys calls visit for each item key record of wrapperID in
// the item_keys file of a portable backup that is not shredded, with the ID of
// its namespace, without loading any store. The name of each namespace comes
// from the namespaces file. It returns backup.ErrCorrupt for a list with no
// such file, for a record with no namespace and for a row that is not valid.
func VisitPortableItemKeys(
	ctx context.Context, open backup.PortableOpener, files []backup.PortableFile, wrapperID string,
	visit func(ns namespace.ID, record secret.ItemKey),
) error {
	names := make(map[string]string)

	err := eachRowOf(ctx, open, files, "namespaces", func(row portableRow) error {
		var id, name string
		if !setValue(&id, row.value("id")) || !setValue(&name, row.value("name")) {
			return fmt.Errorf("namespace row of the backup is malformed: %w", backup.ErrCorrupt)
		}

		names[id] = name

		return nil
	})
	if err != nil {
		return err
	}

	return eachRowOf(ctx, open, files, "item_keys", func(row portableRow) error {
		if row.value(colWrapperID) != wrapperID || row.value("shredded_at_ms") != int64(0) {
			return nil
		}

		ns, record, err := itemKeyFromPortable(row, names)
		if err != nil {
			return err
		}

		visit(ns, record)

		return nil
	})
}

// eachRowOf is eachPortableRow for the file of table in files. The list comes
// from the backup: a list with no such file, also an empty one, is
// backup.ErrCorrupt.
func eachRowOf(
	ctx context.Context, open backup.PortableOpener, files []backup.PortableFile, table string,
	visit func(row portableRow) error,
) error {
	for _, file := range files {
		if file.Table == table {
			return eachPortableRow(ctx, open, file, table, visit)
		}
	}

	return fmt.Errorf("the SQL part holds no %s file: %w", table, backup.ErrCorrupt)
}

// itemKeyFromPortable converts one decoded row of item_keys to its record.
// names holds the name of each namespace by its ID. A value of an unexpected Go
// type, a namespace that names does not hold and a record that is not valid are
// a corrupt file.
func itemKeyFromPortable(key portableRow, names map[string]string) (namespace.ID, secret.ItemKey, error) {
	var (
		row  ItemKeyRow
		nsID string
	)

	valid := slices.Index([]bool{
		setValue(&nsID, key.value("namespace_id")),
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

	name, ok := names[nsID]
	if !ok {
		return "", secret.ItemKey{}, fmt.Errorf("item key of the backup has no namespace: %w", backup.ErrCorrupt)
	}

	row.Namespace = name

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
