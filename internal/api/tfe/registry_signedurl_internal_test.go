package tfe

import (
	"bytes"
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
