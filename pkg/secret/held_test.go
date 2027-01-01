package secret_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/secret"
)

// openingWrapper counts the calls of Unwrap and opens everything.
type openingWrapper struct {
	id    string
	calls int
}

func (w *openingWrapper) ID() string { return w.id }

func (*openingWrapper) Wrap(_ context.Context, key, _ []byte) ([]byte, error) { return key, nil }

func (w *openingWrapper) Unwrap(_ context.Context, ciphertext, _ []byte) ([]byte, error) {
	w.calls++

	return ciphertext, nil
}

func TestHoldsAnswersHeldIDsOnly(t *testing.T) {
	t.Parallel()

	w := &openingWrapper{id: "kek-1", calls: 0}

	if !secret.Holds(w, "kek-1") {
		t.Error("the wrapper does not hold its own ID")
	}

	for _, id := range []string{"", "kek-2", "KEK-1", "kek-1 ", "kek-1\x00"} {
		if secret.Holds(w, id) {
			t.Errorf("the wrapper holds %q", id)
		}
	}

	if secret.Holds(nil, "kek-1") || secret.Holds(nil, "") {
		t.Error("a nil wrapper holds an ID")
	}
}

// TestUnwrapStoredRefusesUnheldID proves that the wrapper gets no ciphertext
// of a record that names another key.
func TestUnwrapStoredRefusesUnheldID(t *testing.T) {
	t.Parallel()

	w := &openingWrapper{id: "kek-1", calls: 0}

	_, err := secret.UnwrapStored(t.Context(), w, "kek-2", []byte("wrapped"), nil)
	if !errors.Is(err, secret.ErrDecrypt) || !errors.Is(err, secret.ErrWrapperMismatch) {
		t.Fatalf("err = %v, want ErrDecrypt and ErrWrapperMismatch", err)
	}

	if !strings.Contains(err.Error(), "kek-1") || !strings.Contains(err.Error(), "kek-2") {
		t.Fatalf("error %q does not name both keys", err)
	}

	if w.calls != 0 {
		t.Fatalf("the wrapper got %d calls, want 0", w.calls)
	}

	if _, err = secret.UnwrapStored(t.Context(), nil, "kek-1", []byte("wrapped"), nil); !errors.Is(
		err, secret.ErrKeyNotConfigured,
	) || !errors.Is(err, secret.ErrDecrypt) {
		t.Fatalf("nil wrapper: err = %v, want ErrDecrypt and ErrKeyNotConfigured", err)
	}

	got, err := secret.UnwrapStored(t.Context(), w, "kek-1", []byte("wrapped"), nil)
	if err != nil || string(got) != "wrapped" || w.calls != 1 {
		t.Fatalf("held ID: key = %q, err = %v, calls = %d", got, err, w.calls)
	}
}

// TestOpenKeyRefusesUnheldID covers the two functions that the restore check
// opens a key of a backup with.
func TestOpenKeyRefusesUnheldID(t *testing.T) {
	t.Parallel()

	w := &openingWrapper{id: "kek-1", calls: 0}

	var k secret.WrappedKey

	k.WrapperID, k.Ciphertext = "kek-2", []byte("wrapped")

	_, err := secret.OpenKey(t.Context(), w, k)
	if !errors.Is(err, secret.ErrDecrypt) || !errors.Is(err, secret.ErrWrapperMismatch) {
		t.Errorf("open data key: err = %v, want ErrDecrypt and ErrWrapperMismatch", err)
	}

	_, err = secret.OpenInstallationKey(t.Context(), w, k)
	if !errors.Is(err, secret.ErrDecrypt) || !errors.Is(err, secret.ErrWrapperMismatch) {
		t.Errorf("open installation key: err = %v, want ErrDecrypt and ErrWrapperMismatch", err)
	}

	if w.calls != 0 {
		t.Fatalf("the wrapper got %d calls, want 0", w.calls)
	}
}
