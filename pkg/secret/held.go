package secret

import (
	"context"
	"fmt"
)

// Holds reports whether w holds the key-encryption key with the ID id. A nil
// wrapper holds none. Each place that compares a stored wrapper ID with a
// wrapper asks Holds.
func Holds(w Wrapper, id string) bool {
	return w != nil && w.ID() == id
}

// UnwrapStored opens ciphertext, which the key-encryption key with the ID id
// wrapped under aad. id is the wrapper ID of the stored record. It returns
// an error that matches ErrDecrypt and ErrWrapperMismatch when w holds another
// key. The error names both IDs and the wrapper receives no ciphertext.
// A nil w gives ErrDecrypt and ErrKeyNotConfigured. The caller clears the key.
func UnwrapStored(ctx context.Context, w Wrapper, id string, ciphertext, aad []byte) ([]byte, error) {
	if w == nil {
		return nil, fmt.Errorf("%w: %w", ErrDecrypt, ErrKeyNotConfigured)
	}

	if !Holds(w, id) {
		return nil, fmt.Errorf("%w: wrapped by %q, server holds %q: %w", ErrDecrypt, id, w.ID(), ErrWrapperMismatch)
	}

	key, err := w.Unwrap(ctx, ciphertext, aad)
	if err != nil {
		return nil, fmt.Errorf("wrapper %q: %w", id, err)
	}

	return key, nil
}
