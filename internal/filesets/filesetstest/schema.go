package filesetstest

import (
	"testing"

	"opendustpan.org/opendustpan/internal/filesets"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
)

// Seed stores one file set with a tar file, for a test that changes its row.
func Seed(t *testing.T, f Fixture) filesets.Record {
	t.Helper()

	w := newWorld(t, f)
	w.mustReserve(t)

	return w.mustCommit(t, "tar-a")
}

// SeedRedaction returns the redaction of the record of Seed and its audit entry.
func SeedRedaction(t *testing.T, rec filesets.Record) (history.Redaction, audit.Entry) {
	t.Helper()

	key, err := filesets.BlobKey(rec.Ref, rec.Stored.Attempt)
	if err != nil {
		t.Fatalf("blob key: %v", err)
	}

	return redactionOf(rec, []blob.Key{"namespaces/ns-one/" + key}), redactEntry(rec)
}

// SchemaViolations returns, by the name of the check, the statements that the
// schema must refuse. They change the one row of Seed.
func SchemaViolations() map[string]string {
	return map[string]string{
		"no tool":              `UPDATE file_sets SET tool = ''`,
		"no unit":              `UPDATE file_sets SET unit_id = ''`,
		"short item":           `UPDATE file_sets SET item = 'aa'`,
		"item, upper case":     `UPDATE file_sets SET item = upper(item)`,
		"no manifest":          `UPDATE file_sets SET manifest = substr(manifest, 1, 0)`,
		"short tar hash":       `UPDATE file_sets SET tar_sha256 = 'aa'`,
		"tar size 0":           `UPDATE file_sets SET tar_size = 0`,
		"no item key":          `UPDATE file_sets SET item_key_id = ''`,
		"no creator":           `UPDATE file_sets SET created_by = ''`,
		"size with no tar":     `UPDATE file_sets SET tar_blob = '', stored_md5 = substr(stored_md5, 1, 0)`,
		"MD5 with no tar":      `UPDATE file_sets SET tar_blob = '', stored_size = 0`,
		"tar with no size":     `UPDATE file_sets SET stored_size = 0`,
		"tar with a short MD5": `UPDATE file_sets SET stored_md5 = substr(stored_md5, 1, 15)`,
		"negative redaction":   `UPDATE file_sets SET redacted_at_ms = -1`,
		"redacted with no tar": `UPDATE file_sets SET tar_blob = '', stored_size = 0,
			stored_md5 = substr(stored_md5, 1, 0), redacted_at_ms = 1`,
		"item key of another kind": `UPDATE item_keys SET kind = 'file'`,
	}
}

// HostileRows returns, by name, the statements that make a row that the schema
// accepts and that no server writes. A read and a restore must refuse the row.
func HostileRows() map[string]string {
	return map[string]string{
		"path in the unit":     `UPDATE file_sets SET unit_id = '../ws-two'`,
		"path in the tool":     `UPDATE file_sets SET tool = 'a/b'`,
		"path in the tar file": `UPDATE file_sets SET tar_blob = 'tar-../x'`,
		"another tar name":     `UPDATE file_sets SET tar_blob = 'x'`,
		"negative stored size": `UPDATE file_sets SET stored_size = -1`,
		"item key":             `UPDATE file_sets SET item_key_id = '../x'`,
		"no time":              `UPDATE file_sets SET created_at_ms = 0`,
	}
}
