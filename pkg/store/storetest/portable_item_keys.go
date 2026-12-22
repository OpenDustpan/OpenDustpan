package storetest

import (
	"bytes"
	"encoding/base64"
	"errors"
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

// testPortablePeekItemKey reads one item key record of a backup without
// loading it. The record equals the stored one. A shredded record and a
// wrapper with no record are ErrNoDataKey, and a row that no store writes is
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
	live := storeItemKeyRecord(t, items, ns, "pln-live", "kek-live")
	shredded := storeItemKeyRecord(t, items, ns, "pln-shredded", "kek-shredded")

	if _, err := items.ShredItemKey(t.Context(), shredded, now(), ns.Fence()); err != nil {
		t.Fatalf("shred item key: %v", err)
	}

	want, err := items.GetItemKey(t.Context(), live)
	if err != nil {
		t.Fatalf("get item key: %v", err)
	}

	sink, sum, files := exportPortable(t, src)

	gotNS, got, err := dst.PeekPortableItemKey(t.Context(), sink.read, files, "kek-live")
	if err != nil || gotNS != ns.ID || got != want {
		t.Fatalf("peek item key = %q %+v, %v, want %q %+v", gotNS, got, err, ns.ID, want)
	}

	for _, wrapper := range []string{"kek-shredded", "kek-unknown"} {
		if _, _, err := dst.PeekPortableItemKey(t.Context(), sink.read, files, wrapper); !errors.Is(
			err, backup.ErrNoDataKey,
		) {
			t.Errorf("peek item key of %q: err = %v, want ErrNoDataKey", wrapper, err)
		}
	}

	for name, list := range map[string][]backup.PortableFile{
		"no list":            nil,
		"an empty list":      {},
		"no item_keys file":  withoutTable(files, "item_keys"),
		"no namespaces file": withoutTable(files, "namespaces"),
	} {
		if _, _, err := dst.PeekPortableItemKey(t.Context(), sink.read, list, "kek-live"); !errors.Is(
			err, backup.ErrCorrupt,
		) {
			t.Errorf("peek item key in a backup with %s: err = %v, want ErrCorrupt", name, err)
		}
	}

	table := backup.PortablePath("item_keys")
	row := map[string]any{
		"id": "ik-hostile", "namespace_id": ns.ID.String(), "scope_id": "stk-1", "kind": "plan", "item": "pln-1",
		"wrapper_id": "kek-hostile", "created_at_ms": now().UnixMilli(), "shredded_at_ms": 0, "blob_version": 1,
		"blob_size": 60, "blob_md5": base64.StdEncoding.EncodeToString(make([]byte, 16)), "blob_attempt": "../../x",
	}
	edited, descs, _ := AddPortableRows(
		t, map[string][]byte{table: sink.files[table].Bytes()}, files, sum, "item_keys", row,
	)
	sink.files[table] = bytes.NewBuffer(edited[table])

	if _, _, err := dst.PeekPortableItemKey(t.Context(), sink.read, descs, "kek-hostile"); !errors.Is(
		err, backup.ErrCorrupt,
	) || errors.Is(err, backup.ErrNoDataKey) {
		t.Errorf("peek a hostile item key row: err = %v, want ErrCorrupt", err)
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
