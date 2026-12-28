package server

import (
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
)

// TestLastAdministratorSignInAnswers sends the refusal of the store straight to
// the error mapping of each route that changes a way to sign in.
func TestLastAdministratorSignInAnswers(t *testing.T) {
	t.Parallel()

	refusal := fmt.Errorf("store: %w", access.ErrLastSiteAdministrator)

	for name, answer := range map[string]func(error) error{
		"provider": providerLockoutError, "settings": settingsChangeError, "passkey": passkeyError,
	} {
		if got := answer(refusal); !errors.Is(got, errLastAdministratorSignIn) {
			t.Errorf("%s answer = %v, want errLastAdministratorSignIn", name, got)
		}
	}

	if !isSettingsLockout(errLastAdministratorSignIn) {
		t.Error("the refusal of a settings change is no lockout, so its entry does not say denied")
	}
}
