package server

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// TestAuthorizeAgreementWithoutAuthorizer proves that the check of the
// handlers denies when the handler has no authorizer.
func TestAuthorizeAgreementWithoutAuthorizer(t *testing.T) {
	t.Parallel()

	var nobody identity.Principal

	err := new(Handler).authorizeAgreement(t.Context(), nobody, identity.ActionServerReadAudit)
	if !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("authorize with no authorizer = %v, want ErrDenied", err)
	}
}
