package secret

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ItemKeyBlobKey returns the blob key that the record k names, in the
// namespace ns. It returns ErrInvalidItemRef when the record or the namespace
// ID names no item key blob.
func ItemKeyBlobKey(ns namespace.ID, k ItemKey) (blob.Key, error) {
	rel, err := itemKeyRel(k.ID, k.Blob.Version, k.Blob.Attempt)
	if err != nil {
		return "", err
	}

	key, err := blob.ParseKey("namespaces/" + ns.String() + "/" + rel)
	if err != nil {
		return "", fmt.Errorf("%w: item key blob key: %w", ErrInvalidItemRef, err)
	}

	// The parse checks the namespace ID, which can come from a backup.
	if _, err := ParseItemKeyBlobKey(key); err != nil {
		return "", err
	}

	return key, nil
}

// OpenItemKey returns the item key of the record k, which wrapper wrapped as
// wrapped. The restore check uses it to prove that the key-encryption key
// opens a backup. It returns ErrItemKeyBlobMismatch when wrapped is not the
// blob that k names, ErrInvalidItemRef for a record that is not valid,
// ErrShredded for a shredded record, and ErrDecrypt when wrapper does not
// open the key. The caller clears the key.
func OpenItemKey(ctx context.Context, wrapper Wrapper, k ItemKey, wrapped []byte) ([]byte, error) {
	if err := checkRef(k.Ref); err != nil {
		return nil, err
	}

	if _, err := ParseItemKeyID(string(k.ID)); err != nil {
		return nil, err
	}

	what := "item key of " + k.Ref.String()

	if k.Shredded() {
		return nil, fmt.Errorf("open %s: %w", what, ErrShredded)
	}

	if got := blob.DigestBytes(wrapped); got.Size != k.Blob.Size || got.MD5 != k.Blob.MD5 {
		return nil, fmt.Errorf("open %s: %w", what, ErrItemKeyBlobMismatch)
	}

	return unwrapKey(
		ctx, wrapper, sealedKey{wrapperID: k.WrapperID, ciphertext: wrapped}, itemKeyAAD(k.Ref, k.ID), what,
	)
}
