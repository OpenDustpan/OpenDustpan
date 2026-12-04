package mfa_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
)

// TestBreakGlassPasskeyKeyValidate runs the table of bad public keys of the
// mfatest package against Passkey.Validate.
func TestBreakGlassPasskeyKeyValidate(t *testing.T) {
	t.Parallel()

	mfatest.TestBreakGlassPasskeyKeyValidate(t)
}
