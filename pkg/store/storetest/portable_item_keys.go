package storetest

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// testPortableItemKeyWrapperIDs exports a store that holds item keys only. The
// summary of the export must name the wrapper of the live item key, because
// the restore checks the key-encryption key against these IDs. It must not
// name the wrapper of a shredded one, whose key blob is gone. The staged data
// must give the same IDs.
func testPortableItemKeyWrapperIDs(t *testing.T, newStore PortableFactory) {
	t.Helper()

	src := newStore(t)

	items, ok := src.(secret.ItemKeyStore)
	if !ok {
		t.Fatalf("store %T does not implement secret.ItemKeyStore", src)
	}

	ns := newNamespace(t, src, "acme")
	storeItemKeyRecord(t, items, ns, "pln-live", "kek-live")
	shredded := storeItemKeyRecord(t, items, ns, "pln-shredded", "kek-shredded")

	if _, err := items.ShredItemKey(t.Context(), shredded, now(), ns.Fence()); err != nil {
		t.Fatalf("shred item key: %v", err)
	}

	want := []string{"kek-live"}

	sink, sum, files := exportPortable(t, src)
	if !slices.Equal(sum.WrapperIDs, want) {
		t.Errorf("wrapper IDs of the export = %q, want %q", sum.WrapperIDs, want)
	}

	dst := newStore(t)

	staged, err := dst.StagePortable(t.Context(), sink.read, sum, files, StageAs(t, dst))
	if err != nil {
		t.Fatalf("stage portable backup: %v", err)
	}

	if !slices.Equal(staged.WrapperIDs, want) {
		t.Errorf("wrapper IDs of the staged data = %q, want %q", staged.WrapperIDs, want)
	}

	discardStaging(t, dst)
}

// itemKeyVisits reads the item key records of wrapperID with s, which loads
// nothing.
func itemKeyVisits(
	t *testing.T, s backup.KeyPeeker, open backup.PortableOpener, files []backup.PortableFile, wrapperID string,
) ([]secret.ItemKey, []namespace.ID, error) {
	t.Helper()

	var (
		records []secret.ItemKey
		owners  []namespace.ID
	)

	err := s.VisitPortableItemKeys(t.Context(), open, files, wrapperID, func(ns namespace.ID, record secret.ItemKey) {
		records, owners = append(records, record), append(owners, ns)
	})
	if err != nil {
		return records, owners, fmt.Errorf("visit the item keys: %w", err)
	}

	return records, owners, nil
}

// testPortablePeekItemKey reads the item key records of a backup without
// loading it. The records equal the stored ones. A shredded record and a
// wrapper with no record give no visit, and a row that no store writes is
// ErrCorrupt.
func testPortablePeekItemKey(t *testing.T, newStore PortableFactory) {
	t.Helper()

	src := newStore(t)

	items, ok := src.(secret.ItemKeyStore)
	if !ok {
		t.Fatalf("store %T does not implement secret.ItemKeyStore", src)
	}

	dst := newStore(t)

	ns := newNamespace(t, src, "acme")
	refs := []secret.ItemRef{
		storeItemKeyRecord(t, items, ns, "pln-live", "kek-live"),
		storeItemKeyRecord(t, items, ns, "pln-live-2", "kek-live"),
	}
	shredded := storeItemKeyRecord(t, items, ns, "pln-shredded", "kek-shredded")

	if _, err := items.ShredItemKey(t.Context(), shredded, now(), ns.Fence()); err != nil {
		t.Fatalf("shred item key: %v", err)
	}

	sink, sum, files := exportPortable(t, src)

	peek := itemKeyPeek{dst: dst, open: sink.read, files: files}

	requireItemKeyVisits(t, peek, items, ns.ID, refs)
	refuseIncompleteItemKeyFiles(t, peek)
	refuseHostileItemKeyRow(t, peek, sink, sum, ns.ID)
}

// itemKeyPeek is a store that reads the item keys of an exported backup.
type itemKeyPeek struct {
	dst   backup.KeyPeeker
	open  backup.PortableOpener
	files []backup.PortableFile
}

// requireItemKeyVisits proves that dst reads the records of refs, and only
// them, for the wrapper kek-live, and none for a wrapper with no live record.
func requireItemKeyVisits(
	t *testing.T, peek itemKeyPeek, items secret.ItemKeyStore, ns namespace.ID, refs []secret.ItemRef,
) {
	t.Helper()

	got, owners, err := itemKeyVisits(t, peek.dst, peek.open, peek.files, "kek-live")
	if err != nil || !slices.Equal(owners, []namespace.ID{ns, ns}) {
		t.Fatalf("item keys of kek-live = %+v in %v, %v, want 2 in %s", got, owners, err, ns)
	}

	for _, ref := range refs {
		want, err := items.GetItemKey(t.Context(), ref)
		if err != nil {
			t.Fatalf("get item key: %v", err)
		}

		if !slices.Contains(got, want) {
			t.Errorf("item keys of kek-live = %+v, want %+v among them", got, want)
		}
	}

	for _, wrapper := range []string{"kek-shredded", "kek-unknown"} {
		if got, _, err := itemKeyVisits(t, peek.dst, peek.open, peek.files, wrapper); err != nil || len(got) != 0 {
			t.Errorf("item keys of %q = %+v, %v, want none", wrapper, got, err)
		}
	}
}

// refuseIncompleteItemKeyFiles proves that a file list without a table that the
// read needs is ErrCorrupt.
func refuseIncompleteItemKeyFiles(t *testing.T, peek itemKeyPeek) {
	t.Helper()

	for name, list := range map[string][]backup.PortableFile{
		"no list":            nil,
		"an empty list":      {},
		"no item_keys file":  withoutTable(peek.files, "item_keys"),
		"no namespaces file": withoutTable(peek.files, "namespaces"),
	} {
		if _, _, err := itemKeyVisits(t, peek.dst, peek.open, list, "kek-live"); !errors.Is(err, backup.ErrCorrupt) {
			t.Errorf("item keys in a backup with %s: err = %v, want ErrCorrupt", name, err)
		}
	}
}

// refuseHostileItemKeyRow proves that a row that no store writes is ErrCorrupt.
func refuseHostileItemKeyRow(
	t *testing.T, peek itemKeyPeek, sink *portableSink, sum backup.Summary, ns namespace.ID,
) {
	t.Helper()

	table := backup.PortablePath("item_keys")
	row := map[string]any{
		"id": "ik-hostile", "namespace_id": ns.String(), "scope_id": "stk-1", "kind": "plan", "item": "pln-1",
		"wrapper_id": "kek-hostile", "created_at_ms": now().UnixMilli(), "shredded_at_ms": 0, "blob_version": 1,
		"blob_size": 60, "blob_md5": base64.StdEncoding.EncodeToString(make([]byte, 16)), "blob_attempt": "../../x",
	}
	edited, descs, _ := AddPortableRows(
		t, map[string][]byte{table: sink.files[table].Bytes()}, peek.files, sum, "item_keys", row,
	)
	sink.files[table] = bytes.NewBuffer(edited[table])

	if got, _, err := itemKeyVisits(t, peek.dst, peek.open, descs, "kek-hostile"); !errors.Is(err, backup.ErrCorrupt) ||
		len(got) != 0 {
		t.Errorf("a hostile item key row = %+v, %v, want no visit and ErrCorrupt", got, err)
	}
}

// withoutTable returns files with no file of table.
func withoutTable(files []backup.PortableFile, table string) []backup.PortableFile {
	return slices.DeleteFunc(slices.Clone(files), func(f backup.PortableFile) bool { return f.Table == table })
}

// storeItemKeyRecord stores the record of one item key of wrapperID, with no
// blob, and returns its reference.
func storeItemKeyRecord(
	t *testing.T, s secret.ItemKeyStore, ns namespace.Namespace, item, wrapperID string,
) secret.ItemRef {
	t.Helper()

	scope, err := secret.NewScope(ns.Name, "stk-item-keys")
	if err != nil {
		t.Fatalf("scope: %v", err)
	}

	ref := mustItemRef(t, scope, item)

	_, err = s.CreateItemKey(t.Context(), secret.ItemKey{
		CreatedAt: now(), ShreddedAt: time.Time{}, Ref: ref, ID: secret.NewItemKeyID(), WrapperID: wrapperID,
		Blob: secret.ItemKeyBlobInfo{Version: 1, Size: 60, MD5: [16]byte{1}, Attempt: "abcdefghij0123456789"},
	}, ns.Fence())
	if err != nil {
		t.Fatalf("create item key: %v", err)
	}

	return ref
}
