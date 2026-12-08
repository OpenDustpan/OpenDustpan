package dustpan

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// housekeepingTestPrincipal returns the principal of the housekeeping purpose
// name, for the config of a service that a test builds.
func housekeepingTestPrincipal(t *testing.T, name string) identity.Principal {
	t.Helper()

	purpose, ok := principal.HousekeepingPurposeNamed(name)
	if !ok {
		t.Fatalf("no housekeeping purpose named %q", name)
	}

	return principal.Housekeeping(purpose)
}
