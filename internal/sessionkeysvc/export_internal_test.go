package sessionkeysvc

import (
	"context"
	"fmt"
	"slices"
)

// PurposeTestOnly returns a second purpose of the same parent, for the tests
// only, so that the tests of another purpose run with one real purpose.
func PurposeTestOnly() Purpose {
	return Purpose{label: "opendustpan test-only v1"}
}

// PurposeBadLabel returns a purpose whose label is outside the form, so that
// a test reaches the check of the form alone.
func PurposeBadLabel() Purpose {
	return Purpose{label: "OpenDustpan Bad Label"}
}

// OpeningKeyForTest calls the lookup of a version to open a value, so that a
// test reaches its check of the key ID alone. It reports whether the ring
// gave a version.
func (r *Ring) OpeningKeyForTest(ctx context.Context, id string) bool {
	k, err := r.openingKey(ctx, id)

	return err == nil && k != nil
}

// HeldKeyTextForTest returns the text of each verb of the newest version
// that the ring holds, so that a test checks that no verb prints its bytes.
// It returns the raw bytes of that version too, for the check only.
func (r *Ring) HeldKeyTextForTest() (string, []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if len(r.keys) == 0 {
		return "", nil
	}

	k := r.keys[0]

	return fmt.Sprintf("%v %+v %#v %s %x %q", k, k, k, k, k, k), slices.Clone(k.key)
}
