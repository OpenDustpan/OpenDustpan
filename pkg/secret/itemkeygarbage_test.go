package secret_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// garbageIn puts n old item key blobs and one old probe in the namespace ns, and
// returns what the rule selects.
func garbageIn(t *testing.T, b *secret.ItemKeyBlobs, store *memBlobs, ns namespace.ID, n int) []blob.Key {
	t.Helper()

	keys := make([]blob.Key, 0, n+1)
	keys = append(keys, blob.Key("namespaces/"+string(ns)+"/item-keys/clock-probe-"+testAttempt))

	for range n {
		keys = append(keys, mustKey(t, b, ns, secret.NewItemKeyID(), 1))
	}

	for _, key := range keys {
		if err := store.Put(t.Context(), key, strings.NewReader("wrapped")); err != nil {
			t.Fatalf("put: %v", err)
		}

		store.setModified(key, garbageNow().Add(-2*secret.ItemKeyBlobGracePeriod))
	}

	got, err := b.Garbage(t.Context(), ns, recordsOf(), garbageNow())
	if err != nil || len(got) != n+1 {
		t.Fatalf("garbage = %d blobs, %v, want %d", len(got), err, n+1)
	}

	return got
}

// TestDeleteGarbage deletes the orphans and the probe of an earlier run, and
// keeps a blob that got a record after the rule selected it.
func TestDeleteGarbage(t *testing.T) {
	t.Parallel()

	b, store, _ := newItemKeyBlobs(t)
	garbage := garbageIn(t, b, store, nsA, 2)

	i := slices.IndexFunc(garbage, func(key blob.Key) bool {
		_, err := secret.ParseItemKeyBlobKey(key)

		return err == nil
	})
	restored := garbage[i]

	n, err := b.DeleteGarbage(t.Context(), nsA, recordsOf(restored), garbage)
	if err != nil || n != 2 {
		t.Errorf("deleted = %d, %v, want 2", n, err)
	}

	if left := store.keys(); !slices.Equal(left, []blob.Key{restored}) {
		t.Errorf("blobs = %v, want only %s", left, restored)
	}
}

// TestDeleteGarbageHostile sends the delete input that it must refuse. No blob
// goes in any case.
func TestDeleteGarbageHostile(t *testing.T) {
	t.Parallel()

	b, store, _ := newItemKeyBlobs(t)
	own, other := garbageIn(t, b, store, nsA, 1), garbageIn(t, b, store, nsB, 1)
	before := len(store.keys())
	failing := recordsFunc(func([]secret.ItemKeyBlob) ([]secret.ItemKeyBlob, error) { return nil, errNamerDown })

	ended, cancel := context.WithCancel(t.Context())
	cancel()

	cases := []struct {
		records secret.ItemKeyBlobRecords
		wantErr error
		name    string
		garbage []blob.Key
		ended   bool
	}{
		{name: "no records", records: nil, garbage: own, wantErr: secret.ErrMissingDependency, ended: false},
		{
			name: "a blob of another namespace", records: recordsOf(),
			garbage: slices.Concat(own, other), wantErr: secret.ErrInvalidItemRef, ended: false,
		},
		{
			name: "an empty key", records: recordsOf(),
			garbage: append(slices.Clone(own), ""), wantErr: secret.ErrInvalidItemRef, ended: false,
		},
		{
			name: "a blob of another family", records: recordsOf(),
			garbage: append(slices.Clone(own), blob.Key("namespaces/"+string(nsA)+"/jobs/x")),
			wantErr: secret.ErrInvalidItemRef, ended: false,
		},
		{
			name:    "too many blobs",
			records: recordsOf(),
			garbage: slices.Repeat(
				own[:1],
				secret.MaxItemKeyBlobPage+1,
			),
			wantErr: secret.ErrInvalidItemRef,
			ended:   false,
		},
		{
			name: "records that fail", records: failing, garbage: own, wantErr: errNamerDown, ended: false,
		},
		{
			name: "a lease that ended", ended: true, records: recordsOf(), garbage: own, wantErr: context.Canceled,
		},
	}

	for _, tc := range cases {
		ctx := t.Context()
		if tc.ended {
			ctx = ended
		}

		n, err := b.DeleteGarbage(ctx, nsA, tc.records, tc.garbage)
		if !errors.Is(err, tc.wantErr) || n != 0 {
			t.Errorf("%s: deleted = %d, %v, want 0 and %v", tc.name, n, err, tc.wantErr)
		}

		if left := len(store.keys()); left != before {
			t.Fatalf("%s: %d blobs are left, want %d", tc.name, left, before)
		}
	}
}
