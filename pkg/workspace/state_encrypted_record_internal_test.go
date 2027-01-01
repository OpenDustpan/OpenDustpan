package workspace

import (
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob"
)

// TestContentUnusable proves which errors of a read come from the content, and that a
// failure of the storage never counts as damage, whatever error is around it.
func TestContentUnusable(t *testing.T) {
	t.Parallel()

	for _, lasting := range []error{
		blob.ErrNotFound, ErrSealedContent, ErrStoredContentMismatch, ErrInvalidState, ErrTooLarge,
	} {
		if !contentUnusable(fmt.Errorf("read: %w", lasting)) {
			t.Errorf("contentUnusable(%v) = false, want true", lasting)
		}

		if contentUnusable(errors.Join(lasting, errStorageRead)) {
			t.Errorf("contentUnusable(%v with a storage failure) = true, want false", lasting)
		}
	}

	if contentUnusable(errStorageRead) || contentUnusable(ErrNotFound) {
		t.Error("contentUnusable of another error = true, want false")
	}
}
