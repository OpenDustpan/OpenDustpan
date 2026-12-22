package secret_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// openRecord returns a valid item key record of wrapperID for the bytes
// wrapped.
func openRecord(t *testing.T, wrapperID string, wrapped []byte) secret.ItemKey {
	t.Helper()

	scope, err := secret.NewScope("acme", "stk-1")
	if err != nil {
		t.Fatalf("scope: %v", err)
	}

	ref, err := secret.NewItemRef(scope, secret.ItemKindPlan, "pln-1")
	if err != nil {
		t.Fatalf("item ref: %v", err)
	}

	digest := blob.DigestBytes(wrapped)

	return secret.ItemKey{
		CreatedAt: time.Unix(1, 0), ShreddedAt: time.Time{}, Ref: ref, ID: "ik-abc", WrapperID: wrapperID,
		Blob: secret.ItemKeyBlobInfo{Version: 1, Size: digest.Size, MD5: digest.MD5, Attempt: "abcdefghij0123456789"},
	}
}

// TestOpenItemKeyRefuses sends OpenItemKey a hostile record or a hostile blob
// in each case. A key comes back in no case.
func TestOpenItemKeyRefuses(t *testing.T) {
	t.Parallel()

	wrapper, err := secret.NewBuiltinWrapper(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatalf("wrapper: %v", err)
	}

	wrapped, err := wrapper.Wrap(t.Context(), bytes.Repeat([]byte{1}, 32), []byte("the key of another item"))
	if err != nil {
		t.Fatalf("wrap: %v", err)
	}

	for _, tc := range []struct {
		key  secret.Wrapper
		want error
		edit func(k *secret.ItemKey)
		name string
	}{
		{name: "a key bound to another item", key: wrapper, want: secret.ErrDecrypt, edit: func(*secret.ItemKey) {}},
		{name: "no key-encryption key", key: nil, want: secret.ErrKeyNotConfigured, edit: func(*secret.ItemKey) {}},
		{
			name: "a record of another wrapper", key: wrapper, want: secret.ErrDecrypt,
			edit: func(k *secret.ItemKey) { k.WrapperID = "kek-other" },
		},
		{
			name: "a blob of another size", key: wrapper, want: secret.ErrItemKeyBlobMismatch,
			edit: func(k *secret.ItemKey) { k.Blob.Size++ },
		},
		{
			name: "a blob with another checksum", key: wrapper, want: secret.ErrItemKeyBlobMismatch,
			edit: func(k *secret.ItemKey) { k.Blob.MD5[0]++ },
		},
		{
			name: "a shredded record", key: wrapper, want: secret.ErrShredded,
			edit: func(k *secret.ItemKey) { k.ShreddedAt = time.Unix(2, 0) },
		},
		{
			name: "a record ID that is not valid", key: wrapper, want: secret.ErrInvalidItemRef,
			edit: func(k *secret.ItemKey) { k.ID = "../ik-abc" },
		},
		{
			name: "a reference that is not valid", key: wrapper, want: secret.ErrInvalidItemRef,
			edit: func(k *secret.ItemKey) { k.Ref.Kind = "unknown" },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			record := openRecord(t, wrapper.ID(), wrapped)
			tc.edit(&record)

			key, err := secret.OpenItemKey(t.Context(), tc.key, record, wrapped)
			if !errors.Is(err, tc.want) || key != nil {
				t.Fatalf("OpenItemKey = %d bytes, %v, want none and %v", len(key), err, tc.want)
			}
		})
	}
}

// TestItemKeyBlobKey proves that a record names the blob key that the parse
// splits again, and that a hostile part never makes a key.
func TestItemKeyBlobKey(t *testing.T) {
	t.Parallel()

	ns := namespace.NewID()
	record := openRecord(t, "kek-1", []byte("wrapped"))

	key, err := secret.ItemKeyBlobKey(ns, record)
	if err != nil {
		t.Fatalf("ItemKeyBlobKey: %v", err)
	}

	if got, parseErr := secret.ParseItemKeyBlobKey(
		key,
	); parseErr != nil || got.Namespace != ns || got.ID != record.ID ||
		got.Version != record.Blob.Version ||
		got.Attempt != record.Blob.Attempt {
		t.Fatalf("parse of %q = %+v, %v", key, got, parseErr)
	}

	for _, hostile := range []namespace.ID{"", "..", "ns-1/ns-2", "ns-1/../ns-2", namespace.ID(strings.ToUpper(ns.String()))} {
		if got, err := secret.ItemKeyBlobKey(hostile, record); !errors.Is(err, secret.ErrInvalidItemRef) {
			t.Errorf("ItemKeyBlobKey(%q) = %q, %v, want ErrInvalidItemRef", hostile, got, err)
		}
	}

	record.Blob.Attempt = "../../x"
	if got, err := secret.ItemKeyBlobKey(ns, record); !errors.Is(err, secret.ErrInvalidItemRef) {
		t.Errorf("ItemKeyBlobKey with a hostile attempt = %q, %v, want ErrInvalidItemRef", got, err)
	}
}
