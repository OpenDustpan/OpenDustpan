package secrettest

import (
	"context"
	"errors"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// itemKeyBlobStore adds the blob records and a rollback fixture to the key store.
type itemKeyBlobStore interface {
	ItemKeyStore
	secret.ItemKeyBlobRecords
	// RollBackItemKey returns cause from inside the transaction after the insert.
	RollBackItemKey(ctx context.Context, p secret.PreparedItemKey, fence namespace.Fence, cause error) error
}

var errRollbackBlobRecord = errors.New("roll back the inserted item key")

// RunItemKeyBlobRecords runs the conformance suite for
// secret.ItemKeyBlobRecords against the stores that newStore returns:
//
//	func TestItemKeyBlobRecords(t *testing.T) {
//		t.Parallel()
//		secrettest.RunItemKeyBlobRecords(t, func(t *testing.T) *myStore {
//			return newMyStore(t)
//		})
//	}
func RunItemKeyBlobRecords[S itemKeyBlobStore](t *testing.T, newStore func(t *testing.T) S) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, s itemKeyBlobStore)
		name string
	}{
		{name: "a blob of a committed record is named, and any other is not", test: testBlobRecordsNamed},
		{name: "a record that rolled back names no blob", test: testBlobRecordsRollback},
		{name: "a shredded record names its blob", test: testBlobRecordsShredded},
		{name: "a record of another namespace names no blob", test: testBlobRecordsOtherNamespace},
		{name: "a question that is not valid is refused", test: testBlobRecordsHostile},
		{name: "a full page of blobs is read", test: testBlobRecordsFullPage},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newStore(t))
		})
	}
}

// blobAttempt is the attempt part of a blob that no record of the suite names.
const blobAttempt = "zzzzzzzzzz0123456789"

// recordNamespaceID returns the ID of the namespace name.
func recordNamespaceID(t *testing.T, s itemKeyBlobStore, name namespace.Name) namespace.ID {
	t.Helper()

	ns, err := s.GetNamespace(t.Context(), name)
	if err != nil {
		t.Fatalf("get the namespace %s: %v", name, err)
	}

	return ns.ID
}

// recordBlobOf returns the blob that the record k names.
func recordBlobOf(ns namespace.ID, k *secret.ItemKey) secret.ItemKeyBlob {
	return secret.ItemKeyBlob{Namespace: ns, ID: k.ID, Attempt: k.Blob.Attempt, Version: k.Blob.Version}
}

// wantUnnamed checks the answer of the port for blobs.
func wantUnnamed(
	t *testing.T, s itemKeyBlobStore, ns namespace.ID, blobs, want []secret.ItemKeyBlob,
) {
	t.Helper()

	got, err := s.UnnamedItemKeyBlobs(t.Context(), ns, blobs)
	if err != nil {
		t.Fatalf("unnamed item key blobs: %v", err)
	}

	if !slices.Equal(got, want) {
		t.Errorf("unnamed blobs = %v, want %v", got, want)
	}
}

func testBlobRecordsNamed(t *testing.T, s itemKeyBlobStore) {
	t.Helper()

	fence := itemKeyNamespace(t, s)
	ns := recordNamespaceID(t, s, fence.Namespace)
	k := mustCreateItemKey(t, s, fence, itemRef(t, "ws-one", secret.ItemKindPlan, "pln-1"), "builtin-a")
	named := recordBlobOf(ns, &k)

	attempt, version, id := named, named, named
	attempt.Attempt = blobAttempt
	version.Version++
	id.ID = secret.NewItemKeyID()

	wantUnnamed(t, s, ns, []secret.ItemKeyBlob{attempt, named, version, id}, []secret.ItemKeyBlob{attempt, version, id})
	wantUnnamed(t, s, ns, []secret.ItemKeyBlob{named}, nil)
	wantUnnamed(t, s, ns, nil, nil)
}

func testBlobRecordsRollback(t *testing.T, s itemKeyBlobStore) {
	t.Helper()

	fence := itemKeyNamespace(t, s)
	ns := recordNamespaceID(t, s, fence.Namespace)
	p := PreparedKey(t, itemRef(t, "ws-one", secret.ItemKindPlan, "pln-1"))
	k := p.Record()

	if err := s.RollBackItemKey(t.Context(), p, fence, errRollbackBlobRecord); !errors.Is(err, errRollbackBlobRecord) {
		t.Fatalf("rolled-back create err = %v", err)
	}

	wantUnnamed(t, s, ns, []secret.ItemKeyBlob{recordBlobOf(ns, &k)}, []secret.ItemKeyBlob{recordBlobOf(ns, &k)})
}

func testBlobRecordsShredded(t *testing.T, s itemKeyBlobStore) {
	t.Helper()

	fence := itemKeyNamespace(t, s)
	ns := recordNamespaceID(t, s, fence.Namespace)
	ref := itemRef(t, "ws-one", secret.ItemKindPlan, "pln-1")
	k := mustCreateItemKey(t, s, fence, ref, "builtin-a")

	if _, err := s.ShredItemKey(t.Context(), ref, itemKeyTime(), fence); err != nil {
		t.Fatalf("shred: %v", err)
	}

	wantUnnamed(t, s, ns, []secret.ItemKeyBlob{recordBlobOf(ns, &k)}, nil)
}

func testBlobRecordsOtherNamespace(t *testing.T, s itemKeyBlobStore) {
	t.Helper()

	fence := itemKeyNamespace(t, s)
	other := recordNamespaceID(t, s, otherItemKeyFence(t, s).Namespace)
	k := mustCreateItemKey(t, s, fence, itemRef(t, "ws-one", secret.ItemKindPlan, "pln-1"), "builtin-a")

	// The same item key ID under the other namespace is another blob.
	wantUnnamed(
		t,
		s,
		other,
		[]secret.ItemKeyBlob{recordBlobOf(other, &k)},
		[]secret.ItemKeyBlob{recordBlobOf(other, &k)},
	)
}

func testBlobRecordsHostile(t *testing.T, s itemKeyBlobStore) {
	t.Helper()

	fence := itemKeyNamespace(t, s)
	ns := recordNamespaceID(t, s, fence.Namespace)
	other := recordNamespaceID(t, s, otherItemKeyFence(t, s).Namespace)
	missing := namespace.NewID()

	blobIn := func(id namespace.ID) secret.ItemKeyBlob {
		return secret.ItemKeyBlob{Namespace: id, ID: secret.NewItemKeyID(), Attempt: blobAttempt, Version: 1}
	}

	cases := []struct {
		wantErr error
		name    string
		ns      namespace.ID
		blobs   []secret.ItemKeyBlob
	}{
		{
			name: "a namespace that the store does not hold", ns: missing,
			blobs: []secret.ItemKeyBlob{blobIn(missing)}, wantErr: namespace.ErrNotFound,
		},
		{
			name: "a missing namespace and no blob", ns: missing, blobs: nil,
			wantErr: namespace.ErrNotFound,
		},
		{
			name: "a blob of another namespace", ns: ns,
			blobs: []secret.ItemKeyBlob{blobIn(ns), blobIn(other)}, wantErr: secret.ErrInvalidItemRef,
		},
		{
			name: "too many blobs", ns: ns,
			blobs:   slices.Repeat([]secret.ItemKeyBlob{blobIn(ns)}, secret.MaxItemKeyBlobPage+1),
			wantErr: secret.ErrInvalidItemRef,
		},
	}

	for _, tc := range cases {
		got, err := s.UnnamedItemKeyBlobs(t.Context(), tc.ns, tc.blobs)
		if !errors.Is(err, tc.wantErr) || got != nil {
			t.Errorf("%s: %d blobs, %v, want no blob and %v", tc.name, len(got), err, tc.wantErr)
		}
	}
}

func testBlobRecordsFullPage(t *testing.T, s itemKeyBlobStore) {
	t.Helper()

	fence := itemKeyNamespace(t, s)
	ns := recordNamespaceID(t, s, fence.Namespace)
	k := mustCreateItemKey(t, s, fence, itemRef(t, "ws-one", secret.ItemKindPlan, "pln-1"), "builtin-a")

	want := make([]secret.ItemKeyBlob, 0, secret.MaxItemKeyBlobPage-1)
	for range secret.MaxItemKeyBlobPage - 1 {
		want = append(want, secret.ItemKeyBlob{
			Namespace: ns, ID: secret.NewItemKeyID(), Attempt: blobAttempt, Version: 1,
		})
	}

	wantUnnamed(t, s, ns, append(slices.Clone(want), recordBlobOf(ns, &k)), want)
}
