package backup_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// sqlPartTable is the table whose file holds the test SQL part.
const sqlPartTable = "namespaces"

// fixtureAttempt is the attempt of a fixture backup: the fencing token of the
// first claim of the operation of a test run.
const fixtureAttempt = "1"

// attemptDir returns the directory of the fixture attempt of backup id.
func attemptDir(id backup.ID) string {
	return "backups/" + id.String() + "/" + fixtureAttempt + "/"
}

// manifestKeyOf returns the target key of the manifest of backup id.
func manifestKeyOf(id backup.ID) string {
	return attemptDir(id) + "manifest.json"
}

// livePointerKeyOf returns the target key of the live pointer of backup id.
func livePointerKeyOf(id backup.ID) string {
	return "backups/" + id.String() + "/live.json"
}

// publishLive writes the live pointer of backup id for the fixture attempt, as
// the finish step does after its commit.
func publishLive(t *testing.T, target *memStore, id backup.ID) {
	t.Helper()

	target.storeObject(t, livePointerKeyOf(id), []byte(`{"attempt":"`+fixtureAttempt+`"}`))
}

// sqlPartKey returns the target key of the test SQL part of backup id.
func sqlPartKey(id backup.ID) string {
	return attemptDir(id) + backup.PortablePath(sqlPartTable)
}

// sqlPartAggregate returns the size and the SHA-256 that a manifest keeps for
// its SQL part: the sum of the file sizes, and the SHA-256 of the descriptors
// as JSON. The writer computes the same values (ADR 42, decision 4).
func sqlPartAggregate(files []backup.PortableFile) (int64, string) {
	var size int64

	for _, file := range files {
		size += file.Size
	}

	raw, err := json.Marshal(files)
	if err != nil {
		panic(err)
	}

	sum := sha256.Sum256(raw)

	return size, hex.EncodeToString(sum[:])
}

// sqlPartAllFiles returns the descriptors of a whole SQL part: one file for each
// table of Tables, each holding data. A restore reads every table, so a
// restore fixture names them all.
func sqlPartAllFiles(data []byte) []backup.PortableFile {
	files := make([]backup.PortableFile, 0, len(backup.Tables))

	for _, table := range backup.Tables {
		digest := sha256.Sum256(data)

		files = append(files, backup.PortableFile{
			Table:   table,
			Path:    backup.PortablePath(table),
			SHA256:  hex.EncodeToString(digest[:]),
			Columns: nil,
			Rows:    0,
			Size:    int64(len(data)),
		})
	}

	return files
}

// sqlPartAllKey returns the target key of one table file of backup id.
func sqlPartAllKey(id backup.ID, table string) string {
	return attemptDir(id) + backup.PortablePath(table)
}

// portableRows returns a real table file of name with count rows, and its
// descriptor. Each row has the values that a namespace needs, and the zero value
// in each other column.
func portableRows(t *testing.T, name string, count int64) ([]byte, backup.PortableFile) {
	t.Helper()

	tables := backup.PortableTables()

	at := slices.IndexFunc(tables, func(table backup.PortableTable) bool { return table.Table == name })
	if at < 0 {
		t.Fatalf("no table %s", name)
	}

	var buf bytes.Buffer

	w, err := backup.NewTableWriter(&buf, tables[at])
	if err != nil {
		t.Fatalf("writer of %s: %v", name, err)
	}

	for n := range count {
		row := make([]any, len(tables[at].Columns))

		for i, c := range tables[at].Columns {
			switch c.Name {
			case "id":
				row[i] = string(namespace.NewID())
			case "name":
				row[i] = "acme-" + strconv.FormatInt(n, 10)
			case "output_sharing_default":
				row[i] = "nobody"
			default:
				row[i] = zeroPortableValue(c.Kind)
			}
		}

		if writeErr := w.WriteRow(row); writeErr != nil {
			t.Fatalf("write a row of %s: %v", name, writeErr)
		}
	}

	file, err := w.Close()
	if err != nil {
		t.Fatalf("close %s: %v", name, err)
	}

	return buf.Bytes(), file
}

// zeroPortableValue returns the zero value of a column of kind.
func zeroPortableValue(kind backup.Kind) any {
	switch kind {
	case backup.KindInteger, backup.KindTime:
		return int64(0)
	case backup.KindBool:
		return false
	case backup.KindBytes:
		return []byte{}
	case backup.KindJSON:
		return "{}"
	case backup.KindText:
		return ""
	}

	return ""
}
