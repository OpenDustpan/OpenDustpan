package blobrefs_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/store/blobrefs"
)

func fileSetRow(t *testing.T) blobrefs.FileSetRow {
	t.Helper()

	return blobrefs.FileSetRow{
		NamespaceID: nsID, Tool: "opentofu", UnitID: "ws-one", Item: hashA, Attempt: "tar-a", StoredSize: 9,
		StoredMD5: md5Bytes(t), Redacted: false, Shredded: false,
	}
}

func TestCollectorFileSet(t *testing.T) {
	t.Parallel()

	key := "namespaces/" + nsID + "/file-sets/opentofu/ws-one/" + hashA + "/tar-a"

	for name, test := range map[string]struct {
		change func(*blobrefs.FileSetRow)
		want   collected
	}{
		"stored":       {func(*blobrefs.FileSetRow) {}, collected{keys: []string{key}, unverified: nil}},
		"no tar file":  {func(r *blobrefs.FileSetRow) { r.Attempt = "" }, collected{keys: nil, unverified: nil}},
		"redacted":     {func(r *blobrefs.FileSetRow) { r.Redacted = true }, collected{keys: nil, unverified: nil}},
		"shredded key": {func(r *blobrefs.FileSetRow) { r.Shredded = true }, collected{keys: nil, unverified: nil}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var c blobrefs.Collector

			row := fileSetRow(t)
			test.change(&row)

			if err := c.FileSet(row); err != nil {
				t.Fatalf("FileSet = %v", err)
			}

			assertCollected(t, &c, test.want)
		})
	}
}

// TestCollectorFileSetHostile sends hostile names to the collector, as if every
// other layer had failed: no key leaves the directory of the file set.
func TestCollectorFileSetHostile(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(*blobrefs.FileSetRow){
		"namespace": func(r *blobrefs.FileSetRow) { r.NamespaceID = "../x" },
		"tool":      func(r *blobrefs.FileSetRow) { r.Tool = "../x" },
		"unit":      func(r *blobrefs.FileSetRow) { r.UnitID = "a/b" },
		"item":      func(r *blobrefs.FileSetRow) { r.Item = "../x" },
		"attempt":   func(r *blobrefs.FileSetRow) { r.Attempt = "tar-/../x" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var c blobrefs.Collector

			row := fileSetRow(t)
			change(&row)

			if err := c.FileSet(row); !errors.Is(err, blobrefs.ErrRow) {
				t.Errorf("FileSet = %v, want ErrRow", err)
			}

			assertCollected(t, &c, collected{keys: nil, unverified: nil})
		})
	}
}
