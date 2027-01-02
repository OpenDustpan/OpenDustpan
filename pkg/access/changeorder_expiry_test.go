package access_test

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

func TestChangeOrderExpiryPrincipalAndAction(t *testing.T) {
	t.Parallel()

	checkChangeOrderExpiryPrincipal(t)
	checkChangeOrderExpiryAction(t)
}

func checkChangeOrderExpiryPrincipal(t *testing.T) {
	t.Helper()

	purpose, ok := principal.HousekeepingPurposeNamed("changeorder-expiry")
	if !ok {
		t.Fatal("no housekeeping purpose changeorder-expiry")
	}

	if purpose.Subject() != "housekeeping:changeorder-expiry" ||
		purpose.ID() != "prn-housekeeping-changeorder-expiry" ||
		purpose.NamespaceRole() != access.RoleHousekeepingChangeOrderExpiry ||
		purpose.ActsOnInstallation() ||
		!purpose.ActsInsideNamespace() {
		t.Fatalf("purpose = %+v, want one namespace role and no installation role", purpose)
	}

	who := principal.Housekeeping(purpose)
	if who.Subject != purpose.Subject() || who.Kind != identity.KindService ||
		who.Credential != identity.CredentialServer {
		t.Fatalf("principal = %+v, want the service credential of the purpose", who)
	}
}

func checkChangeOrderExpiryAction(t *testing.T) {
	t.Helper()

	if family, ok := access.FamilyOf(identity.ActionChangeOrderExpire); !ok || family != access.FamilyData {
		t.Errorf("FamilyOf(changeorder:expire) = %q, %v, want data", family, ok)
	}

	if !slices.Contains(identity.Actions(), identity.ActionChangeOrderExpire) {
		t.Error("identity.Actions() has no changeorder:expire")
	}

	roles := access.BuiltInRoles()
	for i := range roles {
		role := roles[i]
		holds := slices.Contains(role.Actions, identity.ActionChangeOrderExpire)
		want := role.ID == access.RoleHousekeepingChangeOrderExpiry
		if holds != want {
			t.Errorf("role %s holds changeorder:expire = %v, want %v", role.ID, holds, want)
		}
	}
}
