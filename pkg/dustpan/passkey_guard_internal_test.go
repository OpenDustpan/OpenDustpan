package dustpan

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestPasskeyGuardWithoutGrantsRefusesEveryCaller checks that, without an
// access service, the rotation guard refuses an administrator too: the
// rotation fails closed and does not fall back to a rule that no grant shows.
func TestPasskeyGuardWithoutGrantsRefusesEveryCaller(t *testing.T) {
	t.Parallel()

	guard := noGrantsGuard{}

	admin := identity.Principal{
		Subject: "admin", DisplayName: "admin", Admin: true, TokenID: "",
		TokenExpiresAt: time.Time{}, TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Kind: identity.KindPerson, Credential: identity.CredentialSession, JobID: "",
	}

	err := guard.CheckPrincipalGrants(t.Context(), admin, "prn-bg-1")
	if !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("principal check of an administrator without grants = %v, want identity.ErrDenied", err)
	}

	err = guard.CheckGroupGrants(t.Context(), admin, "grp-1", "", principal.GroupChangeAddMember)
	if !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("group check of an administrator without grants = %v, want identity.ErrDenied", err)
	}
}
