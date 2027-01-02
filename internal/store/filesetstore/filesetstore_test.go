package filesetstore_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/filesetstore"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/secret"
)

func goodRow() filesetstore.Row {
	hash := strings.Repeat("ab", 32)

	return filesetstore.Row{
		Namespace: "acme", Tool: "opentofu", UnitID: "ws-one", Item: hash, Manifest: []byte("sealed"),
		TarSize: 9, ItemKeyID: string(secret.NewItemKeyID()), CreatedBy: "alice", CreatedAtMs: 1,
		TarBlob: "tar-a", StoredSize: 9, StoredMd5: []byte(strings.Repeat("m", 16)), RedactedAtMs: 0,
	}
}

// TestDecodeRefuses sends hostile rows to the decode, as if the schema had
// accepted them.
func TestDecodeRefuses(t *testing.T) {
	t.Parallel()

	good := goodRow()
	if rec, err := filesetstore.Decode(&good); err != nil || !rec.Committed() {
		t.Fatalf("good row = %+v, %v", rec, err)
	}

	noTar := func(r *filesetstore.Row) { r.TarBlob, r.StoredSize, r.StoredMd5 = "", 0, nil }

	reserved := goodRow()
	noTar(&reserved)

	if rec, err := filesetstore.Decode(&reserved); err != nil || rec.Committed() {
		t.Fatalf("row with no tar file = %+v, %v", rec, err)
	}

	for name, change := range map[string]func(*filesetstore.Row){
		"size with no tar":      func(r *filesetstore.Row) { noTar(r); r.StoredSize = 1 },
		"MD5 with no tar":       func(r *filesetstore.Row) { noTar(r); r.StoredMd5 = []byte{1} },
		"redaction with no tar": func(r *filesetstore.Row) { noTar(r); r.RedactedAtMs = 1 },
		"short MD5":             func(r *filesetstore.Row) { r.StoredMd5 = r.StoredMd5[:15] },
		"long MD5":              func(r *filesetstore.Row) { r.StoredMd5 = append(r.StoredMd5, 1) },
		"no size":               func(r *filesetstore.Row) { r.StoredSize = 0 },
		"name of the tar":       func(r *filesetstore.Row) { r.TarBlob = "tar-../x" },
		"unit":                  func(r *filesetstore.Row) { r.UnitID = "../x" },
		"item":                  func(r *filesetstore.Row) { r.Item = "x" },
		"item key":              func(r *filesetstore.Row) { r.ItemKeyID = "x" },
	} {
		r := goodRow()
		change(&r)

		if _, err := filesetstore.Decode(&r); !errors.Is(err, filesetstore.ErrCorrupt) {
			t.Errorf("%s = %v, want ErrCorrupt", name, err)
		}
	}
}

type candidateRunner struct {
	filesetstore.Runner

	tx candidateTx
}

func (r candidateRunner) Read(_ context.Context, fn func(filesetstore.Tx) error) error {
	return fn(r.tx)
}

type candidateTx struct {
	filesetstore.Tx

	row filesetstore.Row
}

func (tx candidateTx) NextUnredacted(context.Context, history.Unit, string) (filesetstore.Row, bool, error) {
	return tx.row, true, nil
}

// TestNextUnredactedRefuses sends rows that the query must exclude.
func TestNextUnredactedRefuses(t *testing.T) {
	t.Parallel()
	unit := history.Unit{Namespace: "acme", Tool: "opentofu", ID: "ws-one"}
	for name, change := range map[string]func(*filesetstore.Row){
		"namespace": func(r *filesetstore.Row) { r.Namespace = "other" },
		"tool":      func(r *filesetstore.Row) { r.Tool = "pulumi" },
		"unit":      func(r *filesetstore.Row) { r.UnitID = "ws-two" },
		"cursor":    func(r *filesetstore.Row) { r.Item = strings.Repeat("0", 64) },
		"redacted":  func(r *filesetstore.Row) { r.RedactedAtMs = 1 },
		"reserved":  func(r *filesetstore.Row) { r.TarBlob, r.StoredSize, r.StoredMd5 = "", 0, nil },
	} {
		row := goodRow()
		change(&row)
		store := filesetstore.New(candidateRunner{Runner: nil, tx: candidateTx{Tx: nil, row: row}})
		_, ok, err := store.NextUnredacted(t.Context(), unit, strings.Repeat("0", 64))
		if ok || !errors.Is(err, filesetstore.ErrCorrupt) {
			t.Errorf("%s: found %t, error %v, want ErrCorrupt", name, ok, err)
		}
	}
}
