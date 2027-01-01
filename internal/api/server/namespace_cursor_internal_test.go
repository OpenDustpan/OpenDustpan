package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"testing"
)

// openSealer returns the plain text as the sealed text and checks no additional data,
// as a broken seal would.
type openSealer struct{}

func (openSealer) ID() string { return "open" }

func (openSealer) Wrap(_ context.Context, plain, _ []byte) ([]byte, error) { return plain, nil }

func (openSealer) Unwrap(_ context.Context, sealed, _ []byte) ([]byte, error) { return sealed, nil }

// TestNamespaceCursorChecksTheFilterWithoutTheSeal proves that a cursor of another
// filter is refused when the seal does not check its additional data.
func TestNamespaceCursorChecksTheFilterWithoutTheSeal(t *testing.T) {
	t.Parallel()

	h := new(Handler)
	h.cursors = openSealer{}

	cursor, err := h.sealNamespaceCursor(t.Context(), "one", "acme")
	if err != nil {
		t.Fatalf("seal: %v", err)
	}

	if name, err := h.openNamespaceCursor(t.Context(), "one", cursor); err != nil || name != "acme" {
		t.Errorf("cursor of the same filter = %q, %v, want acme", name, err)
	}

	for name, bad := range map[string]string{
		"another filter": cursor,
		"no fingerprint": base64.RawURLEncoding.EncodeToString([]byte("acme")),
	} {
		if _, err := h.openNamespaceCursor(t.Context(), "two", bad); !errors.Is(err, errNamespaceCursor) {
			t.Errorf("%s: %v, want errNamespaceCursor", name, err)
		}
	}
}

// TestNamespaceCursorBindsTheFilterInTheSeal proves that the additional data of the
// seal differs for two filters, without help from the fingerprint in the plain text.
func TestNamespaceCursorBindsTheFilterInTheSeal(t *testing.T) {
	t.Parallel()

	if bytes.Equal(namespaceCursorAAD("one"), namespaceCursorAAD("two")) {
		t.Error("two filters give the same additional data")
	}
}
