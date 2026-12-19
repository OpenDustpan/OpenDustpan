package tfe

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// TestSignedPayloadSeparatesKindsAndFields shows that the MAC input of a
// provider file and of a module archive differ for the same fields, and that
// a byte cannot move from one field into the next.
func TestSignedPayloadSeparatesKindsAndFields(t *testing.T) {
	t.Parallel()

	fields := []string{"acme", "vpc", "1.0.0", "abc"}

	if bytes.Equal(signedPayload(signedKindProvider, 1, fields), signedPayload(signedKindModule, 1, fields)) {
		t.Fatal("the payloads of two kinds are equal")
	}

	if bytes.Equal(signedPayload(signedKindProvider, 1, []string{"a,:b", "c"}),
		signedPayload(signedKindProvider, 1, []string{"a", "b,:c"})) {
		t.Fatal("a byte moved from one field into the next")
	}

	if bytes.Equal(signedPayload(signedKindProvider, 1, fields), signedPayload(signedKindProvider, 2, fields)) {
		t.Fatal("the payloads of two expiries are equal")
	}
}

// TestParseSignedRefusesAKeyIDOutsideItsForm sends key IDs outside the form
// of a session key ID to the query check alone, with no ring behind it.
func TestParseSignedRefusesAKeyIDOutsideItsForm(t *testing.T) {
	t.Parallel()

	sig := "rf1." + strings.Repeat("A", signedMACLength)

	for _, kid := range []string{"", "../sk-x", "sk-ABCDEFGHIJKLMNOPQRST", "sk-" + strings.Repeat("a", 21), "sk-aaaaaaaaaaaaaaaaaaa%0a"} {
		_, err := parseSigned("v=1&kid=" + kid + "&expires=1&sig=" + sig)
		if !errors.Is(err, errSignedURLInvalid) {
			t.Fatalf("kid %q: err = %v, want errSignedURLInvalid", kid, err)
		}
	}

	if _, err := parseSigned("v=1&kid=sk-" + strings.Repeat("a", 20) + "&expires=1&sig=" + sig); err != nil {
		t.Fatalf("a key ID of the right form: %v", err)
	}
}
