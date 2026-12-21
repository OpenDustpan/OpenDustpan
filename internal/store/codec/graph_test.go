package codec_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/collection"
)

func TestGraphCollectionsMalformedNameWithMatchingKey(t *testing.T) {
	t.Parallel()
	name, err := codec.GraphCollection("canary/malformed", "canary/malformed")
	if name != "" || !errors.Is(err, collection.ErrInvalidName) || err.Error() != collection.ErrInvalidName.Error() {
		t.Fatalf("malformed name = %q, %v", name, err)
	}
}
