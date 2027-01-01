package codec_test

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/internal/store/codec"
)

// openingWrapper opens every value, whatever key wrapped it, and counts the
// calls of Unwrap.
type openingWrapper struct{ unwraps int }

func (*openingWrapper) ID() string { return "kek-1" }

func (*openingWrapper) Wrap(_ context.Context, key, _ []byte) ([]byte, error) { return key, nil }

func (w *openingWrapper) Unwrap(_ context.Context, ciphertext, _ []byte) ([]byte, error) {
	w.unwraps++

	return ciphertext, nil
}

// storedKeyResult is the result of a resolve of a stored key: the key and
// whether the store replaced the row and deleted the records.
type storedKeyResult struct {
	key      codec.IdempotencyKey
	replaced bool
	deleted  bool
}

// resolveStoredKey resolves the key of row with wrapper.
func resolveStoredKey(
	t *testing.T, row codec.IdempotencyKeyRow, wrapper *openingWrapper,
) (storedKeyResult, error) {
	t.Helper()

	var res storedKeyResult

	key, err := codec.NewIdempotencyKeys(wrapper).Resolve(t.Context(), codec.IdempotencyKeyOps{
		Get: func(context.Context) (codec.IdempotencyKeyRow, bool, error) { return row, true, nil },
		Insert: func(context.Context, codec.IdempotencyKeyRow) error {
			t.Error("the row exists, but Resolve inserted one")

			return nil
		},
		Replace: func(_ context.Context, _ []byte, fresh codec.IdempotencyKeyRow) (bool, error) {
			res.replaced = true

			if fresh.WrapperID != "kek-1" {
				t.Errorf("the new row names the wrapper %q, want kek-1", fresh.WrapperID)
			}

			return true, nil
		},
		DeleteRecords: func(context.Context) error {
			res.deleted = true

			return nil
		},
		Exclusive: true,
	})
	if err != nil {
		var none storedKeyResult

		return none, err
	}

	res.key = key

	return res, nil
}

// TestIdempotencyKeyOfAnotherWrapperIsNotOpened proves that the stored wrapper
// ID decides: a row that names another key-encryption key never reaches the
// wrapper, also when the wrapper would open it. The store replaces the row and
// deletes the records.
func TestIdempotencyKeyOfAnotherWrapperIsNotOpened(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, wrapperID string
		unwraps         int
		reset           bool
	}{
		{name: "the key of this wrapper", wrapperID: "kek-1", unwraps: 1, reset: false},
		{name: "the key of another wrapper", wrapperID: "kek-2", unwraps: 0, reset: true},
		{name: "a row with no wrapper ID", wrapperID: "", unwraps: 0, reset: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			row := codec.IdempotencyKeyRow{WrappedKey: []byte("stored key"), WrapperID: tc.wrapperID}
			wrapper := &openingWrapper{unwraps: 0}

			res, err := resolveStoredKey(t, row, wrapper)
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}

			if wrapper.unwraps != tc.unwraps {
				t.Errorf("the wrapper got %d calls of Unwrap, want %d", wrapper.unwraps, tc.unwraps)
			}

			if res.replaced != tc.reset || res.deleted != tc.reset {
				t.Errorf("replaced = %t, records deleted = %t, want %t", res.replaced, res.deleted, tc.reset)
			}

			if (string(res.key.Key) == "stored key") == tc.reset {
				t.Error("the server key is not the expected one")
			}
		})
	}
}
