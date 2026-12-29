package dustpan

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestIdentityServicesGetTheAccessLimits proves the wiring of the token service,
// which exists before the chain with the limits: its own check of a caller
// meets the limits after limitIdentityServices, and the grants alone before it.
func TestIdentityServicesGetTheAccessLimits(t *testing.T) {
	t.Parallel()

	f := newManagerFixture(t)
	f.siteAdministrator(t, "ada")
	f.siteAdministrator(t, "bob")

	tokens, err := newTokenService(f.cfg, f.grants)
	if err != nil || tokens == nil {
		t.Fatalf("newTokenService = %v, %v, want a service", tokens, err)
	}

	f.cfg.installation, f.cfg.inventoryReader = "test", f.store

	chain, err := limitedChain(f.cfg, f.grants.Authorizer())
	if err != nil {
		t.Fatalf("limitedChain = %v", err)
	}

	entry := adminEntry()
	entry.Action, entry.Object = string(identity.ActionInstallationManageGates), "installation"

	_, err = f.gates.PutAccessLimit(t.Context(), gate.AccessLimit{
		Scope: gate.InstallationScope(), ID: "no-policy", Version: 0,
		Policy: `forbid (principal, action == OpenDustpan::Action::"server:manage-token-policy", resource);`,
	}, 0, admin(), entry)
	if err != nil {
		t.Fatalf("put the limit: %v", err)
	}

	var ada identity.Principal

	ada.Subject, ada.Kind, ada.Credential = "ada", identity.KindPerson, identity.CredentialSession

	if _, err = tokens.SweepScheduled(t.Context(), ada); err != nil {
		t.Fatalf("sweep with the grants alone = %v, want nil", err)
	}

	limitIdentityServices(chain.gates, f.grants, tokens)

	if _, err = tokens.SweepScheduled(t.Context(), ada); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("sweep under the limit = %v, want ErrDenied", err)
	}
}
