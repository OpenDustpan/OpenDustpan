package session

import (
	"cmp"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/internal/ident"
)

// keyOrder sorts stored versions newest first: a later CreatedAt, then a
// greater ID. A KeyStore lists them in this order.
func keyOrder(a, b WrappedKey) int {
	if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
		return c
	}

	return cmp.Compare(b.ID, a.ID)
}

// SortKeys sorts ks newest first, in the order of KeyStore.ListKeys.
func SortKeys(ks []WrappedKey) {
	slices.SortFunc(ks, keyOrder)
}

// Validate returns ErrInvalid when k cannot be stored as a new version: an
// ID outside ValidKeyID, a zero creation time, a SealsFrom before the
// creation, a SealsUntil or a RetiredAt, an empty wrapper ID, or an empty
// ciphertext.
func (k WrappedKey) Validate() error {
	switch {
	case ValidKeyID(k.ID) != nil:
		return ValidKeyID(k.ID)
	case k.CreatedAt.IsZero():
		return fmt.Errorf("%w: a session key needs a creation time", ErrInvalid)
	case k.SealsFrom.Before(k.CreatedAt):
		return fmt.Errorf("%w: a session key cannot seal before its creation", ErrInvalid)
	case !k.SealsUntil.IsZero() || !k.RetiredAt.IsZero():
		return fmt.Errorf("%w: a new session key has no end of seal and no retirement", ErrInvalid)
	case k.WrapperID == "" || len(k.WrapperID) > 128 || ident.HasHidden(k.WrapperID):
		return fmt.Errorf("%w: a session key needs the ID of its key-encryption key", ErrInvalid)
	case len(k.Ciphertext) == 0:
		return fmt.Errorf("%w: a session key needs its wrapped key", ErrInvalid)
	default:
		return nil
	}
}
